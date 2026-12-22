# Local dispatch measurements

Both profiles completed with zero client errors, duplicate assignments, capacity violations or remaining orders. These are individual local measurements of the API at commit 7c9b1a5, not production guarantees.

| Metric | Burst | Two-minute profile |
|---|---:|---:|
| Orders started / delivered | 200 / 200 | 300 / 300 |
| Time until final READY response | 4.983 s | 119.605 s |
| Total elapsed including simulated deliveries | 18.544 s | 130.647 s |
| Rider location writes | 400 | 2,700 |
| First persisted offer, p50 | 149.8 ms | 160.4 ms |
| First persisted offer, p95 | 267.6 ms | 281.9 ms |
| First persisted offer, maximum | 2,943.0 ms | 374.3 ms |
| First observed offer, p95 | 650 ms | 679 ms |
| Acceptance response, p95 | 652 ms | 684 ms |
| Acceptance response, maximum | 2,963 ms | 758 ms |
| Committed rider counter updates audited | 600 | 900 |
| Peak active plus reserved per rider | 2 | 2 |

The two-minute target applies to arrivals. Riders held orders for ten simulated seconds after pickup, so the final deliveries occurred after the arrival window. Polling every 500 ms contributes to the difference between stored and observed latency. The burst reached a longer tail despite a similar p95. No cause was isolated for the slowest offer.

One local API process ran the worker alongside HTTP in Colima with PostgreSQL 16 and Redis 7 using temporary in-memory storage. The client ran on the Mac host. Both profiles used 100 moving riders with two slots each. The audit required exactly one accepted offer matching each delivered order, no pending offers, no leaked counters and no over-capacity counter updates. No live model calls or public network latency are included. See the [reproduction commands](../README.md#dispatch-load-tests).
