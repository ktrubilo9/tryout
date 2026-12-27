# How many users see an error

The [load balancer benchmark](benchmark.md) asks which strategy serves a load
better. This asks a different question: when a trial version fails, how long
until Tryout stops it, how many requests failed, and how many users saw an error.

A request can fail and still be answered by the current version. Those users
saw nothing wrong. The report shows both numbers.

## Scenarios

Scenarios are JSON files in `scripts/user-impact/scenarios/`. The program runs
every file there. Adding one does not require a change to the program.

Four come with the repository:

| Scenario | Fault | What should happen |
| --- | --- | --- |
| `sound` | none | the trial keeps running and nobody sees an error |
| `drops-every-request` | `/` closes the connection | the trial stops; the current version answers, so users see nothing wrong (for requests that can be retried; the runner sends only `GET`, while a `POST` to this version would get a `502`) |
| `answers-500` | `/` answers 500, `/health` stays 200 | the trial stops and users see the error |
| `one-in-ten` | `/` answers 500 on 10% of requests, `/health` stays 200 | the trial runs longer before stopping, and users see the errors |

The first three use 80 clients and up to two requests per client; `one-in-ten`
uses 600 clients and up to eight requests per client. Every scenario uses a
share of 50%. A trial can stop itself only once both sides have at least 10
clients and the trial has had about 20 requests, so a smaller load would often
still be running for lack of evidence. `/health` stays successful in every
scenario: a version that fails its health check is removed before a trial can
watch it.

The automatic stop is unchanged. These runs measure it.

## Run

Docker is required. From the repository root:

```bash
python3 scripts/user-impact/run.py
```

That builds the stack, runs each scenario three times, writes
`user-impact-results/<time>/report.md` and `results.json`, and removes the
containers. The stack listens on `127.0.0.1:18180` and `127.0.0.1:18181`, and
its Compose project is `tryout-user-impact`.

```bash
python3 scripts/user-impact/run.py --runs 1 --scenario sound
python3 scripts/user-impact/run.py --help
```

Three runs show a range. They are not a published confidence interval: the
proxy, the backends and this program share one computer. Use the range to see
whether two versions of Tryout differ by more than the noise.

The report records the git commit, the output of `reverse-proxy -version`, the
scenario settings, and for each scenario the median, lowest and highest of:

- seconds from the trial's start until it ended (or that it was still running);
  the runner sends one request at a time, so the seconds mostly show how fast
  it sends, and the number of failed requests and affected users is the better
  number to compare;
- failed requests, counting the first attempt, including failures the current
  version then answered;
- requests that ended in an error for the user;
- users who saw such an error.

## Add a scenario

Create `scripts/user-impact/scenarios/<name>.json`:

```json
{
  "name": "one-in-five",
  "summary": "One request in five answers 500.",
  "clients": 200,
  "share_percent": 50,
  "requests_per_client": 4,
  "drop_requests": false,
  "fail_status": 500,
  "fail_percent": 20
}
```

`share_percent` is at most 50, which is as much as a trial accepts. `fail_status`
0 with `drop_requests` false is a version without a fault. A scenario does one
or the other, not both: dropping the connection would hide the status.
`max_error_increase` is optional; leaving it out uses the normal limit of 5
percentage points, and 100 means the trial does not stop for errors.

The trial backend reads `DROP_REQUESTS`, `FAIL_STATUS` and `FAIL_PERCENT`.
An empty percent means every request. Those variables apply only to `/`.
