# Tomato Live

Go backend for order dispatch and live tracking. This initial milestone provides HTTP infrastructure, PostgreSQL and Redis connectivity, structured logging, graceful shutdown and a CI workflow. Goose applies the embedded PostgreSQL migrations at startup. JWT middleware and order rules are tested independently. Business HTTP routes and dispatch workers are pending.

## Local stack

Start a Docker engine. On macOS with Colima, run `colima start`. From this directory run

```sh
docker-compose -f deployments/docker-compose.yml up -d --build --wait
./scripts/smoke.sh
```

Use `docker compose` in place of `docker-compose` if using the Docker CLI plugin. All published ports bind to loopback. The Compose credentials are for local development only.

[Swagger UI](http://localhost:8080/docs) loads assets from jsDelivr. [OpenAPI JSON](http://localhost:8080/openapi.json) works offline. Operations marked Planned describe the proposed evaluator contract and are not yet served.

- `/healthz` checks whether the process can respond.
- `/readyz` returns 503 if either database cannot respond within the shared two-second budget.
- `/metrics` exposes Prometheus runtime and process metrics.

Stop the stack with `docker-compose -f deployments/docker-compose.yml down`. PostgreSQL data stays in the named volume.

## Run Go directly

With Go 1.27.5 or later, start only the dependencies on a clean stack.

```sh
docker-compose -f deployments/docker-compose.yml up -d --wait postgres redis
set -a
. ./.env.example
set +a
go run ./cmd/server
```

The server reads environment variables directly. Set HTTP_ADDR to 127.0.0.1:8080 for local-only host access. API and all modes currently start the same HTTP process. Worker-only mode explicitly fails until dispatch is implemented.

## Checks

```sh
go mod verify
go vet ./...
go test -race -cover ./...
```

CI also checks formatting, builds the container and runs the smoke script against both dependencies. Deployment automation is pending provider selection.

## Data model

```mermaid
erDiagram
    ACTORS ||--o| RESTAURANTS : owns
    ACTORS ||--o| RIDERS : drives
    ACTORS ||--o{ ORDERS : places
    RESTAURANTS ||--o{ ORDERS : prepares
    RIDERS o|--o{ ORDERS : delivers
    ORDERS ||--o| WEBHOOK_EVENTS : paid
    ORDERS ||--o{ DISPATCH_OFFERS : receives
    RIDERS ||--o{ DISPATCH_OFFERS : considers
```

The mock checkout accepts a positive integer total in minor units. An order key belongs to one customer. Creation stores a fingerprint and the original response so a retry can return it even after the order advances. Payment success leaves the order PLACED until the restaurant accepts it. A paid cancellation flags refund review.

The restaurant marks a paid order ACCEPTED and then READY. The assigned rider marks it PICKED_UP and then DELIVERED. Customers may cancel PLACED orders. The owning restaurant or an admin can cancel before pickup.

The write transaction must lock the order before checking its transition. READY and its outbox message must commit together. Offer changes lock order, offer, then rider. The partial unique index allows only one pending or accepted offer per order. The rider constraint caps active plus reserved slots. The dispatch implementation must maintain these counters in the same transaction as the corresponding offer updates.

Run the PostgreSQL integration test with the local database running. It creates and drops a dedicated schema and checks migration replay, constraints and concurrent slot claims.

```sh
TEST_DATABASE_URL="$DATABASE_URL" go test -race -count=1 -v ./db
```
