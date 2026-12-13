package mailer

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSanitizeHeaderPreventsCRLFInjection(t *testing.T) {
	dirty := "Dinner\r\nBcc: attacker@evil.com\nX-Evil: true\x00"
	clean := SanitizeHeader(dirty)
	if strings.ContainsAny(clean, "\r\n\x00") {
		t.Fatalf("expected CR/LF/NUL stripped, got %q", clean)
	}

	event := NotificationEvent{
		Email:     "alice@example.com",
		EventType: "expense_added",
		Metadata: map[string]string{
			"description": dirty,
		},
	}
	subj := GetSubject(event)
	if strings.ContainsAny(subj, "\r\n\x00") {
		t.Fatalf("subject contained control chars: %q", subj)
	}

	if err := ValidateRecipient("victim@example.com\r\nBcc: evil@example.com"); err == nil {
		t.Fatalf("expected CRLF recipient to be rejected")
	}
}

func TestLoadAndRenderAllTemplates(t *testing.T) {
	templatesDir := filepath.Join("..", "..", "templates")
	store, err := LoadTemplates(templatesDir)
	if err != nil {
		t.Fatalf("LoadTemplates failed: %v", err)
	}

	if store.IsAllowed("../../etc/passwd") {
		t.Fatalf("path traversal must never be allowed")
	}

	data := EmailData{
		Email:       "alice@example.com",
		Code:        "123456",
		Date:        time.Now().Format(time.RFC1123),
		SenderEmail: "bob@example.com",
		Description: "Team Lunch",
		Amount:      "42.50",
		PayeeEmail:  "bob@example.com",
	}

	for _, ev := range allowedEventTypes {
		rendered, err := store.Render(ev, data)
		if err != nil {
			t.Errorf("failed rendering template %q: %v", ev, err)
			continue
		}
		if !strings.Contains(rendered, "<html") {
			t.Errorf("rendered template %q missing html tag", ev)
		}
	}
}
