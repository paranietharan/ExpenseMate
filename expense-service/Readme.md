# Expense Service

## Endpoints

- `POST /expenses` — Create shared expense (`amount_cents`, 2–10 verified splits summing to `amount_cents`; supports `Idempotency-Key`)
- `GET /expenses?limit=20&offset=0` — Paginated list of expenses involving the caller
- `PUT /expenses/{id}` — Update expense & splits (payer or creator only)
- `DELETE /expenses/{id}` — Delete expense (payer or creator only)
- `GET /balances` — Net per-counterparty balances in `balance_cents` computed via SQL CTE
- `POST /settlements` — Record P2P settlement with overpayment guard & `Idempotency-Key` support
- `GET /settlements?limit=20&offset=0` — Paginated settlement history
- `GET /settings` — Read caller's email notification preference
- `PUT /settings` — Update caller's email notification preference
- `GET /internal/settings?email=...` — Internal preference check (protected by `X-Internal-Token`)
- `GET /health` — PostgreSQL readiness check
