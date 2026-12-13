package mailer

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"log/slog"
	"net/mail"
	"net/smtp"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type NotificationEvent struct {
	Email     string            `json:"email"`
	EventType string            `json:"event_type"`
	Timestamp time.Time         `json:"timestamp"`
	Metadata  map[string]string `json:"metadata,omitempty"`
}

type EmailData struct {
	Email       string
	Code        string
	Date        string
	SenderEmail string
	Description string
	Amount      string
	PayeeEmail  string
}

var allowedEventTypes = []string{
	"register",
	"welcome",
	"login",
	"mfa_code",
	"forgot_password",
	"change_password",
	"enable_totp",
	"disable_totp",
	"enable_email_2fa",
	"disable_email_2fa",
	"friend_request",
	"expense_added",
	"settlement_added",
	"email_change",
}

// TemplateStore pre-parses all allowlisted HTML email templates once at startup.
type TemplateStore struct {
	templates map[string]*template.Template
}

func LoadTemplates(dir string) (*TemplateStore, error) {
	store := &TemplateStore{
		templates: make(map[string]*template.Template, len(allowedEventTypes)),
	}
	for _, eventType := range allowedEventTypes {
		p := filepath.Join(dir, eventType+".html")
		tmpl, err := template.ParseFiles(p)
		if err != nil {
			return nil, fmt.Errorf("failed to parse template %s: %w", p, err)
		}
		store.templates[eventType] = tmpl
	}
	return store, nil
}

func (s *TemplateStore) IsAllowed(eventType string) bool {
	_, ok := s.templates[eventType]
	return ok
}

func (s *TemplateStore) Render(eventType string, data EmailData) (string, error) {
	tmpl, ok := s.templates[eventType]
	if !ok {
		return "", fmt.Errorf("disallowed or unknown event_type: %q", eventType)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("failed to execute template %q: %w", eventType, err)
	}
	return buf.String(), nil
}

// SanitizeHeader removes CR, LF, NUL, and ASCII control characters to prevent SMTP header injection.
func SanitizeHeader(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func ValidateRecipient(email string) error {
	clean := SanitizeHeader(email)
	if clean == "" || clean != email {
		return fmt.Errorf("invalid recipient email")
	}
	addr, err := mail.ParseAddress(clean)
	if err != nil || !strings.EqualFold(addr.Address, clean) {
		return fmt.Errorf("malformed recipient email: %q", email)
	}
	return nil
}

func GetSubject(event NotificationEvent) string {
	switch event.EventType {
	case "register":
		return "Verify your ExpenseMate Account"
	case "welcome":
		return "Welcome to ExpenseMate!"
	case "login":
		return "Security Alert: New Sign-in Detected"
	case "mfa_code":
		return "Your ExpenseMate MFA Verification Code"
	case "forgot_password":
		return "Reset your ExpenseMate Password"
	case "change_password":
		return "Security Notification: Password Changed"
	case "enable_totp":
		return "MFA Enabled: Authenticator App"
	case "disable_totp":
		return "SECURITY WARNING: Authenticator MFA Disabled"
	case "enable_email_2fa":
		return "MFA Enabled: Email Challenges"
	case "disable_email_2fa":
		return "SECURITY WARNING: Email MFA Disabled"
	case "email_change":
		return "Confirm Your New ExpenseMate Email Address"
	case "friend_request":
		return SanitizeHeader(fmt.Sprintf("New Friend Request from %s", event.Metadata["sender_email"]))
	case "expense_added":
		return SanitizeHeader(fmt.Sprintf("New Shared Bill Added: %s", event.Metadata["description"]))
	case "settlement_added":
		return SanitizeHeader(fmt.Sprintf("Balance Settled: %s paid %s", event.Metadata["sender_email"], event.Metadata["payee_email"]))
	default:
		return SanitizeHeader(fmt.Sprintf("ExpenseMate Notification: %s", event.EventType))
	}
}

type Sender interface {
	Send(ctx context.Context, to, subject, htmlBody, eventType string) error
}

type SMTPSender struct {
	Host string
	Port string
	User string
	Pass string
	From string
}

func BuildSMTPMessage(from, to, subject, htmlBody string) ([]byte, error) {
	if err := ValidateRecipient(to); err != nil {
		return nil, err
	}
	safeFrom := SanitizeHeader(from)
	safeTo := SanitizeHeader(to)
	safeSubject := SanitizeHeader(subject)

	var msg bytes.Buffer
	msg.WriteString(fmt.Sprintf("From: %s\r\n", safeFrom))
	msg.WriteString(fmt.Sprintf("To: %s\r\n", safeTo))
	msg.WriteString(fmt.Sprintf("Subject: %s\r\n", safeSubject))
	msg.WriteString("MIME-Version: 1.0\r\n")
	msg.WriteString("Content-Type: text/html; charset=\"UTF-8\"\r\n")
	msg.WriteString("\r\n")
	msg.WriteString(htmlBody)
	return msg.Bytes(), nil
}

func (s *SMTPSender) Send(_ context.Context, to, subject, htmlBody, _ string) error {
	payload, err := BuildSMTPMessage(s.From, to, subject, htmlBody)
	if err != nil {
		return err
	}
	var auth smtp.Auth
	if s.User != "" && s.Pass != "" {
		auth = smtp.PlainAuth("", s.User, s.Pass, s.Host)
	}
	addr := fmt.Sprintf("%s:%s", s.Host, s.Port)
	return smtp.SendMail(addr, auth, SanitizeHeader(s.From), []string{SanitizeHeader(to)}, payload)
}

type OutboxSender struct {
	OutboxDir string
	Logger    *slog.Logger
}

func (s *OutboxSender) Send(_ context.Context, to, subject, htmlBody, eventType string) error {
	if err := ValidateRecipient(to); err != nil {
		return err
	}
	if err := os.MkdirAll(s.OutboxDir, 0755); err != nil {
		return err
	}

	safeEvent := sanitizeFilenamePart(eventType)
	safeEmail := sanitizeFilenamePart(to)
	filename := filepath.Base(fmt.Sprintf("%s_%s_%d.html", safeEvent, safeEmail, time.Now().UnixNano()))
	target := filepath.Join(s.OutboxDir, filename)

	if err := os.WriteFile(target, []byte(htmlBody), 0644); err != nil {
		return err
	}
	if s.Logger != nil {
		s.Logger.Info("saved email preview to local outbox", "to", to, "subject", SanitizeHeader(subject), "path", target)
	}
	return nil
}

func sanitizeFilenamePart(in string) string {
	var b strings.Builder
	for _, r := range in {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}
