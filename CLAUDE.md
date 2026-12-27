# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Commands

CI runs `golangci-lint` (v2.13, default config), then these checks:

```bash
gofmt -l .
go vet ./...
go test ./...
go test -race ./...
```

Single test: `go test ./internal/proxy/handler -run '^TestProxyHandlerRoutesRequestToBackend$' -v`

On a Windows checkout with `core.autocrlf=true`, `gofmt -l .` lists almost every file because of CRLF (there is no `.gitattributes`). Do not "fix" those files. Check the staged content instead:

```bash
git ls-files '*.go' | while read -r f; do git show ":$f" | gofmt -l | sed "s|.*|$f|"; done
```

Regenerate gRPC code after editing `internal/api/admin.proto` (run from `internal/api`; never edit `adminpb/` by hand):

```bash
protoc --go_out=. --go-grpc_out=. admin.proto
```

Full stack and end-to-end health-check scenario (needs Docker and a `.env` copied from `.env.example`):

```bash
docker compose up -d --build reverse-proxy
python3 scripts/e2e/health_check.py
```

End-to-end test of trials (starts and removes its own stack, needs no `.env`):

```bash
python3 scripts/e2e/trials/run.py
```

Load balancer benchmark (method and options in `docs/benchmark.md`; its runner tests also run in CI):

```bash
docker compose -f scripts/benchmark/compose.yml build
docker compose -f scripts/benchmark/compose.yml run --rm runner
python3 -m unittest discover scripts/benchmark
```

User-impact measurement (method and scenarios in `docs/user-impact.md`; its runner tests also run in CI):

```bash
python3 scripts/user-impact/run.py
python3 -m unittest discover scripts/user-impact
```

`package.json` is only for the API docs site: after `npm ci`, `npm run docs:validate` checks `docs/openapi.yaml`.

Run the proxy without Docker: `ADMIN_GRPC_TOKEN=development-only CONFIG_PATH=/path/to/config.json go run ./cmd/reverse-proxy`. Use a copy of the config: admin changes are written back to `CONFIG_PATH`, which falls back to `config.json` and then the tracked `configs/config.json`.

## Architecture

Two processes: `cmd/reverse-proxy` owns all state, and `cmd/admin-api` is a stateless HTTP-to-gRPC translator in front of it. The proxy process listens on three ports:

- public proxy port (`server.proxy_port`)
- admin gRPC (`ADMIN_GRPC_ADDR`, not `server.admin_grpc_port`, which is persisted but unused by the listener)
- operational port (`OPS_ADDR`), the only place detailed health and metrics are served

### Configuration vs. runtime state

This split is the core design, and it spans `internal/config` and `internal/proxy/runtime`:

- `config.Service` holds the persisted config. Each mutation clones the config, applies the change, fills defaults, validates, saves to disk (temp file + rename), then builds a new `config.Snapshot`.
- `runtime.Runtime` wraps it. `applyUpdate` serializes writers, runs the config mutation, then atomically swaps in a new `RuntimeState` (snapshot, HTTP client, load balancer, backend status map). Old resources are retired only after the swap.
- `BackendStatus` (health) is mutable, has its own lock, and lives in `BackendRegistry`, keyed by backend ID. `Reconcile` carries statuses across config updates, so health survives unrelated changes.

Consequences:

- All config writes must go through `Runtime` methods, not `Runtime.Config` directly, or the change is persisted but never published.
- Published snapshots are immutable. Never mutate what `State()` returns.
- Request code calls `State()` once and passes that `RuntimeState` along, so one request never mixes two configurations.
- The HTTP client and load balancer are reused unless timeouts or strategy changed. A new setting that affects either must be added to the comparison in `buildRuntimeState`.
- Components with their own derived state are either notified or check for changes themselves: an added, re-enabled or re-addressed backend triggers an immediate probe through a callback wired in `proxy.NewProxy`, while the rate limiter compares the current policy with the one its cached limiter was built from on every request.
- `HealthManager` captures `health_check` settings at `Start`; they do not change at runtime.

Backends are keyed by ID in config and health state, but by **URL** in `internal/metrics`. CPU and memory usage are on a 0-100 scale everywhere.

### Request path

`internal/proxy/handlers.go` builds the public handler: client IP resolution → rate limiting → `handler.ProxyHandler`. The order matters: `ClientIPResolver` overwrites `X-Forwarded-For` with one resolved address, trusting forwarded headers only from `TRUSTED_PROXY_CIDRS`.

`/health`, `/metrics` and `/metrics/prometheus` are registered on the public mux for every method on purpose. Otherwise they would fall through to `/` and be proxied to a backend.

Match hosts only through `Snapshot.VirtualHostForHost`, and compare domains only after `config.NormalizeHost` (letter case, port, IPv6 brackets, final dot). `VHostsByDomain` is keyed by the normalized name, while the configured spelling is what gets saved and returned. Routing and rate limiting must agree on it, or a request can be routed without its limit.

`ProxyHandler` picks the virtual host, then the longest path route matching on whole segments, then filters to enabled and healthy backends before load balancing. A request is retried at most once, on a different backend, and only for safe methods without a body. Upgrade requests get 501.

Forwarding is deliberately hand-written instead of using `httputil.ReverseProxy`. Its invariants live in `upstream.go`:

- Requests go through `Transport.RoundTrip`, never `http.Client.Do`, which would follow redirects.
- `response_timeout_ms` limits each wait for the backend, not the whole exchange. Do not add an overall deadline: it would cut off long downloads and streams.
- If the backend fails after headers were sent, the handler panics with `http.ErrAbortHandler` so the client does not mistake a truncated body for a complete one.
- A backend counts as busy until its response body is closed. Backend latency is time to headers; the request duration histogram covers the whole response.
- Failures caused by the client (`errClientGone`) must not affect backend health, error rate or latency.
- Upstream paths are built from the escaped path, so `%2F` survives.

Every attempt to reach a backend is recorded in `Runtime.Decisions` (`internal/decision`) and served by `GET /api/decisions`. A strategy implements `lb.Explainer` to report the readings its choice was based on; do not read metrics again for the explanation, as they change constantly. Recorded decisions are shared with readers and must not be modified. Never record request paths, queries or headers other than the request ID.

### Adding or changing an admin endpoint

The change crosses several layers: `admin.proto` → generated code → `internal/admin/grpc` → `Runtime` → `config.Service`, plus `internal/admin/handler` and route registration in `cmd/admin-api/main.go`.

- `docs/openapi_test.go` parses the routes in `cmd/admin-api` and fails unless `docs/openapi.yaml` matches. Update its `expectedAdminRouteCount` too.
- gRPC mutations report rejected changes as `BasicResponse{Success: false, Error: ...}` with a nil Go error. `clientErrorStatus` then picks the HTTP status by matching that message ("not found" or the `... does not exist in config:` prefixes → 404, "already exists" → 409, otherwise 400), so error wording is part of the API's behavior.
- All mutations go through `resourceMutationFailure`, which turns `config.ErrPersistence` (the change was valid but could not be saved) into a gRPC `Internal` error. The HTTP handlers use `respondAdminRPCError`, which maps gRPC codes to HTTP statuses, and `decodeAdminJSON` for request bodies.

## Project rules

- JSON config holds concrete, non-secret values; environment variables are not expanded in it. Secrets and process-level settings come from the environment.
- Never log secrets, tokens, request bodies, full authentication claims, or the path and query of a proxied request (log the configured route instead).
- Update documentation when configuration or APIs change. Files in `configs/examples/` are validated by tests.
- Performance claims in a PR need a benchmark methodology.
- Commits follow Conventional Commits with a scope, e.g. `fix(proxy): ...`.
