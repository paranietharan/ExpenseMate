package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"notification-service/internal/mailer"
)

type fakeSender struct {
	failCount int
	calls     int
	lastTo    string
	lastSubj  string
}

func (s *fakeSender) Send(_ context.Context, to, subject, _, _ string) error {
	s.calls++
	s.lastTo = to
	s.lastSubj = subject
	if s.calls <= s.failCount {
		return errors.New("transient SMTP error")
	}
	return nil
}

type fakeSettings struct {
	enabled bool
	called  bool
}

func (s *fakeSettings) IsEnabled(_ context.Context, _ string) bool {
	s.called = true
	return s.enabled
}

func newTestProcessor(t *testing.T, sender mailer.Sender, settingsEnabled bool) (*Processor, *fakeSettings) {
	t.Helper()
	templates, err := mailer.LoadTemplates(filepath.Join("..", "..", "templates"))
	if err != nil {
		t.Fatalf("LoadTemplates failed: %v", err)
	}
	st := &fakeSettings{enabled: settingsEnabled}
	return &Processor{
		Templates:   templates,
		Sender:      sender,
		Settings:    st,
		MaxRetries:  3,
		BaseBackoff: 1 * time.Millisecond,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, st
}

func TestProcessorMalformedAndDisallowedGoToDLQ(t *testing.T) {
	sender := &fakeSender{}
	proc, _ := newTestProcessor(t, sender, true)

	ack, err := proc.ProcessMessage(context.Background(), []byte(`{not-json`))
	if ack || err == nil {
		t.Fatalf("expected malformed JSON to Nack to DLQ, got ack=%v err=%v", ack, err)
	}

	payload, _ := json.Marshal(mailer.NotificationEvent{
		Email:     "alice@example.com",
		EventType: "../../etc/passwd",
		Timestamp: time.Now(),
	})
	ack, err = proc.ProcessMessage(context.Background(), payload)
	if ack || err == nil {
		t.Fatalf("expected disallowed event_type to Nack to DLQ, got ack=%v err=%v", ack, err)
	}
}

func TestProcessorOptOutAndSecurityBypass(t *testing.T) {
	sender := &fakeSender{}
	proc, st := newTestProcessor(t, sender, false)

	// Opt-outable expense_added should be skipped and Acked
	expenseEvent, _ := json.Marshal(mailer.NotificationEvent{
		Email:     "alice@example.com",
		EventType: "expense_added",
		Timestamp: time.Now(),
		Metadata:  map[string]string{"description": "Dinner", "amount": "15.00", "sender_email": "bob@example.com"},
	})
	ack, err := proc.ProcessMessage(context.Background(), expenseEvent)
	if !ack || err != nil {
		t.Fatalf("expected opted-out event to Ack cleanly, got ack=%v err=%v", ack, err)
	}
	if !st.called || sender.calls != 0 {
		t.Fatalf("expected settings checked and email skipped")
	}

	// Security event (mfa_code) must STILL send even when notifications are opted out
	st.called = false
	mfaEvent, _ := json.Marshal(mailer.NotificationEvent{
		Email:     "alice@example.com",
		EventType: "mfa_code",
		Timestamp: time.Now(),
		Metadata:  map[string]string{"code": "654321"},
	})
	ack, err = proc.ProcessMessage(context.Background(), mfaEvent)
	if !ack || err != nil || sender.calls != 1 {
		t.Fatalf("expected security event to send & Ack, got ack=%v err=%v calls=%d", ack, err, sender.calls)
	}
}

func TestProcessorRetriesAndDLQOnExhaustion(t *testing.T) {
	// Succeeds on 3rd attempt (after 2 transient failures) -> Ack
	senderRecover := &fakeSender{failCount: 2}
	procRecover, _ := newTestProcessor(t, senderRecover, true)
	ev, _ := json.Marshal(mailer.NotificationEvent{
		Email:     "alice@example.com",
		EventType: "login",
		Timestamp: time.Now(),
	})
	ack, err := procRecover.ProcessMessage(context.Background(), ev)
	if !ack || err != nil || senderRecover.calls != 3 {
		t.Fatalf("expected recovery after 3 attempts, got ack=%v err=%v calls=%d", ack, err, senderRecover.calls)
	}

	// Fails all 3 attempts -> Nack to DLQ
	senderFail := &fakeSender{failCount: 10}
	procFail, _ := newTestProcessor(t, senderFail, true)
	ack, err = procFail.ProcessMessage(context.Background(), ev)
	if ack || err == nil || senderFail.calls != 3 {
		t.Fatalf("expected Nack to DLQ after 3 failed attempts, got ack=%v err=%v calls=%d", ack, err, senderFail.calls)
	}
}
