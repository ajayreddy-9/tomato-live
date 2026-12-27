# Local dispatch measurements

## Burst with batch pickup

The 200-order burst retained its five-second arrival window, 100 riders, capacity of two and ten-second delivery hold. With `-pickup-wait 6s`, riders picked up as soon as both offers were accepted or the wait expired.

| Metric | Immediate pickup | Batch pickup |
|---|---:|---:|
| Orders delivered | 200/200 | 200/200 |
| First persisted offer p95 | 10,530.5 ms | 300.8 ms |
| First observed offer p95 | 10,931 ms | 703 ms |
| Acceptance response p95 | 10,933 ms | 706 ms |
| Peak active assignments per rider | 1 | 2 |
| Duplicate assignments / capacity violations | 0 / 0 | 0 / 0 |

The batch run took 16.014 seconds, audited 600 rider counter updates and finished with zero pending offers or remaining orders.

## Two-minute Docker run with clock checks

The test released 300 orders over 120 seconds to 100 moving riders with capacity two. Riders accepted available offers before immediate pickup and held orders for ten seconds. The final READY response arrived at 119.608 seconds. All 300 deliveries completed in 130.643 seconds.

| Metric | Result |
|---|---:|
| First persisted offer p50 / p95 / max | 158.5 / 286.4 / 345.4 ms |
| First observed offer p95 | 676 ms |
| Acceptance response p95 / max | 681 / 885 ms |
| Payment webhook HTTP 200 / 401 | 300 / 0 |
| Location writes | 2,700 |
| Peak active plus reserved | 1 of 2 slots |
| Audited rider counter updates | 900 |
| Duplicate assignments / capacity violations | 0 / 0 |
| Client errors / remaining orders / pending offers | 0 / 0 / 0 |

The API, PostgreSQL and Redis ran in Docker under Colima with two vCPUs and 3 GiB RAM. The simulator ran on the Mac host. The clock check measured zero seconds of skew at startup. API request logs confirmed all 300 webhook responses.

An earlier Docker run recorded 21 webhook authorization failures. The host entered idle sleep for intervals longer than the five-minute timestamp tolerance. The exact cause remains unconfirmed. The load script now inhibits macOS idle sleep and checks clock skew before sending orders.

## Earlier profiles with immediate pickup

Both profiles completed with zero client errors, duplicate assignments, capacity violations or remaining orders. These are individual local measurements from the final local load run after pickup and batch acceptance were serialized through the rider lock.

| Metric | Burst | Two-minute profile |
|---|---:|---:|
| Orders started / delivered | 200 / 200 | 300 / 300 |
| Time until final READY response | 4.982 s | 119.611 s |
| Total elapsed including simulated deliveries | 24.527 s | 130.663 s |
| Rider location writes | 500 | 2,700 |
| First persisted offer, p50 | 280.8 ms | 163.5 ms |
| First persisted offer, p95 | 10,530.5 ms | 304.4 ms |
| First persisted offer, maximum | 10,939.8 ms | 1,912.9 ms |
| First observed offer, p95 | 10,931 ms | 686 ms |
| Acceptance response, p95 | 10,933 ms | 693 ms |
| Acceptance response, maximum | 11,357 ms | 2,099 ms |
| Committed rider counter updates audited | 620 | 900 |
| Peak active plus reserved per rider | 2 | 1 |
| Offers cancelled before acceptance / accepted | 10 / 200 | 0 / 300 |

The two-minute target applies to arrivals. Riders held orders for ten simulated seconds after pickup, so the final deliveries occurred after the arrival window. Polling every 500 ms contributes to the difference between stored and observed latency.

In the 200-order 5-second burst, route batching requires the rider's first assigned order to remain `READY` (same restaurant, destination within 1 km). Because the simulator immediately marks accepted orders `PICKED_UP`, the second wave of orders waits for the 10-second simulated deliveries to release slots—raising burst p95/max first-offer latency compared to the pre-batching baseline. Ten batched offers whose first order transitioned to `PICKED_UP` before acceptance were cancelled and retried automatically with zero capacity violations or duplicate assignments.

Each profile ran the API image and worker together in Colima (2 vCPUs, 3 GiB RAM) with fresh PostgreSQL 16 and Redis 7 containers using in-memory storage. The client ran on the Mac host. Both profiles used 100 moving riders with two slots each. The audit required exactly one accepted offer matching each delivered order, no pending offers, no leaked counters and no over-capacity counter updates. No live model calls or public network latency are included. See the [reproduction commands](../README.md#dispatch-load-tests).
