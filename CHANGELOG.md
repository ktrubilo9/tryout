# Changelog

Notable changes to Tryout, newest first. Versions follow
[Semantic Versioning](https://semver.org). Before 1.0.0, a minor version may
change configuration formats and behavior; such changes are listed under
"Upgrading".

## [Unreleased]

### Upgrading from 0.2.0

- `reverse_proxy_cpu_percent` and `reverse_proxy_memory_percent` are the proxy
  process, as a percent of the machine. They used to be the whole machine, so a
  busy database on the same host made the proxy look busy. The names are unchanged.
- Remove `async` and `buffer_size` from `logging` in the configuration file. They
  no longer exist, and the proxy does not start with unknown settings. Check your
  file with `reverse-proxy -check-config`.
- Log lines have a new format, `time=... level=... msg="..." key=value`, and some
  fields of request entries changed: the backend is always called `backend`, the
  status `status`, the time `duration_ms` and an error `error`.

### Added

- A user-impact run, `python3 scripts/user-impact/run.py`, measures how long a
  bad trial runs, how many requests fail, and how many users see an error.
  Scenarios are JSON files, including one version with no fault. See
  `docs/user-impact.md` (#150).
- `GET /api/trial` reports `user_errors`, `rescued` and `affected_clients` for
  each side: what clients received, beside the first-attempt error rate. The
  error rate and the automatic stop are unchanged (#140).
- `DELETE /api/security/policies/{id}` removes a security policy that no virtual
  host uses. The `default` policy cannot be removed.
- Prometheus shows the requests and errors of both sides of a trial, and the
  Grafana dashboard compares them. See "Metrics" in `docs/configuration.md`.

### Changed

- The proxy logs with `log/slog`. Entries are no longer dropped under load, and
  values chosen by a client cannot add fields to an entry.
- Request logs no longer contain the path of a request, as it can hold secrets
  such as password reset tokens. The `path` field is gone; `path_route` still
  names the configured route.

### Fixed

- CPU and memory metrics follow this process. Load from another process on the
  machine no longer changes them (#146).
- A backend that gets another URL or is enabled again no longer receives requests
  for a moment on the strength of its old health. A probe of the old URL no longer
  counts for the new one.
- A backend that changes while it is being checked is checked again right away.
  Before, it had to wait for the next scheduled check.

## [0.2.0] - 2026-12-26

### Upgrading from 0.1.1

- **The project is now called Tryout.** It was called Edge Proxy. The repository and Go
  module are `github.com/ktrubilo9/tryout`, and release archives start with `tryout_`.
  The programs, metrics and configuration keep their names.
- Path routes other than `/` that end with a trailing slash (such as `/api/`)
  and duplicate path routes on the same virtual host are now rejected by
  configuration validation instead of being silently ignored at request time.
  Remove trailing slashes and duplicates before upgrading.
- The containers run as user 10001 instead of root. If you mount a directory for
  the configuration, make it writable for this user, for example with
  `chown -R 10001:10001`. Otherwise changes made through the admin API cannot be
  saved.

### Added

- `reverse-proxy -check-config` checks a configuration file and lists every
  independent problem, without opening a port or changing the file.
- `random-two` load balancing draws two backends in proportion to `weight` and
  uses the one with fewer active connections. Weight is not applied again when
  the two are compared.
- Trials: test other backends on a share of real clients, then keep or stop
  them, with `POST /api/trial` and related operations of the admin API. See
  `docs/trials.md`. The interval for the difference in error rates takes into
  account that requests of one client are related.
- A trial ends by itself if its error rate is clearly more than 5 percentage points
  above that of the current backends. `max_error_increase` changes the limit.
- `GET /api/decisions` shows the trial and side of a request.
- Rate limiting: a `429` response now carries a `Retry-After` header with the
  whole number of seconds, at least 1, until the next request will be allowed.
- Response trailers reach the client. Request trailers are not supported yet.

### Fixed

- Saving the configuration flushes the temporary file to disk before replacing
  the old file, so after a power cut the file holds either the old or the new
  configuration. A failed save no longer leaves the temporary file behind.
- The Grafana dashboard shows backend latency in milliseconds. It was labelled as
  seconds before.

## [0.1.1] - 2026-12-14

### Fixed

- `adaptive` uses a backend again after it has recovered. Under light load, a
  single failure could exclude a backend until the load rose or the proxy was
  restarted. A backend without active requests now always has a chance of up to 2%
  to be chosen.
- The first failure of a backend no longer counts as an error rate of 100%.
- A path route without backends always uses those of its virtual host. If a
  shorter matching route was listed first, its backends were used instead. Check
  hosts that combine both kinds of routes before you upgrade.
- The admin API answers 500 instead of 400 if server, load balancer or security
  settings cannot be saved, 404 instead of 500 for the security settings of an
  unknown host, and 413 instead of 400 if such a request is too large.

## [0.1.0] - 2026-12-13

The first preview release: request forwarding, health checks and metrics are now
reliable, and the proxy can explain where it sent a request.

### Upgrading from 0.1.0-alpha

- **Health check settings have a new format.** `interval_seconds`,
  `timeout_seconds` and `healthy_threshold` are replaced by `probe`, `schedule`,
  `thresholds` and others. Copy the `health_check` section of
  `configs/config.json` and adjust it.
- **Unknown settings are an error.** The proxy does not start if the
  configuration contains a setting it does not know.
- **Rate limits are much stricter.** `rate_per_ip` now means requests per
  `window_sec`. It used to be applied per second, so 100 requests per 60 seconds
  allowed 100 every second. Check every enabled policy.
- **`env:` placeholders in the configuration are no longer supported.** Use
  concrete backend URLs.
- **`response_timeout_ms` limits each wait for the backend**, not the whole
  response. The fixed limit of 30 seconds per request is gone.
- Domains that differ only in letter case, port or a final dot are rejected as
  duplicates.
- Redirects from backends are passed to the client instead of being followed.
- HTTP upgrades such as WebSocket are answered with 501.
- Metrics count more failures than before: backend 5xx responses are included.
  Dashboards and alerts may need new thresholds.

### Added

- `GET /api/decisions` shows why the proxy chose a backend for recent requests.
- Health checks with a worker pool, thresholds, jitter, recovery backoff and
  optional passive checks based on real traffic.
- `reverse_proxy_request_duration_seconds`, a histogram of complete request
  durations.
- An OpenAPI description of the admin API and a browsable reference.
- A benchmark for the load-balancing strategies, described in
  `docs/benchmark.md`.
- `-version` for `reverse-proxy` and `admin-api`.

### Fixed

- Responses that break off are no longer passed on as complete.
- Streamed responses reach the client as they arrive.
- Base paths in backend URLs and encoded slashes in request paths are kept.
- Hop-by-hop headers are removed in both directions.
- `least-connections` respects weights and spreads requests between idle
  backends.
- `adaptive` no longer fails with weights of 5 and above, never selects disabled
  backends, and no longer sends all requests to one backend because of outdated
  usage data.
- Connections count as active until the response has been sent.
- Client disconnects no longer count against a backend.
- Changed rate limit policies apply to the next request.
- Host names match regardless of letter case or a final dot, for routing and rate
  limits alike.
- Clients can no longer create unlimited metrics by inventing HTTP methods.
- Both programs finish running requests before they exit.

### Known limitations

- `adaptive` is experimental. It spreads connections less evenly than
  `least-connections`.

## [0.1.0-alpha] - 2026-07-14

First public version.

[Unreleased]: https://github.com/ktrubilo9/tryout/compare/v0.2.0...HEAD
[0.2.0]: https://github.com/ktrubilo9/tryout/compare/v0.1.1...v0.2.0
[0.1.1]: https://github.com/ktrubilo9/tryout/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/ktrubilo9/tryout/compare/v0.1.0-alpha...v0.1.0
[0.1.0-alpha]: https://github.com/ktrubilo9/tryout/releases/tag/v0.1.0-alpha
