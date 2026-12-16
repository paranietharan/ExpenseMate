package rabbitmq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

var (
	ErrQueueFull       = errors.New("rabbitmq publish queue is full")
	ErrPublisherClosed = errors.New("rabbitmq publisher is closed")
)

type NotificationEvent struct {
	Email     string            `json:"email"`
	EventType string            `json:"event_type"`
	Timestamp time.Time         `json:"timestamp"`
	Metadata  map[string]string `json:"metadata,omitempty"`
}

// EventPublisher decouples notification publishing for unit testing and reliability.
type EventPublisher interface {
	PublishNotification(ctx context.Context, routingKey, email, eventType string, metadata map[string]string) error
	Close(ctx context.Context) error
}

type publishJob struct {
	routingKey string
	requestID  string
	body       []byte
}

// RabbitMQPublisher serializes all AMQP channel access on a dedicated worker goroutine,
// uses publisher confirms, persistent delivery mode, and automatic reconnect.
type RabbitMQPublisher struct {
	amqpURI      string
	exchangeName string
	logger       *slog.Logger

	conn     *amqp.Connection
	channel  *amqp.Channel
	confirms <-chan amqp.Confirmation

	jobs   chan publishJob
	stopCh chan struct{}
	wg     sync.WaitGroup

	mu     sync.Mutex
	closed bool
}

func NewRabbitMQPublisher(user, password, host, port, exchangeName string, logger *slog.Logger) (*RabbitMQPublisher, error) {
	if exchangeName == "" {
		exchangeName = "expensemate.events"
	}
	if logger == nil {
		logger = slog.Default()
	}

	p := &RabbitMQPublisher{
		amqpURI:      fmt.Sprintf("amqp://%s:%s@%s:%s/", user, password, host, port),
		exchangeName: exchangeName,
		logger:       logger,
		jobs:         make(chan publishJob, 256),
		stopCh:       make(chan struct{}),
	}

	if err := p.connect(); err != nil {
		return nil, err
	}

	p.wg.Add(1)
	go p.worker()

	return p, nil
}

func (p *RabbitMQPublisher) connect() error {
	p.closeConn()

	conn, err := amqp.Dial(p.amqpURI)
	if err != nil {
		return fmt.Errorf("failed to connect to RabbitMQ: %w", err)
	}

	ch, err := conn.Channel()
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("failed to open RabbitMQ channel: %w", err)
	}

	if err := ch.ExchangeDeclare(
		p.exchangeName, // name
		"topic",        // kind
		true,           // durable
		false,          // autoDelete
		false,          // internal
		false,          // noWait
		nil,            // args
	); err != nil {
		_ = ch.Close()
		_ = conn.Close()
		return fmt.Errorf("failed to declare topic exchange: %w", err)
	}

	if err := ch.Confirm(false); err != nil {
		_ = ch.Close()
		_ = conn.Close()
		return fmt.Errorf("failed to enable publisher confirms: %w", err)
	}

	p.conn = conn
	p.channel = ch
	p.confirms = ch.NotifyPublish(make(chan amqp.Confirmation, 64))
	return nil
}

func (p *RabbitMQPublisher) closeConn() {
	if p.channel != nil {
		_ = p.channel.Close()
		p.channel = nil
	}
	if p.conn != nil {
		_ = p.conn.Close()
		p.conn = nil
	}
	p.confirms = nil
}

func (p *RabbitMQPublisher) PublishNotification(ctx context.Context, routingKey, email, eventType string, metadata map[string]string) error {
	event := NotificationEvent{
		Email:     email,
		EventType: eventType,
		Timestamp: time.Now().UTC(),
		Metadata:  metadata,
	}

	body, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("failed to marshal event: %w", err)
	}

	reqID := ""
	if metadata != nil {
		reqID = metadata["request_id"]
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrPublisherClosed
	}

	job := publishJob{
		routingKey: routingKey,
		requestID:  reqID,
		body:       body,
	}

	select {
	case p.jobs <- job:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	default:
		p.logger.Error("rabbitmq publish queue full, dropping event", "routing_key", routingKey, "event_type", eventType, "request_id", reqID)
		return ErrQueueFull
	}
}

func (p *RabbitMQPublisher) worker() {
	defer p.wg.Done()
	defer p.closeConn()

	for {
		select {
		case job, ok := <-p.jobs:
			if !ok {
				return
			}
			p.publishWithRetry(job)
		case <-p.stopCh:
			for {
				select {
				case job, ok := <-p.jobs:
					if !ok {
						return
					}
					p.publishWithRetry(job)
				default:
					return
				}
			}
		}
	}
}

func (p *RabbitMQPublisher) publishWithRetry(job publishJob) {
	const maxAttempts = 3
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if p.channel == nil || p.conn == nil || p.conn.IsClosed() {
			if err := p.connect(); err != nil {
				p.logger.Warn("rabbitmq reconnect failed", "attempt", attempt, "error", err, "request_id", job.requestID)
				time.Sleep(time.Duration(attempt) * 500 * time.Millisecond)
				continue
			}
		}

		headers := amqp.Table{}
		if job.requestID != "" {
			headers["x-request-id"] = job.requestID
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := p.channel.PublishWithContext(
			ctx,
			p.exchangeName,
			job.routingKey,
			false,
			false,
			amqp.Publishing{
				ContentType:  "application/json",
				DeliveryMode: amqp.Persistent,
				Headers:      headers,
				Body:         job.body,
			},
		)
		cancel()
		if err != nil {
			p.logger.Warn("rabbitmq publish error", "attempt", attempt, "routing_key", job.routingKey, "error", err, "request_id", job.requestID)
			p.closeConn()
			continue
		}

		select {
		case confirm, ok := <-p.confirms:
			if ok && confirm.Ack {
				p.logger.Info("published notification event", "routing_key", job.routingKey, "request_id", job.requestID)
				return
			}
			p.logger.Warn("rabbitmq publish nack or confirm channel closed", "attempt", attempt, "routing_key", job.routingKey, "request_id", job.requestID)
			p.closeConn()
		case <-time.After(5 * time.Second):
			p.logger.Warn("rabbitmq publish confirm timeout", "attempt", attempt, "routing_key", job.routingKey, "request_id", job.requestID)
			p.closeConn()
		}
	}

	p.logger.Error("permanently failed to publish notification event", "routing_key", job.routingKey, "request_id", job.requestID)
}

func (p *RabbitMQPublisher) Close(ctx context.Context) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	close(p.stopCh)
	p.mu.Unlock()

	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
