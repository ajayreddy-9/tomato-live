# Tomato Live

Go backend for order dispatch and live tracking. PostgreSQL stores order and assignment state. Redis indexes rider locations and carries tracking notifications. Asynq processes dispatch and expiry jobs outside HTTP requests.

Hosted endpoints (available when the assessment service is running) · [API documentation](https://api-production-59e4d11e.up.railway.app/docs) · [OpenAPI JSON](https://api-production-59e4d11e.up.railway.app/openapi.json) · [Readiness](https://api-production-59e4d11e.up.railway.app/readyz) · [Load test results](docs/performance.md)

[Architecture, data model and trade-offs](ARCHITECTURE.md) · [Environment template](.env.example)

## Feature status

| Area | Status and verification |
|---|---|
| JWT roles, checkout, payment and order transitions | Implemented. The checkout journey covers retries, replay rejection and access checks. |
| Rider presence, dispatch, SSE and ETA | Implemented. Live tests covered redispatch, delivery and stream reconnection. |
| Support and delay classification | Implemented. Gemini tool selection and a local fallback use the same order data. |
| Batching, surge tie-breaking and rate limiting | Implemented. Batching and surge were exercised live. Redis limit enforcement was tested locally. |

## Test logins and API evaluation

Use `POST /api/eval/actors` to issue fresh test credentials. In [Swagger UI](https://api-production-59e4d11e.up.railway.app/docs), choose **Authorize** and paste the returned token for the role you want to test. For curl, use `Authorization: Bearer <token>`. Switch roles between steps.

| Credential in the response | Use |
|---|---|
| `customers[0].token` | Create, track and ask about the customer’s order |
| `restaurants[0].token` | Accept a paid order and mark it ready |
| `riders[i].token` | Update that rider’s location, inspect offers and complete delivery |

The test hook issues these three roles only. For local setup, `sh scripts/local-env.sh` copies the [example settings](.env.example) and generates private JWT and webhook secrets. Keep the generated file local.

For local evaluation, [start the stack](#local-stack) with `ENABLE_EVAL_HOOKS=true` and set `BASE=http://localhost:8080`. Use synthetic data only. Set the base URL and create a customer, restaurant and two nearby riders. The response contains bearer tokens. Keep them private.

```sh
BASE=https://api-production-59e4d11e.up.railway.app
curl -fsS "$BASE/api/eval/actors" -H 'Content-Type: application/json' \
  -d '{"riders":2,"restaurants":1,"customers":1,"near":{"lat":17.42,"lng":78.45},"rider_capacity":2}'
```

Use the returned customer token and restaurant ID as CUSTOMER_TOKEN and RESTAURANT_ID. Reuse the same key and payload to retry a checkout.

```sh
curl -fsS "$BASE/api/orders" -H "Authorization: Bearer $CUSTOMER_TOKEN" \
  -H 'Content-Type: application/json' -H 'Idempotency-Key: checkout-001' \
  -d "{\"restaurant_id\":\"$RESTAURANT_ID\",\"total\":12500,\"delivery_address\":{\"lat\":17.44,\"lng\":78.45}}"
```

| Step | Caller | Request |
|---|---|---|
| Confirm payment | Mock provider | POST /api/payments/webhook with the exact order total and signed raw body. See [working example](scripts/journey.py). |
| Prepare | Restaurant | POST /api/orders/{id}/status with `{"status":"ACCEPTED"}`, then READY. Payment alone leaves the order PLACED. |
| Track | Customer | GET /api/orders/{id}/track with a bearer header. Use a streaming client such as curl -N. |
| Stay online | Rider | POST /api/riders/{id}/location with lat and lng every five seconds. Presence expires after 60 seconds. |
| Claim | Rider | GET /api/riders/{id}/offers, then POST /api/riders/{id}/offers/{offerId}/accept within 30 seconds. |
| Complete | Assigned rider | POST the order status PICKED_UP, then DELIVERED. |
| Verify | Customer | GET /api/orders/{id} or POST /api/support/ask with order_id and question. |

## Architecture

```mermaid
flowchart LR
    Client --> API[Go API]
    API --> DB[(PostgreSQL)]
    DB -->|Outbox relay| Queue[Asynq on Redis]
    Queue --> Worker[Dispatch worker]
    Worker -->|Reserve or release slots| DB
    Worker -->|Nearest online riders| Geo[Redis GEO]
    API -->|Location updates| Geo
    API --> Events[Redis Pub/Sub]
    Events --> SSE[Tracking gateway]
    SSE -->|Status, location and ETA| Client
```

## Local stack

Start a Docker engine. On macOS with Colima, run `colima start`. From this directory, run `sh scripts/local-env.sh` once to generate separate JWT and webhook secrets in the ignored `.env` file. Then run

```sh
docker-compose --env-file .env -f deployments/docker-compose.yml up -d --build --wait
./scripts/smoke.sh
```

Use `docker compose` in place of `docker-compose` if using the Docker CLI plugin. All published ports bind to loopback. The Compose credentials are for local development only.

[Swagger UI](http://localhost:8080/docs) loads assets from jsDelivr. [OpenAPI JSON](http://localhost:8080/openapi.json) works offline.

- `/healthz` checks whether the process can respond.
- `/readyz` returns 503 if either database cannot respond within the shared two-second budget.
- `/metrics` exposes Prometheus runtime, process, HTTP, order, payment, rider and dispatch metrics.

Stop the stack with `docker-compose --env-file .env -f deployments/docker-compose.yml down`. PostgreSQL data stays in the named volume.

## Run Go directly

With Go 1.27.5 or later, start only the dependencies on a clean stack.

```sh
docker-compose --env-file .env -f deployments/docker-compose.yml up -d --wait postgres redis
set -a
. ./.env
set +a
go run ./cmd/server
```

The server reads environment variables directly. Set HTTP_ADDR to 127.0.0.1:8080 for local-only host access. RUN_MODE defaults to all (HTTP and worker). Use api or worker to scale the processes independently. Both require the same PostgreSQL and Redis settings.

## Tracing a request

Search the JSON logs by the response’s `X-Trace-ID` (`trace_id`) or `X-Request-ID` (`request_id`). A valid W3C `traceparent` continues the caller’s trace. When an order becomes READY, the outbox carries that context to dispatch. Worker spans have their own `span_id`. Use `order_id` to connect separate requests and recovery jobs that start fresh traces.

Trace IDs work locally without a collector. To export spans over OTLP/HTTP, set `OTEL_EXPORTER_OTLP_ENDPOINT` to the collector base URL or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` to the full traces URL.

## Checks

```sh
go mod verify
go vet ./...
go test -race -cover ./...
```

CI also checks formatting, builds the container and runs the smoke script against both dependencies. Hosted deployment requires connecting the service to GitHub.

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

## Local checkout test

For local testing only, enable actor provisioning for a single Compose launch. The hook issues 24-hour tokens and seeds up to 1,000 actors per role at the supplied coordinates. Keep it disabled outside the assessment environment.

```sh
set -a
. ./.env
set +a
ENABLE_EVAL_HOOKS=true docker-compose --env-file .env -f deployments/docker-compose.yml up -d --wait
python3 scripts/journey.py
docker-compose --env-file .env -f deployments/docker-compose.yml up -d --wait
python3 scripts/journey.py --disabled
```

The test creates new data, verifies ownership, retries checkout and payment, then confirms nearest-rider dispatch, acceptance, pickup and delivery. Set WEBHOOK_SECRET separately on the evaluation deployment. The provider signs the timestamp, a period and the exact request bytes with HMAC-SHA256. The first valid payment returns 200. Replayed event IDs and further successes for a paid order return 409 without applying payment twice.

## Dispatch

The outbox relay polls PostgreSQL every 150 ms and submits batches to the tomato-dispatch queue. Repeated tasks recheck the current locked order. Every two seconds a recovery sweep resubmits stranded READY orders and overdue offers. Each offer reserves one slot for 30 seconds. The worker prefers untried online riders within DISPATCH_RADIUS_KM (default 5), in distance order, skipping busy or locked riders. When all available riders have been tried, the least recently offered rider is eligible again.

Poll GET /api/riders/{id}/offers with the rider bearer token and POST /api/riders/{id}/offers/{offerId}/accept. Acceptance checks Redis presence before opening the transaction. After locking the order, offer and rider, PostgreSQL checks the deadline against its own clock. The presence lease can expire during a lock wait. Success converts one reservation to an active assignment without changing READY. Repeated or late acceptance returns 409. Expiry releases the reservation before the next assignment attempt. Delivery and cancellation release capacity.

Run `python3 scripts/journey.py --expiry` with the same environment as the checkout test to wait through an actual expiry, reject the original offer and complete delivery with the second rider.

## Dispatch bonuses

Dispatch can reserve a second order while the first offer is pending or its assignment is awaiting pickup. Both orders must use the same restaurant and have destinations within 1 km. Reservations and active assignments together cannot exceed the rider’s configured capacity or two slots. Riders can accept both offers before pickup using the existing acceptance endpoint.

When ready demand at a restaurant reaches the nearby rider count (and is at least two), dispatch prefers eligible riders carrying one order when distances are equal. Previously untried riders retain priority. This is a distance-based heuristic and does not use road routing.

Redis enforces a fixed 60-second API limit of 20,000 requests per peer address (exceeding it returns 429 with Retry-After). Payment webhooks, health probes and documentation routes are exempt, unverified bearer tokens are never hashed into Redis keys, and Redis failures fail open with a warning log. Forwarded headers are ignored unless `TRUST_PROXY=true` is explicitly set (in which case `X-Real-IP` is used).

Reference reverse-proxy and Kubernetes manifests live in `deployments/nginx.conf` (least_conn with `proxy_buffering off` for SSE) and `deployments/k8s/` (`api-deployment.yaml`, `worker-deployment.yaml`, `hpa.yaml`). Both `api` and `worker` modes serve `/healthz`, `/readyz` and `/metrics`.

## Dispatch timing

Prometheus exposes `tomato_dispatch_ready_to_first_offer_seconds`, `tomato_dispatch_outbox_wait_seconds`, `tomato_dispatch_queue_wait_seconds` and `tomato_dispatch_selection_seconds` at `/metrics`. Outbox and queue histograms include retry attempts. Queue timing begins at the enqueue attempt. Use these alongside task duration to locate delays. Run load profiles on fresh stacks or allow old rider presence leases to expire between runs.

## Live tracking

Only the owning customer may subscribe. Use a streaming HTTP client with a bearer header. In a browser, use streaming fetch so the token stays out of the URL.

```sh
curl -N -H "Authorization: Bearer $CUSTOMER_TOKEN" \
  "http://localhost:8080/api/orders/$ORDER_ID/track"
```

The first SSE data frame is a snapshot. Each later data frame replaces it. Redis Pub/Sub signals assignment, location and lifecycle updates. A 15-second heartbeat refreshes the source state to recover missed notifications. On disconnect, reconnect for a current snapshot. Historical events are not replayed. The stream closes at token expiry, cancellation or delivery. Proxies must disable buffering for this route.

```json
{"status":"PICKED_UP","rider_lat":17.435,"rider_lng":78.45,"eta_seconds":126}
```

ETA uses Haversine distance via the restaurant before pickup and directly to the destination afterward. The estimate assumes 20 km/h, multiplies distance by 1.25 for road detours and adds 90 seconds before pickup for handoff. It does not model traffic. Unassigned, offline and cancelled orders have null coordinates and ETA. Delivery clears coordinates and returns zero seconds. Monitor open streams via tomato_tracking_streams at /metrics.

## Order support

Use the owning customer’s bearer token.

```sh
curl http://localhost:8080/api/support/ask \
  -H "Authorization: Bearer $CUSTOMER_TOKEN" -H 'Content-Type: application/json' \
  -d "{\"order_id\":\"$ORDER_ID\",\"question\":\"Why is it late?\"}"
```

Optionally set GEMINI_API_KEY in the private environment and restart the API. GEMINI_MODEL defaults to gemini-3.1-flash-lite. When enabled, the question text is sent to Gemini. The service does not append order identifiers, coordinates or tokens. Avoid personal data in questions.

Gemini selects get_order_snapshot or get_delay_diagnostics. The server binds each tool to the authenticated order, reads current facts and renders the answer in Go. Free-form model output is discarded. Missing credentials, provider errors, invalid tool calls and the three-second deadline use local intent matching. Inspect grounded_facts.source for gemini or fallback. Inaccessible orders return 404 before any provider request.

Operations can inspect tomato_support_answers_total by reason and source. These counts measure questions answered, not unique orders. Signals include pending payment, 20 minutes since acceptance without READY, 60 seconds waiting for assignment or an expired offer, missing rider presence, and 10 minutes assigned without pickup. NONE means no confirmed delay signal. These rules do not establish a promised delivery time or infer traffic conditions.

## Dispatch load tests

Both local Docker profiles delivered every order with zero duplicate assignments, capacity violations or outstanding reservations. First-offer latency measures the time from the READY outbox event to the first persisted offer.

| Profile with 100 riders | Delivered | First offer p95 | Acceptance p95 | Peak active per rider |
|---|---:|---:|---:|---:|
| 200 orders in 5 s, up to 6 s for a second offer | 200/200 | 300.8 ms | 706 ms | 2 |
| 300 orders in 120 s, immediate pickup | 300/300 | 286.4 ms | 681 ms | 1 |

The two-minute run recorded 300 successful payment webhooks and zero HTTP 401 responses. See [measurements and test conditions](docs/performance.md).

From the repository root, build a dedicated image and run either profile. Requires Go, Docker Compose and OpenSSL. The manual GitHub Actions workflow **Dispatch load tests** runs both profiles.

```sh
export LOAD_IMAGE=tomato-live:load
docker build -t "$LOAD_IMAGE" -f deployments/Dockerfile .
./scripts/load.sh -orders 200 -window 5s -pickup-wait 6s
./scripts/load.sh -orders 300 -window 120s
```

Each run starts a separate Compose project with a random loopback port, disposable PostgreSQL and Redis storage, new credentials and no model key. The shell wrapper removes its test containers on exit. To run the Go client alone, set WEBHOOK_SECRET and use `go run ./scripts/simulate.go -base http://127.0.0.1:8080` against a fresh evaluation server. This writes orders and requires enabled test hooks.

The client uses 100 riders with capacity two, ten co-located restaurants and one customer per order. Riders move on circular paths, send a location every five seconds and poll for offers every 500 ms. Riders accept available offers before pickup and simulate delivery ten seconds after pickup. The burst command allows a rider with one assignment to wait up to six seconds for a compatible offer. The two-minute command uses immediate pickup after accepting available offers. The release window controls order starts. The run continues until delivery or timeout. This exercises dispatch and capacity turnover, not realistic travel times, SSE fan-out or model throughput.

The client checks each accepted order and tracks active assignments. A test-only PostgreSQL trigger records every committed rider counter update. SQL verifies capacity, zero residual reservations, and exactly one accepted offer matching each delivered order. First-offer latency uses the first dispatch outbox timestamp through the first persisted offer. Client acceptance latency runs from the READY request to the acceptance response and includes polling time. See [local measurements](docs/performance.md).

## Hosted deployment

The root railway.json selects the Dockerfile and probes /readyz before switching traffic. Connect main to the API service and enable **Wait for CI** on the GitHub integration. Run one replica in all mode with persistent PostgreSQL and Redis on the private network. Leave HTTP_ADDR unset to use the platform PORT. Keep the worker running continuously for dispatch.

Set DATABASE_URL and REDIS_URL from the database service references. Use redis:// for a private connection or rediss:// for TLS. REDIS_URL takes precedence over REDIS_ADDR and is shared by the worker, location store and tracking gateway. Use a separate Redis instance per environment.

Set JWT_SECRET to a fresh random secret of at least 32 bytes and WEBHOOK_SECRET to the provider value. Configure GEMINI_API_KEY privately. Enable ENABLE_EVAL_HOOKS only for the assessment environment. Never expose real customer data in that environment.

After deployment check /healthz, /readyz, /docs and /openapi.json over HTTPS. Check tracking through the public proxy for immediate event delivery. For rollback, redeploy the last healthy image only if the database schema remains compatible. Startup applies forward migrations automatically.


## AI usage log

| Stage | AI assistance | Verification |
|---|---|---|
| Design | Compared queue, storage and tracking options and reviewed the API contract. | Checked routes, roles and webhook behavior against the brief and OpenAPI. |
| Implementation | Helped write Go handlers, SQL transactions, dispatch workers, tests and documentation. | Ran Go vet, race tests, PostgreSQL and Redis integration tests, and the checkout journey. |
| Debugging | Investigated slow dispatch and suggested filtering incompatible riders before locking. | Reran the burst and two-minute profiles and audited assignments and rider counters in PostgreSQL. |
| Runtime support | Gemini chooses an order lookup or delay diagnostic tool. | Tested live answers against tracking data and tested fallback behavior with simulated provider failures. |

Go code and database constraints enforce payment, order transitions, authorization, dispatch and capacity. The model has no authority to change order state.
