# Load balancer benchmark

This benchmark answers one question: does `adaptive` serve the same load better
than `least-connections`, and if so, is that because it knows how busy the
backends are? How many users see an error before a bad trial stops is a
different question, answered in [user impact](user-impact.md).

## What is compared

| Setup | Strategy | Backends report CPU and memory |
| --- | --- | --- |
| `least-connections` | `least-connections` | yes, but the strategy ignores it |
| `adaptive` | `adaptive` | yes |
| `adaptive, no usage data` | `adaptive` | no, their endpoint answers 404 |

Each setup runs in two scenarios with three backends of equal weight:

- **equal:** all backends are alike;
- **overloaded:** the last backend also runs CPU-bound background work.

## Quick run with Docker

```bash
export BENCHMARK_COMMIT=$(git rev-parse --short HEAD)
docker compose -f scripts/benchmark/compose.yml build
docker compose -f scripts/benchmark/compose.yml run --rm runner
docker compose -f scripts/benchmark/compose.yml down
```

The build step is needed after every code change. The run takes about 20 minutes.
Add options at the end of the `run` command to change it, for example
`--runs 1 --duration 10` to try it out, or `--help` to list them. Results are
saved to `benchmark-results/<time>/` as `report.md` and `results.json`, which
holds every single run.

On one computer the load generator, the proxy and the backends compete for the
same CPU. Use these results to check that the benchmark works, not as published
numbers.

## Measuring on separate machines

Use one machine for the load generator, one for the proxy and admin API, and one
for each backend. All of them should have the same size and sit in one network.

1. Run `cmd/mock-backend` on each backend machine.
2. Run the proxy with a copy of `scripts/benchmark/config.json` that contains the
   backend addresses. Set `OPS_ADDR` so the load generator can reach it.
3. Run the admin API next to the proxy, with authentication enabled.
4. On the load generator, install `wrk` and Python 3.10 or newer, then run:

```bash
export ADMIN_API_TOKEN=...
python3 scripts/benchmark/run.py \
  --proxy http://PROXY:8080 --admin http://PROXY:8081 --ops http://PROXY:9091
```

Without the runner image, `wrk` uses the system clock. To rule out false timeouts,
compile `steady_clock.c` with `gcc -shared -fPIC` and set `LD_PRELOAD` to the
result.

The mock backend and the operational endpoint have no authentication. Keep all
of these machines on a private network.

## Method

- `wrk` keeps a fixed number of connections busy (closed loop). Every request
  makes a backend compute a fixed number of SHA-256 hashes, so backends spend CPU
  time instead of only waiting.
- `wrk` measures time with the system clock. When that is set back, it reports
  requests as timeouts that were answered at once. Docker Desktop was seen to do
  this twice a minute, by a few milliseconds. The runner image therefore gives
  `wrk` a clock that never goes back, see `scripts/benchmark/steady_clock.c`.
- Before each run the proxy forgets all averages of the previous one. Warm-up
  traffic then fills them again and is not counted. It has to be longer than the
  5 seconds between two collections of backend usage.
- Each setup runs five times by default. The order is shuffled within every
  repetition, from a fixed seed, so that slow changes of the machine affect all
  setups alike.
- Health checks are off, so that an overloaded backend stays available and only
  the strategy decides where requests go.
- In containers with a CPU limit, the mock backend reports usage relative to that
  limit. Otherwise every backend on one host would report the same value.

## Reading the report

Compare a difference between two setups with the ranges in brackets. If the
ranges overlap, the runs do not show which setup is better.

**Connections on busiest backend** is sampled twice per second. With three equal
backends, 33% is an even spread. A value near 100% means that the strategy sends
nearly everything to one backend at a time, even if each backend received a fair
share of requests by the end.

The report lists runs with problems, such as a backend that never reported its
usage or failed requests. Failures are counted by `wrk` and named by kind:
`connect`, `read`, `write`, `status` (400 or higher) and `timeout` (no response
within 10 seconds). A run whose setup was wrong says nothing about a strategy, so
repeat it. A few failures among many thousand requests do not change the result.

## Limits

- In a closed loop a slow response delays the next request on that connection, so
  high percentiles look better than they would for independent users. Compare
  setups with each other, and do not read the latencies as a service level.
- Three backends and one kind of request cover a small part of real traffic.
- Backends with different weights are not tested.
