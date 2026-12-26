# Design: trials (v0.2.0)

Status: implemented, part of v0.2.0.

A trial sends a small share of one route's real traffic to different backends and
compares the results with the current ones. In v0.2.0 a person decides whether to
keep the change. In v0.3.0 the proxy will decide.

Typical use: version 2 of a service runs as `app-v2`. Give it 5% of the traffic
for an hour, look at errors and latency, then keep it or stop.

## Main decisions

1. **The same client always gets the same side.** Otherwise a user would switch
   between the old and new version on every click.
2. **A trial changes backends only, not the strategy.** Both sides share the
   backends and their connection counts, so two strategies would influence each
   other and the comparison would mean little. The strategy is also one global
   setting, so keeping it would change hosts that were never tested.
3. **A restart ends the trial.** It lives in memory, and all traffic goes back to
   the current backends. Nothing about a trial is written to the configuration
   until it is kept.

## Using it

| Request | Effect |
| --- | --- |
| `POST /api/trial` | Start a trial |
| `GET /api/trial` | The running or most recent trial with its results |
| `POST /api/trial/{id}/keep` | Make the tested backends the current ones and save |
| `POST /api/trial/{id}/stop` | Send all traffic to the current backends again |

```json
{
  "domain": "app.example.com",
  "path": "/api",
  "backend_ids": ["app-v2"],
  "share_percent": 5,
  "duration_minutes": 60
}
```

- `path` names a configured path route with its own backends. Without it, the
  trial covers requests that use the backends of the virtual host itself.
- `share_percent` is 1 to 50. `duration_minutes` defaults to 60, so a forgotten
  trial ends by itself. The longest is 7 days.
- `max_error_increase` is how many percentage points more errors end the trial, 1
  to 100. It defaults to 5, and 100 never ends it.
- Only one trial runs at a time. Starting a second one returns 409.
- A trial does not start if the route or a backend does not exist, if the backends
  are the same as the current ones, or if none of them is healthy.

The ID in `keep` and `stop` prevents acting on a trial that someone else has
replaced in the meantime.

## Which requests take part

The proxy hashes the trial ID and the client address. The hash decides the side,
so nothing has to be stored and no cookie is added. The trial ID makes sure that
it is not always the same clients who test changes. For IPv6, only the first 64
bits count, because devices change the rest regularly.

The address is the one `ClientIPResolver` determined. This has consequences:

- **Everyone behind one address is one client.** If the proxy runs behind another
  proxy and `TRUSTED_PROXY_CIDRS` is not set, all users look like one client, and
  either all or none of them take part. A trial therefore stops by itself if,
  after 1,000 requests, it received more than double its share.
  With few clients this can also happen by chance: about 8% of the time with 20
  equally active clients, 1% with 100.
- **Few clients mean an uneven split.** With 20 clients and a 5% share, there is a
  36% chance that nobody takes part. With 100 clients it is below 1%.

## What happens to a request in the trial

1. The route is chosen as today. If it has an active trial and the client belongs
   to it, the trial's backends replace the current ones.
2. Health filtering and load balancing work as today.
3. If no trial backend is available, the current backends serve the request.
4. If an attempt fails and may be retried, the retry goes to the current backends.

Steps 3 and 4 protect users, but must not make the trial look better than it is.
**Requests are therefore counted for the side they were assigned to, and only the
first attempt counts.** The same rule applies to the current side. That is what
the error rate and the automatic stop use. `GET /api/trial` also reports what
each client received (`user_errors`, `rescued`, `affected_clients`). A rescued
request still counts as an error for judging. A client that gave up is not a
user error and not a rescue. None of these numbers is an input to the stop check.

As today, only safe requests without a body are retried. Writes sent to a broken
trial backend fail. An answer such as 500 is passed on, not retried. Trial
backends handle real requests, including writes, so they need access to the same
data as the current ones.

## Results

Both sides are measured over the same time and for the same route:

| Value | Meaning |
| --- | --- |
| Requests and clients | How much the result is based on |
| Errors | 5xx answers, timeouts, failed connections, broken-off responses, no backend available |
| Status classes | 2xx to 5xx. A version that answers 404 to everything has no errors, but shows up here |
| Client gave up | Not an error, but a slow side has more of them |
| User errors | Requests that ended in an error for the client. Not used to stop the trial |
| Rescued | The first attempt failed, and the client still finished without an error |
| Affected clients | Clients that saw at least one user error, counted up to 1,000 |
| Latency p50, p95, p99 | Time until the response headers, for requests that got an answer |
| Requests per backend | Shows whether a new backend received traffic at all |

`GET /api/trial` also returns the difference in error rate with a 95% interval
(Newcombe). It gives no verdict, as the interval has limits that a person must
weigh:

- **It needs enough requests.** In a simulation with 0.1% errors normally and 1.1%
  in a 5% trial, 200 trial requests revealed the difference 71% of the time, 500
  requests 94%, and 1,000 nearly always.
- **It takes into account that requests of one client are not independent.**
  See below.

### Clients that send many requests

A client with a broken account or an old app may fail every request. If the
interval treated its requests as independent, a few such clients would look like
strong evidence. The interval is therefore based on how many independent requests
the requests of a side are worth:

1. **Clients are hashed into 4,096 groups per side.** Each group counts requests
   and errors, so memory is fixed at 64 KiB per side. With fewer clients than
   groups, a group is almost always one client.
2. **Each side measures how unevenly its errors are spread** over the groups,
   compared with independent requests (the design effect).
3. **A side without errors cannot measure that.** Both sides serve the same kind
   of clients, so the correlation between requests of one client is also
   estimated from both sides together, and applied to the group sizes of each.
4. **The more cautious of the two wins.** The requests of a side, divided by it,
   are what the side is worth. One client is worth one request.
5. **Few clients make the spread itself uncertain.** The interval uses Student's
   t with one less degree of freedom than the side has groups, instead of the
   normal distribution.

Without errors on either side nothing can be measured, and the interval is the
one for independent requests.

In simulations of two equal sides, the interval excluded 0 in these shares of
2,000 runs, where 5% is intended. The 18% mentioned in an earlier version of this
document only counted alarms against the trial.

| Clients | Before | Now |
| --- | --- | --- |
| 20 in the trial, 50 requests each, 1% fail every request | 90% | 6% |
| The same with 100 clients | 72% | 4% |
| 50 clients, a few send most requests, 5% fail every request | 76% | 8% |
| 5,000 clients, 3 requests each, 2% fail every request | 26% | 6% |
| Independent requests, 1% errors | 4-5% | 3-4% |

A real difference is still found about as often between independent requests: 0.1%
against 1.1% errors with 100 clients sending 5 requests each, 95% of the time
before and after. When whole clients fail, 1% against 5% of 100 clients, it is
found 80% of the time instead of 97%. That is the price of not trusting 2,000
requests that come from only 100 clients.

Limits: when more clients share the groups, those in one group are judged
together, which makes the interval a little wider. Clients behind one address
count as one client, as everywhere in a trial. `TestIntervalKeepsFalseAlarmsRare`
in `internal/trial` repeats a smaller version of these simulations.

A trial also cannot show whether the new backends can carry **all** traffic. They
only received a small share, which can make them look faster than they will be.

## When a trial ends

| Reason | Can still be kept |
| --- | --- |
| `kept` | - |
| `stopped` by a person | no |
| `expired` after its duration | yes |
| `share_exceeded`, see above | no |
| `too_many_errors`, see below | no |
| `config_changed` | no |

Configuration changes are never blocked, as an operator may need them in an
emergency. A trial ends with `config_changed` when a change affects what it
compares: the backends or path routes of the host, the URL, weight or enabled state
of a backend involved, the strategy, or the timeouts. All routes of the host count,
because another route can take requests away from the tested one. Disabling the
trial backend is therefore also a quick way to end a trial. An expired trial can
only be kept while none of this has changed.

A trial cannot be kept while none of its backends is healthy, as that would take
the route down.

Results stay readable until the next trial or a restart.

### Stopping a broken version

The proxy stops a trial that fails clearly and considerably more often. It does not
keep one by itself, that is for v0.3.0.

Looking at a 95% interval again and again would raise a false alarm sooner or
later. The rule is therefore stricter than the interval in the results:

- The trial is checked at 20 trial requests, and then each time there are 25% more.
  About 50 checks cover a million requests.
- Each check uses 3.5 standard errors instead of 1.96, so a single one is wrong in
  about 0.02% of cases, and all 50 together in about 1%.
- The low end of that interval must be above `max_error_increase`. A slightly worse
  version is left for a person to judge.
- Both sides need 10 clients, and 5 of the trial must have seen errors. One broken
  client can never stop a trial.

In simulations with two equal sides or a difference below the limit, 0 of 1,200
trials were stopped within 3,000 trial requests. Broken versions were stopped after
this many trial requests, compared with 1% errors on the current side:

| Errors in the trial | Median | Nine of ten trials |
| --- | --- | --- |
| Every request | 20 | 20 |
| Half of the requests | 20 | 25 |
| One third of the clients, always | 31 | 61 |
| One in five requests | 61 | 119 |
| One in ten requests | 568 | 1,110 |

**Limit: a version that breaks late is found late.** The rule looks at all requests
since the start, so good ones from before hide the failures. A version that
failed every request after 1,000 good ones was stopped after 110 failures, after
10,000 good ones only after about 2,900. Judging recent requests separately would
solve this, and v0.3.0 needs it before it keeps trials by itself.

## Changes in the code

- **`internal/trial` (new):** the definition, the assignment of clients, counters
  and the interval. Counters have a fixed size: latency uses a histogram with
  buckets about 10% apart, because those of `DurationHistogram` are too coarse to
  compare two sides. Distinct clients are counted up to 1,000 per side, and
  requests and errors in 4,096 client groups per side for the interval.
- **`RuntimeState`:** gets a pointer to the trial, so a request sees one consistent
  combination of configuration and trial. The definition never changes. Each side
  has a lock for its counters, and the end of the trial is atomic. Expiry is
  checked when a request or an admin call arrives, so no timer is needed.
- **`Runtime`:** starts, keeps and stops trials under `updateMu`. `applyUpdate`
  compares the trial's baseline with the new snapshot. Keeping a trial is a normal
  `applyUpdate`, so if saving fails, nothing changes and the trial goes on.
- **`config.Service`:** one new change, setting the backends of a route.
- **`ProxyHandler`:** picks the side after the route is known, and records the
  result once the response has ended. Without a trial this costs one nil check.
- **Decision log:** decisions get the trial ID and side, so `GET /api/decisions`
  shows which requests took part.
- **Admin API:** four operations through `admin.proto`, gRPC, HTTP and OpenAPI,
  using `resourceMutationFailure` and `respondAdminRPCError` like backends do.

## Work, in order

1. Let `adaptive` retry a backend that failed (v0.1.1). Until then, a failing
   backend inside a trial may get no more requests, and the trial would look fine.
2. `internal/trial` with unit tests for assignment, counting and the interval.
3. Routing and lifecycle in `Runtime` and `ProxyHandler`, with race tests for
   starting, keeping and stopping under load.
4. Admin API, OpenAPI description and user documentation.
5. An end-to-end test with Docker: a good and a broken version, kept and stopped.
   It must send different client addresses, or all load lands on one side. See
   `scripts/e2e/trials`.

v0.2.0 is done when this test passes and the benchmark shows no slowdown without a
trial.

### Cost without a trial

Measured on 2026-12-19 against commit `69420d9`, the last one without trial
routing. `v0.1.1` already contains it, so it is no baseline.

| | Before trials | With trial routing, none running |
| --- | --- | --- |
| CPU time per request | 81.6 µs | 80.7 µs |
| p50 | 3.1 ms | 3.1 ms |
| p99 | 56.0 ms | 55.9 ms |

Values are medians of 40 rounds. Both proxies ran all the time with one CPU each,
and in every round each got 4 seconds of load in random order: 60 connections to
`/work?rounds=0` of the backends in `scripts/benchmark/compose.yml`, so that the
proxy was the bottleneck. The paired difference in CPU time was -1.8%, with a 95%
interval from -5.7% to +4.7%. No slowdown was found, but one of a few percent
would not have been noticed on this computer, which also ran the load generator.

## Not included

- Decisions by the proxy (v0.3.0).
- Trials of strategies, timeouts or rate limits.
- Several trials at once, or changing the share of a running one.
- Trials across several proxy instances.
- Prometheus metrics and a Grafana panel for trials.
