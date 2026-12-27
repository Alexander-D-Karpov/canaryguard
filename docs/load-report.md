# Load test

2026-12-27 16:53 UTC, http://web. 200 canaries, target 2000 events per second for 10m0s, seed 1.

Client: linux/amd64, 2 CPU. Server: 2 CPU, 8 GB, the client runs on the same machine.

| Goal | Want | Got | |
|---|---|---|---|
| Events accepted | 2000/s | 2000/s | ok |
| Ingest p95 | 100 ms | 58.3 ms | ok |
| Control p95 under load | 200 ms | 20.7 ms | ok |
| Control errors | 0 | 0 | ok |
| Lost events | 0 | 0 | ok |
| Repeated or foreign events | 0 | 0 | ok |
| Events out of order | 0 | 0 | ok |

1200000 events accepted in 10m0s. Reading them all back from history and comparing took 44s.
Answers 429 and 503: 0, other failed attempts: 0. Both were repeated.

| Latency, ms | Requests | p50 | p95 | p99 | max |
|---|---|---|---|---|---|
| Ingest | 240000 | 7.0 | 58.3 | 168.7 | 1052.9 |
| ListProjects, no load | 300 | 4.3 | 15.0 | 23.1 | 32.3 |
| ListProjects, under load | 6000 | 5.4 | 20.7 | 49.3 | 463.4 |

| Minute | Ingest p50 | Ingest p95 | Ingest p99 | Control p95 |
|---|---|---|---|---|
| 1 | 6.8 | 56.7 | 129.1 | 18.4 |
| 2 | 5.4 | 36.0 | 86.2 | 14.3 |
| 3 | 6.0 | 26.0 | 53.1 | 13.8 |
| 4 | 7.3 | 94.2 | 357.1 | 23.7 |
| 5 | 7.4 | 43.1 | 112.5 | 19.1 |
| 6 | 7.7 | 69.6 | 176.8 | 27.1 |
| 7 | 9.5 | 101.8 | 185.6 | 26.0 |
| 8 | 7.6 | 102.4 | 362.8 | 27.8 |
| 9 | 7.1 | 52.0 | 106.1 | 20.7 |
| 10 | 6.2 | 60.5 | 130.5 | 20.9 |
