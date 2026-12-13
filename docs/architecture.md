# ExpenseMate Architecture

![Expense Mate Architecture](./ExpenseMate_Overall_architecture.png)

## Services & Ports

- `api-gateway` (`:8080`): HTTP ingress, request ID propagation, header sanitization, Redis rate limiting & session auth, reverse proxy.
- `auth-service` (`:8081`): Identity, bcrypt credentials, RFC 6238 TOTP & Email MFA, social graph (friends & blocks), `auth_db` (PostgreSQL).
- `expense-service` (`:8082`): Integer-cent ledger (`amount_cents`), split validation, SQL CTE balances, idempotent mutations, `expense_db` (PostgreSQL).
- `notification-service` (`:8083`): RabbitMQ consumer with manual acks, retries, DLX/DLQ, SMTP/outbox dispatch, `/health` endpoint.

## Infrastructure & Messaging

- **Databases:** PostgreSQL 15 (`auth-db` and `expense-db`, embedded versioned SQL migrations).
- **Cache / Sessions / Rate Limits:** Redis 7.
- **Message Broker:** RabbitMQ 3 using topic exchange `expensemate.events` (`auth.#`, `expense.#`) and dead-letter queue `notifications.dlq`.
- **Language:** Go 1.25.
