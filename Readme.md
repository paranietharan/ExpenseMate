# ExpenseMate

A Go backend microservices platform for shared expense splitting, P2P debt settlement, social friend/block management, and multi-factor authentication.

## Running the App

```bash
cp .env.example .env
make up-migrate-seed
```

- **API Gateway:** `http://localhost:8080`
- **Mailpit UI:** `http://localhost:8025`

### Make Commands

| Command | Description |
|---|---|
| `make up` | Start DBs, Redis, RabbitMQ, Mailpit, and all services |
| `make down` | Stop all containers (preserve volumes) |
| `make up-migrate-seed` | Start infra, run migrations & seed, and start all services |
| `make down-migrate-clean` | Revert migrations, stop all containers, and wipe volumes |
| `make reset` | Clean reset (`down-migrate-clean` + `up-migrate-seed`) |
| `make infra-up` | Start only DBs, Redis, RabbitMQ, and Mailpit |
| `make infra-down` | Stop only infra containers (`infra-down-clean` also wipes volumes) |
| `make migrate-up` / `make migrate-down` | Run or revert database migrations |
| `make seed` | Run admin and `SEED_USERS` seeding |
| `make ps` / `make logs` | Check container status or tail logs |
| `make help` | List all available targets |
