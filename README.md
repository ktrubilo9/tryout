# Tryout

[![CI](https://github.com/ktrubilo9/tryout/actions/workflows/ci.yml/badge.svg)](https://github.com/ktrubilo9/tryout/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)
[![Project status: pre-alpha](https://img.shields.io/badge/status-pre--alpha-orange.svg)](#project-status)

A reverse proxy in Go that tries routing changes on real traffic before keeping them.
It started as my engineering thesis, and I use it to learn how proxies work inside.

![A broken version is stopped by the proxy](docs/images/demo.gif)

## Try a change before you keep it

Say you have a new version of a service. Give it 5% of the clients for an hour:

```bash
curl http://localhost:8081/api/trial \
  -H "Authorization: Bearer $ADMIN_API_TOKEN" \
  -d '{"domain": "app.example.com", "backend_ids": ["app-v2"], "share_percent": 5, "duration_minutes": 60}'
```

The proxy compares errors and latency of both versions. Then you keep the new one
or stop the trial. If the new version clearly fails more often, the proxy stops the
trial by itself. One that fails every request is out after about 20 requests, if they
came from at least 10 clients.

Want to see it yourself? [Run the demo](scripts/demo/README.md), or read
[how trials work](docs/trials.md).

## What else it does

- Routes by host and path, and changes its configuration while running, without a
  restart.
- Balances load with `least-connections`, `random-two` or my experimental
  `adaptive` strategy.
- Checks backend health, and retries a safe request once on another backend.
- Explains its choices: `GET /api/decisions` shows why each recent request went
  where it did.
- Limits requests per client.
- Exports Prometheus metrics and comes with a Grafana dashboard.

![Grafana dashboard during a load test](docs/images/grafana.png)

## Quick start

You need Docker with Docker Compose.

```bash
cp .env.example .env
```

Replace the example secrets in `.env`, then start everything, including two demo
backends:

```bash
docker compose up --build
```

After a few seconds, send a request:

```bash
curl -H "Host: app.example.local" http://localhost:8080/
```

| Service | Address |
| --- | --- |
| Proxy | `http://localhost:8080` |
| Admin API | `http://localhost:8081` |
| Prometheus | `http://localhost:9090` |
| Grafana | `http://localhost:3000` |

## How it works

```mermaid
flowchart TB
    Clients(["Clients"])
    You(["You"]) --> Admin["admin-api"]

    subgraph Proxy["reverse-proxy"]
        Route["Rate limit<br/>and routing"] --> Trial["Trial:<br/>pick a version"]
        Trial --> LB["Load balancer"]
        Config["Configuration"] -.-> Route
        Health["Health checks"] -.-> LB
    end

    Clients --> Route
    Admin -- "gRPC" --> Config
    LB -- "most clients" --> Current["Current version"]
    LB -- "small share" --> New["New version"]
    New -. "too many errors:<br/>trial stops" .-> Trial
```

The idea I like most here: every request works with one unchanging snapshot of the
configuration. An update builds a new snapshot and swaps it in at once, so a
request sees either the old configuration or the new one, never a mix.

## Documentation

- [Configuration](docs/configuration.md): settings, routing, rate limits, health
  checks, containers and metrics
- [Trials](docs/trials.md) and their [design](docs/design/trials.md)
- [Admin API guide](docs/api-reference.md) and
  [browsable reference](https://ktrubilo9.github.io/tryout/api/)
- [Load balancer benchmark](docs/benchmark.md)
- [User impact](docs/user-impact.md): how many users see an error before a bad trial stops
- [Changelog](CHANGELOG.md)

## Project status

This is an early preview. Configuration formats and APIs may still change; the
[changelog](CHANGELOG.md) says how to upgrade.

There is no TLS or WebSocket support yet, so put it
[behind a proxy that handles HTTPS](docs/configuration.md#behind-another-proxy).

| Version | Goal |
| --- | --- |
| 0.1 | Forward requests reliably and explain every routing decision |
| 0.2 (current) | Try a routing change on a small share of real traffic |
| 0.3 | Keep or undo the change automatically, based on its results |
| 0.4 | Show that this works, with published benchmarks and failure tests |

I track progress in the
[milestones](https://github.com/ktrubilo9/tryout/milestones).

## Contributing

Bug reports, ideas and pull requests are welcome.
[CONTRIBUTING.md](CONTRIBUTING.md) explains how to start, and
[issues](https://github.com/ktrubilo9/tryout/issues) are the place for bugs
and proposals.

## License

[MIT](LICENSE)
