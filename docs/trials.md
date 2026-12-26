# Trying a change on real traffic

A trial sends a share of a route's clients to other backends and compares both
sides. This page explains how to use one. The [design](design/trials.md) explains
how it works and why.

## Before you start: plan for stopping

Stopping a trial (manually, automatically or by restarting the proxy) sends
requests back to the current backends. It does not undo what the trial backends
have already done, such as database writes, sent emails, queued messages or
cache changes. Both versions must be able to work with shared data while the
trial runs and after it stops.

For example, to rename a database column, add the new column without dropping
the old one. First make the current version keep both columns in sync, then
backfill existing rows. Make the trial version keep both columns in sync too.
Start the trial only when both versions can read and write compatible data.
Keep the old column while you may still return to that version; remove it only
after the old version is retired and you have a separate recovery plan. Plan
how to recover from unwanted side effects in the app, not in Tryout.

## Start

Start a trial for the backends of a host, or name a path route with `path`:

```bash
curl http://localhost:8081/api/trial \
  -H "Authorization: Bearer $ADMIN_API_TOKEN" \
  -d '{"domain": "app.example.com", "backend_ids": ["app-v2"], "share_percent": 5, "duration_minutes": 60}'
```

The client address decides the side, so every client stays on one side. If a
trial backend is not available or fails a request that can be retried, the
current backends step in, but the error still counts for the trial.

Only one trial runs at a time, and it lives in memory: a restart ends it.

## Read the results

`GET /api/trial` shows requests, clients, errors by kind, status classes, latency
percentiles and requests per backend for each side. `error_rate_difference` is how
much higher the trial's error rate is, with a 95% interval:

- If `low` is above 0, the trial fails more often than the current backends.
- If the interval contains 0, no difference was found yet. That is no proof that
  there is none: a few hundred requests can hide one. Wait for more.
- The interval takes into account that requests of one client are related: 2,000
  requests from 20 clients carry less information than 2,000 from 2,000 clients,
  and the interval is wider.
- A backend that answers 404 to everything has no errors. Compare the
  `status_classes` of both sides as well.

`GET /api/decisions` shows the trial and side of each recent request.

## Keep or stop

- `POST /api/trial/{id}/keep` saves the trial's backends as the route's backends.
- `POST /api/trial/{id}/stop` sends all clients back to the current backends.

A trial that was not decided ends after its duration and can still be kept
afterwards.

## When a trial ends by itself

A trial that clearly fails more often ends by itself, and all clients go back to
the current backends. The limit is 5 percentage points more errors, or what you
set as `max_error_increase`; 100 turns this off.

A version that fails every request is stopped after about 20 trial requests, if
they came from at least 10 clients. Smaller differences take longer, and so does a
version that first works and then breaks. Keep the share small.

A trial also ends if a configuration change affects what it compares, or if it
gets far more than its share, which happens when many users share one address.
Behind another proxy, set
[`TRUSTED_PROXY_CIDRS`](configuration.md#behind-another-proxy) to avoid that.
