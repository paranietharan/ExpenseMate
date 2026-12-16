package consumer

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"notification-service/internal/config"
	"notification-service/internal/mailer"
	"notification-service/internal/settings"

	amqp "github.com/rabbitmq/amqp091-go"
)

type Processor struct {
	Templates   *mailer.TemplateStore
	Sender      mailer.Sender
	Settings    settings.Checker
	MaxRetries  int
	BaseBackoff time.Duration
	Logger      *slog.Logger
}

func (p *Processor) ProcessMessage(ctx context.Context, body []byte) (ack bool, err error) {
	var event mailer.NotificationEvent
	if err := json.Unmarshal(body, &event); err != nil {
		return false, fmt.Errorf("malformed event JSON: %w", err)
	}

	reqID := ""
	if event.Metadata != nil {
		reqID = event.Metadata["request_id"]
	}

	if !p.Templates.IsAllowed(event.EventType) {
		return false, fmt.Errorf("unsupported event_type %q", event.EventType)
	}

	if err := mailer.ValidateRecipient(event.Email); err != nil {
		return false, fmt.Errorf("invalid recipient email: %w", err)
	}

	if isOptOutableEvent(event.EventType) && p.Settings != nil {
		checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		enabled := p.Settings.IsEnabled(checkCtx, event.Email)
		cancel()
		if !enabled {
			if p.Logger != nil {
				p.Logger.Info("skipping notification disabled by user preferences",
					"event_type", event.EventType, "email", event.Email, "request_id", reqID)
			}
			return true, nil
		}
	}

	data := mailer.EmailData{
		Email:       event.Email,
		Code:        event.Metadata["code"],
		Date:        event.Timestamp.Local().Format(time.RFC1123),
		SenderEmail: event.Metadata["sender_email"],
		Description: event.Metadata["description"],
		Amount:      event.Metadata["amount"],
		PayeeEmail:  event.Metadata["payee_email"],
	}

	htmlBody, err := p.Templates.Render(event.EventType, data)
	if err != nil {
		return false, fmt.Errorf("template render error: %w", err)
	}

	subject := mailer.GetSubject(event)

	maxAttempts := p.MaxRetries
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	backoff := p.BaseBackoff
	if backoff <= 0 {
		backoff = 200 * time.Millisecond
	}

	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := p.Sender.Send(ctx, event.Email, subject, htmlBody, event.EventType); err == nil {
			if p.Logger != nil {
				p.Logger.Info("notification dispatched",
					"event_type", event.EventType, "email", event.Email, "attempt", attempt, "request_id", reqID)
			}
			return true, nil
		} else {
			lastErr = err
			if p.Logger != nil {
				p.Logger.Warn("notification dispatch attempt failed",
					"event_type", event.EventType, "email", event.Email, "attempt", attempt, "error", err, "request_id", reqID)
			}
		}

		if attempt < maxAttempts {
			wait := backoff << (attempt - 1)
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
	}

	return false, fmt.Errorf("exhausted %d delivery attempts: %w", maxAttempts, lastErr)
}

func isOptOutableEvent(eventType string) bool {
	return eventType == "friend_request" || eventType == "expense_added" || eventType == "settlement_added"
}

type Consumer struct {
	cfg       config.Config
	processor *Processor
	logger    *slog.Logger
	connected atomic.Bool
}

func NewConsumer(cfg config.Config, processor *Processor, logger *slog.Logger) *Consumer {
	if logger == nil {
		logger = slog.Default()
	}
	return &Consumer{
		cfg:       cfg,
		processor: processor,
		logger:    logger,
	}
}

func (c *Consumer) IsConnected() bool {
	return c.connected.Load()
}

func (c *Consumer) Run(ctx context.Context) {
	backoff := time.Second
	const maxBackoff = 30 * time.Second

	for {
		if ctx.Err() != nil {
			c.connected.Store(false)
			return
		}

		wasConnected, err := c.consumeOnce(ctx)
		c.connected.Store(false)
		if ctx.Err() != nil {
			return
		}
		if wasConnected {
			backoff = time.Second
		}

		c.logger.Warn("rabbitmq consumer disconnected, reconnecting", "error", err, "backoff_s", backoff.Seconds())
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return
		}

		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (c *Consumer) consumeOnce(ctx context.Context) (bool, error) {
	amqpURI := fmt.Sprintf("amqp://%s:%s@%s:%s/",
		c.cfg.RabbitMQUser, c.cfg.RabbitMQPassword, c.cfg.RabbitMQHost, c.cfg.RabbitMQPort)

	conn, err := amqp.Dial(amqpURI)
	if err != nil {
		return false, fmt.Errorf("dial rabbitmq: %w", err)
	}
	defer conn.Close()

	ch, err := conn.Channel()
	if err != nil {
		return false, fmt.Errorf("open channel: %w", err)
	}
	defer ch.Close()

	// Declare dead-letter exchange and queue.
	if err := ch.ExchangeDeclare(c.cfg.RabbitMQDLX, "direct", true, false, false, false, nil); err != nil {
		return false, fmt.Errorf("declare dlx: %w", err)
	}
	if _, err := ch.QueueDeclare(c.cfg.RabbitMQDLQ, true, false, false, false, nil); err != nil {
		return false, fmt.Errorf("declare dlq: %w", err)
	}
	if err := ch.QueueBind(c.cfg.RabbitMQDLQ, c.cfg.RabbitMQDLQ, c.cfg.RabbitMQDLX, false, nil); err != nil {
		return false, fmt.Errorf("bind dlq: %w", err)
	}

	// Declare topic exchange and main notification queue with DLX routing.
	if err := ch.ExchangeDeclare(c.cfg.RabbitMQExchange, "topic", true, false, false, false, nil); err != nil {
		return false, fmt.Errorf("declare exchange: %w", err)
	}
	qArgs := amqp.Table{
		"x-dead-letter-exchange":    c.cfg.RabbitMQDLX,
		"x-dead-letter-routing-key": c.cfg.RabbitMQDLQ,
	}
	q, err := ch.QueueDeclare(c.cfg.RabbitMQQueue, true, false, false, false, qArgs)
	if err != nil {
		return false, fmt.Errorf("declare main queue: %w", err)
	}
	for _, pattern := range []string{"auth.#", "expense.#"} {
		if err := ch.QueueBind(q.Name, pattern, c.cfg.RabbitMQExchange, false, nil); err != nil {
			return false, fmt.Errorf("bind queue to pattern %s: %w", pattern, err)
		}
	}

	if err := ch.Qos(c.cfg.PrefetchCount, 0, false); err != nil {
		return false, fmt.Errorf("set qos: %w", err)
	}

	msgs, err := ch.Consume(q.Name, "", false /* manual ack */, false, false, false, nil)
	if err != nil {
		return false, fmt.Errorf("register consumer: %w", err)
	}

	c.connected.Store(true)
	c.logger.Info("notification consumer listening",
		"exchange", c.cfg.RabbitMQExchange,
		"queue", q.Name,
		"dlq", c.cfg.RabbitMQDLQ,
		"prefetch", c.cfg.PrefetchCount,
	)

	connClosed := conn.NotifyClose(make(chan *amqp.Error, 1))
	chClosed := ch.NotifyClose(make(chan *amqp.Error, 1))

	for {
		select {
		case <-ctx.Done():
			return true, nil
		case amqpErr := <-connClosed:
			return true, fmt.Errorf("connection closed: %v", amqpErr)
		case amqpErr := <-chClosed:
			return true, fmt.Errorf("channel closed: %v", amqpErr)
		case d, ok := <-msgs:
			if !ok {
				return true, fmt.Errorf("deliveries channel closed")
			}
			ack, procErr := c.processor.ProcessMessage(ctx, d.Body)
			if ack {
				if err := d.Ack(false); err != nil {
					c.logger.Error("failed to ack message", "error", err)
				}
			} else {
				c.logger.Error("sending message to DLQ after failure", "error", procErr)
				if err := d.Nack(false, false); err != nil {
					c.logger.Error("failed to nack message to DLQ", "error", err)
				}
			}
		}
	}
}
