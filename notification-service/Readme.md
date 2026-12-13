# Notification Service

Consumes `auth.#` and `expense.#` events from RabbitMQ topic exchange `expensemate.events` on durable queue `notifications.queue` (with manual `Ack`/`Nack`, prefetch QoS, retries, and dead-letter queue `notifications.dlq`).

## Supported Event Types

- **Auth Events:** `register`, `welcome`, `login`, `mfa_code`, `forgot_password`, `change_password`, `enable_totp`, `disable_totp`, `enable_email_2fa`, `disable_email_2fa`, `email_change`, `friend_request`
- **Expense Events:** `expense_added`, `settlement_added`

Non-security events (`friend_request`, `expense_added`, `settlement_added`) respect user notification opt-out settings queried from `expense-service` (`/internal/settings`).

## Health Endpoint

- `GET /health` (`:8083`) — Reports RabbitMQ consumer connection status (`200 OK` / `503 Service Unavailable`).
