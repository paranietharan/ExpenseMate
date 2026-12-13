# ExpenseMate

A Go backend microservices platform for shared expense splitting, P2P debt settlement, social friend/block management, and multi-factor authentication.

## Architecture

ExpenseMate is split into four independent Go services backed by database-per-service PostgreSQL instances, Redis, and RabbitMQ:

1. **API Gateway (`api-gateway`, `:8080`)**
   - Single ingress point with structured `slog` JSON logging and `X-Request-ID` correlation propagation.
   - Strips untrusted identity/internal headers (`X-User-ID`, `X-User-Email`, `X-Internal-Token`) and blocks `/internal/*` routes externally.
   - Enforces Redis-backed sliding-window rate limiting and Redis session verification before proxying to `expense-service`.

2. **Auth Service (`auth-service`, `:8081`)**
   - Registration with email OTP verification, login, password reset/change (with full user-session revocation), and profile management.
   - Custom RFC 6238 TOTP authenticator MFA (AES-256-GCM encrypted secrets at rest + TOTP time-step replay protection) and Email OTP MFA.
   - OTP attempt lockouts (max 5 attempts) and re-authentication required to disable MFA.
   - Bidirectional friend requests, friendships, and user blocking with transactional `SELECT ... FOR UPDATE` state transitions.
   - Internal user resolution endpoint (`/internal/users/resolve`) for cross-service identity consistency.

3. **Expense Service (`expense-service`, `:8082`)**
   - Integer minor-unit (`amount_cents` / `BIGINT`) ledger accounting with zero floating-point drift.
   - Strict expense split validation (positive splits, unique verified participants, exact sum invariant).
   - `Idempotency-Key` support on `POST /expenses` and `POST /settlements`.
   - Batch split fetching (`ANY($1)`) with pagination on `GET /expenses` and single-query SQL CTE balance aggregation on `GET /balances`.
   - Overpayment-guarded P2P debt settlement and per-user notification opt-out settings.

4. **Notification Service (`notification-service`, `:8083`)**
   - RabbitMQ consumer bound to topic exchange `expensemate.events` (`auth.#`, `expense.#`) with manual `Ack`/`Nack`, `Prefetch` QoS, exponential backoff retries, dead-letter exchange (`expensemate.dlx`), and dead-letter queue (`notifications.dlq`).
   - Pre-parsed allowlisted HTML templates, CRLF SMTP header injection sanitization, and local HTML outbox fallback when SMTP credentials are omitted.

## Quickstart (Docker Compose)

```bash
cp .env.example .env
docker compose up --build
```

The API gateway listens on `http://localhost:8080`. Health endpoints:
- Gateway: `GET http://localhost:8080/health`

## Running Tests & Static Checks

Each service includes unit tests and runs under the Go race detector in GitHub Actions (`.github/workflows/ci.yml`):

```bash
for svc in api-gateway auth-service expense-service notification-service; do
  (cd "$svc" && go vet ./... && go test -race -v -cover ./... && go build ./...)
done
```
