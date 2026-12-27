# Tomato Live architecture

The Go server runs HTTP and dispatch together by default. Setting `RUN_MODE` to `api` or `worker` separates them without changing the database or queue protocol.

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

## From payment to pickup

1. The API verifies the provider signature over the timestamp and original body. A unique payment event and matching amount guard the payment update. A replay returns HTTP 409.
2. The restaurant changes the paid order to ACCEPTED and then READY. PostgreSQL commits READY and an outbox row together. The HTTP handler returns without finding a rider.
3. The relay publishes work to Asynq. The worker searches Redis GEO for online riders within the radius. It prioritizes untried riders by distance and uses surge preference only to break distance ties.
4. The worker rechecks capacity under the rider lock, reserves a slot and schedules expiry. A rider can hold two compatible orders from one restaurant with drops within 1 km. Pickup takes the rider lock so the second acceptance sees a consistent pickup state.
5. Acceptance locks the order, offer and rider, then checks the deadline against the database clock. It atomically converts one reservation into an assignment. An expired offer cannot win even if the expiry job runs late. Cleanup releases its slot and queues another attempt.
6. Delivery releases capacity. A recovery sweep retries stranded READY orders and overdue offers. Replayed jobs check current state before changing it.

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

The `outbox` stores the topic, order reference in the payload, availability time and publication time. Redis holds the latest rider coordinates, a 60-second presence lease, Asynq tasks and rate counters. Each five-second ping refreshes presence and publishes a tracking notification.

## Trade-offs

- **PostgreSQL and Redis**. Row locks and constraints protect assignments across workers. Redis handles frequent position writes and proximity queries. Presence is checked before the acceptance transaction and can expire during a lock wait.
- **Transactional outbox**. A crash after publishing can deliver a task twice. Rechecking locked state makes retries safe at the cost of a polling interval.
- **Server-sent events**. Customers receive one-way updates over HTTP. Reconnecting loads a current authorized snapshot. A periodic refresh covers missed Pub/Sub events. ETA uses distance and assumed speed, so it cannot account for real traffic.
- **Batching**. Two nearby drops can share a pickup. Conservative eligibility can leave a slot unused. The [load tests](docs/performance.md) describe the pickup timing used in each profile.
- **Support**. Gemini selects `get_order_snapshot` or `get_delay_diagnostics`. The server authorizes the order and renders the result from stored facts. Local intent matching covers provider failures and has narrower language coverage.

See the [README](README.md) for setup, test credentials and API examples.
