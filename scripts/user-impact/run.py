"""Measures how many users see an error before a bad trial stops.

One scenario is one JSON file in scenarios/. This program loads whichever files
are there, runs each one, and always removes its containers.

    python3 scripts/user-impact/run.py
    python3 scripts/user-impact/run.py --runs 1 --scenario answers-500
"""

from __future__ import annotations

import argparse
import http.client
import json
import os
import platform
import re
import statistics
import subprocess
import sys
import time
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Callable

COMPOSE_FILE = Path(__file__).with_name("compose.yml")
SCENARIOS = Path(__file__).with_name("scenarios")
REPO_ROOT = COMPOSE_FILE.parents[2]
PROXY = ("127.0.0.1", 18180)
ADMIN = ("127.0.0.1", 18181)
ADMIN_TOKEN = "user-impact-only-api-token"
DOMAIN = "app.example.com"
NAME = re.compile(r"^[a-z0-9]+(?:-[a-z0-9]+)*$")
DEFAULT_MAX_ERROR_INCREASE = 5


def load_scenarios(directory: Path) -> list[dict[str, Any]]:
    """Reads every scenario. The runner has no list of them."""
    paths = sorted(path for path in directory.glob("*.json") if path.is_file())
    if not paths:
        raise ValueError(f"no scenarios in {directory}")
    scenarios = [_scenario(path) for path in paths]
    names = [scenario["name"] for scenario in scenarios]
    if len(names) != len(set(names)):
        raise ValueError(f"two scenarios share a name: {names}")
    return scenarios


def _scenario(path: Path) -> dict[str, Any]:
    try:
        parsed = json.loads(path.read_text())
    except json.JSONDecodeError as error:
        raise ValueError(f"{path.name} is not JSON: {error}") from error
    if not isinstance(parsed, dict):
        raise ValueError(f"{path.name} must be an object")
    required = (
        "name", "summary", "clients", "share_percent", "requests_per_client",
        "drop_requests", "fail_status", "fail_percent",
    )
    missing = [key for key in required if key not in parsed]
    if missing:
        raise ValueError(f"{path.name} is missing {', '.join(missing)}")
    scenario = {key: parsed[key] for key in required}
    if "max_error_increase" in parsed:
        scenario["max_error_increase"] = parsed["max_error_increase"]
    _validate(path.name, scenario)
    return scenario


def _validate(filename: str, scenario: dict[str, Any]) -> None:
    name, summary = scenario["name"], scenario["summary"]
    if not isinstance(name, str) or NAME.fullmatch(name) is None:
        raise ValueError(f"{filename}: name must be lowercase words separated by hyphens")
    if not isinstance(summary, str) or not summary.strip():
        raise ValueError(f"{filename}: summary must explain the scenario")
    _count(filename, "clients", scenario["clients"], minimum=20)
    _count(filename, "share_percent", scenario["share_percent"], minimum=1, maximum=50)
    _count(filename, "requests_per_client", scenario["requests_per_client"], minimum=1)
    if not isinstance(scenario["drop_requests"], bool):
        raise ValueError(f"{filename}: drop_requests must be true or false")
    status, percent = scenario["fail_status"], scenario["fail_percent"]
    if not isinstance(status, int) or status != 0 and not 400 <= status <= 599:
        raise ValueError(f"{filename}: fail_status must be 0 or an HTTP status from 400 to 599")
    _count(filename, "fail_percent", percent, minimum=0, maximum=100)
    if status == 0 and percent != 0:
        raise ValueError(f"{filename}: fail_percent requires fail_status")
    if scenario["drop_requests"] and status != 0:
        raise ValueError(f"{filename}: a scenario either drops requests or answers with a status")
    if "max_error_increase" in scenario:
        _count(filename, "max_error_increase", scenario["max_error_increase"], minimum=1, maximum=100)


def _count(filename: str, key: str, value: object, minimum: int, maximum: int | None = None) -> None:
    if isinstance(value, bool) or not isinstance(value, int):
        raise ValueError(f"{filename}: {key} must be a whole number")
    if value < minimum or maximum is not None and value > maximum:
        limit = f"at least {minimum}" if maximum is None else f"from {minimum} to {maximum}"
        raise ValueError(f"{filename}: {key} must be {limit}")


def scenario_env(scenario: dict[str, Any]) -> dict[str, str]:
    """Environment for the trial backend. An unused fault is left unset."""
    if scenario["fail_status"] == 0:
        status, percent = "", ""
    else:
        status, percent = str(scenario["fail_status"]), str(scenario["fail_percent"])
    return {
        "DROP_REQUESTS": "true" if scenario["drop_requests"] else "false",
        "FAIL_STATUS": status,
        "FAIL_PERCENT": percent,
    }


def fault_text(scenario: dict[str, Any]) -> str:
    if scenario["drop_requests"]:
        return "closes every request"
    if scenario["fail_status"]:
        return f"HTTP {scenario['fail_status']} on {scenario['fail_percent']}% of /"
    return "none"


def max_error_increase_text(scenario: dict[str, Any]) -> str:
    if "max_error_increase" in scenario:
        return f"{scenario['max_error_increase']} pp"
    return f"{DEFAULT_MAX_ERROR_INCREASE} pp (default)"


def seconds_until_end(started_at: str, ended_at: str) -> float | None:
    """Seconds from the proxy's own timestamps, or None when the trial is still running."""
    if not ended_at:
        return None
    start = datetime.fromisoformat(started_at.replace("Z", "+00:00"))
    end = datetime.fromisoformat(ended_at.replace("Z", "+00:00"))
    return (end - start).total_seconds()


def spread(values: list[float]) -> dict[str, float]:
    if not values:
        raise ValueError("spread needs at least one value")
    return {
        "min": float(min(values)),
        "median": float(statistics.median(values)),
        "max": float(max(values)),
    }


def format_range(values: list[float], digits: int) -> str:
    """Median and the lowest and highest run, as in the load-balancer benchmark."""
    shown = spread(values)
    return f"{shown['median']:.{digits}f} ({shown['min']:.{digits}f}–{shown['max']:.{digits}f})"


def render_report(result: dict[str, Any]) -> str:
    lines = [
        "# User impact",
        "",
        f"Commit `{result['commit']}` · Tryout `{result['version']}` · {result['machine']}",
        "",
        "How long a trial ran before it ended, how many of its requests failed,",
        "and how many users saw an error. A cell is the median of the runs and, in",
        "brackets, the lowest and highest. Failed requests are the trial's first",
        "attempts. Users who saw an error are clients that received one.",
        "",
        "| Scenario | Ended | Seconds | Failed requests | Requests users saw fail | Users who saw an error |",
        "| --- | --- | --- | --- | --- | --- |",
    ]
    by_name = {scenario["name"]: scenario for scenario in result["scenarios"]}
    for name, runs in _grouped(result["runs"]):
        lines.append(
            f"| {name} | {_ended_cell(runs)} | {_seconds_cell(runs)} | "
            f"{format_range([run['failed_requests'] for run in runs], 0)} | "
            f"{format_range([run['user_errors'] for run in runs], 0)} | "
            f"{_users_cell(runs)} |"
        )
    lines.extend(["", "## Settings", ""])
    lines.append("| Scenario | Clients | Share | Requests per client | Max error increase | Fault | Summary |")
    lines.append("| --- | --- | --- | --- | --- | --- | --- |")
    for scenario in result["scenarios"]:
        lines.append(
            f"| {scenario['name']} | {scenario['clients']} | {scenario['share_percent']}% | "
            f"{scenario['requests_per_client']} | {max_error_increase_text(scenario)} | "
            f"{fault_text(scenario)} | {scenario['summary']} |"
        )
    lines.extend(["", "## Runs", ""])
    for run in result["runs"]:
        if run["seconds"] is None:
            timing = "still running"
        else:
            timing = f"{run['end_reason']} after {run['seconds']:.3f}s"
        lines.append(
            f"- {run['scenario']} run {run['repetition']}: {timing}, "
            f"{run['failed_requests']} failed requests, {run['user_errors']} seen by users, "
            f"{run['affected_clients']} users"
        )
    lines.extend([
        "",
        f"Started {result['started_at']}. {result['runs_per_scenario']} run"
        f"{'' if result['runs_per_scenario'] == 1 else 's'} of each scenario.",
        "The containers were removed afterwards.",
        "",
    ])
    # Referenced so a renamed scenario cannot silently disappear from the table.
    if set(by_name) != {run["scenario"] for run in result["runs"]}:
        raise ValueError("the report's runs do not match its scenarios")
    return "\n".join(lines)


def _grouped(runs: list[dict[str, Any]]) -> list[tuple[str, list[dict[str, Any]]]]:
    groups: list[tuple[str, list[dict[str, Any]]]] = []
    for run in runs:
        if groups and groups[-1][0] == run["scenario"]:
            groups[-1][1].append(run)
        else:
            groups.append((run["scenario"], [run]))
    return groups


def _ended_cell(runs: list[dict[str, Any]]) -> str:
    ended = sum(run["seconds"] is not None for run in runs)
    if ended == len(runs):
        return "yes"
    if ended == 0:
        return "no"
    return f"{ended} of {len(runs)}"


def _seconds_cell(runs: list[dict[str, Any]]) -> str:
    taken = [run["seconds"] for run in runs if run["seconds"] is not None]
    if not taken:
        return "still running"
    cell = format_range(taken, 3)
    if len(taken) != len(runs):
        return f"{cell}; still running on {len(runs) - len(taken)}"
    return cell


def _users_cell(runs: list[dict[str, Any]]) -> str:
    cell = format_range([run["affected_clients"] for run in runs], 0)
    if any(run["affected_clients_at_least"] for run in runs):
        return f"at least {cell}"
    return cell


def compose(env: dict[str, str], *args: str, check: bool = True,
            capture: bool = False) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        ["docker", "compose", "-f", str(COMPOSE_FILE), *args],
        check=check, text=True, capture_output=capture,
        env={**_base_env(), **env},
    )


def _base_env() -> dict[str, str]:
    return dict(os.environ)


def call(address: tuple[str, int], method: str, path: str, headers: dict[str, str],
         body: str | None = None) -> tuple[int, str]:
    connection = http.client.HTTPConnection(*address, timeout=10)
    try:
        connection.request(method, path, body=body, headers=headers)
        response = connection.getresponse()
        return response.status, response.read().decode()
    finally:
        connection.close()


def admin(method: str, path: str, body: dict[str, Any] | None = None) -> Any:
    status, text = call(
        ADMIN, method, path,
        {"Authorization": f"Bearer {ADMIN_TOKEN}", "Content-Type": "application/json"},
        None if body is None else json.dumps(body),
    )
    if status != 200:
        raise RuntimeError(f"{method} {path} returned {status}: {text.strip()}")
    return json.loads(text)


def send(client: str) -> None:
    call(PROXY, "GET", "/", {"Host": DOMAIN, "X-Forwarded-For": client})


def wait_for(description: str, condition: Callable[[], bool], timeout: float = 90) -> None:
    deadline = time.monotonic() + timeout
    last_error: Exception | None = None
    while time.monotonic() < deadline:
        try:
            if condition():
                return
        except (OSError, http.client.HTTPException, RuntimeError) as error:
            last_error = error
        time.sleep(0.2)
    raise TimeoutError(f"Timed out waiting until {description}, last error: {last_error!r}")


def wait_until_healthy() -> None:
    wait_for(
        "both backends are healthy",
        lambda: all(backend.get("active") for backend in admin("GET", "/api/backend")),
    )


def client_addresses(count: int) -> list[str]:
    # 198.18.0.0/15 is set aside for benchmarks. Each address is one client.
    return [f"198.18.{i // 250}.{i % 250 + 1}" for i in range(count)]


def measure(scenario: dict[str, Any], repetition: int) -> dict[str, Any]:
    """Sends the scenario's load and reads the trial the proxy recorded."""
    body: dict[str, Any] = {
        "domain": DOMAIN,
        "backend_ids": ["app-trial"],
        "share_percent": scenario["share_percent"],
    }
    if "max_error_increase" in scenario:
        body["max_error_increase"] = scenario["max_error_increase"]
    started = admin("POST", "/api/trial", body)
    if not started["running"]:
        raise RuntimeError(f"trial did not start: {started}")

    for _ in range(scenario["requests_per_client"]):
        for client in client_addresses(scenario["clients"]):
            send(client)
            if not admin("GET", "/api/trial")["running"]:
                return _observation(scenario, repetition, _settled())
    return _observation(scenario, repetition, _settled())


def _settled() -> dict[str, Any]:
    """Waits until the request count stops moving, so the last response is included."""
    trial = admin("GET", "/api/trial")
    seen = -1
    deadline = time.monotonic() + 10
    while time.monotonic() < deadline:
        count = trial["current"]["requests"] + trial["trial"]["requests"]
        if count == seen:
            return trial
        seen = count
        time.sleep(0.2)
        trial = admin("GET", "/api/trial")
    return trial


def _observation(scenario: dict[str, Any], repetition: int, trial: dict[str, Any]) -> dict[str, Any]:
    side = trial["trial"]
    return {
        "scenario": scenario["name"],
        "repetition": repetition,
        "end_reason": trial.get("end_reason") or "",
        "seconds": seconds_until_end(trial["started_at"], trial.get("ended_at") or ""),
        "requests": side["requests"],
        "failed_requests": side["errors"]["total"],
        "user_errors": side["user_errors"],
        "affected_clients": side["affected_clients"],
        "affected_clients_at_least": side["affected_clients_at_least"],
        "rescued": side["rescued"],
    }


def proxy_version(env: dict[str, str]) -> str:
    completed = compose(env, "exec", "-T", "reverse-proxy", "./reverse-proxy", "-version", capture=True)
    return completed.stdout.strip() or "unknown"


def git_commit() -> str:
    completed = subprocess.run(
        ["git", "rev-parse", "HEAD"], cwd=REPO_ROOT, check=True, capture_output=True, text=True,
    )
    return completed.stdout.strip()


def run_measurements(scenarios: list[dict[str, Any]], runs: int) -> dict[str, Any]:
    started_at = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    version = ""
    measured: list[dict[str, Any]] = []
    for scenario in scenarios:
        env = scenario_env(scenario)
        for repetition in range(1, runs + 1):
            print(f"{scenario['name']} run {repetition}...", flush=True)
            compose(env, "up", "-d", "--force-recreate", "--no-build")
            try:
                wait_until_healthy()
                if not version:
                    version = proxy_version(env)
                measured.append(measure(scenario, repetition))
                print(
                    f"  failed {measured[-1]['failed_requests']}, "
                    f"users saw {measured[-1]['user_errors']}, "
                    f"ended={measured[-1]['end_reason'] or 'still running'}",
                    flush=True,
                )
            except BaseException:
                logs = compose(
                    env, "logs", "--no-color", "--tail", "80",
                    "reverse-proxy", "admin-api", "app-trial", check=False, capture=True,
                )
                if logs.stdout:
                    print(logs.stdout, file=sys.stderr)
                raise
            finally:
                compose(env, "down", "--volumes", "--remove-orphans", check=False)
    return {
        "started_at": started_at,
        "commit": git_commit(),
        "version": version or "not read",
        "machine": platform.platform(),
        "runs_per_scenario": runs,
        "scenarios": scenarios,
        "runs": measured,
    }


def write_result(result: dict[str, Any], output: Path | None) -> Path:
    directory = output or REPO_ROOT / "user-impact-results" / result["started_at"].replace(":", "")
    directory.mkdir(parents=True, exist_ok=True)
    (directory / "results.json").write_text(json.dumps(result, indent=2) + "\n")
    (directory / "report.md").write_text(render_report(result))
    return directory


def parse_args(argv: list[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--runs", type=int, default=3, help="repetitions of every scenario (default 3)")
    parser.add_argument("--scenario", action="append", default=[], help="run this scenario; repeat to choose several")
    parser.add_argument("--scenarios", type=Path, default=SCENARIOS, help="directory of scenario JSON files")
    parser.add_argument("--output", type=Path, help="directory for report.md and results.json")
    args = parser.parse_args(argv)
    if args.runs < 1:
        parser.error("--runs must be at least 1")
    return args


def main(argv: list[str]) -> None:
    args = parse_args(argv)
    scenarios = load_scenarios(args.scenarios)
    if args.scenario:
        chosen = set(args.scenario)
        missing = chosen - {scenario["name"] for scenario in scenarios}
        if missing:
            raise SystemExit(f"unknown scenario: {', '.join(sorted(missing))}")
        scenarios = [scenario for scenario in scenarios if scenario["name"] in chosen]
    try:
        print("Building the user-impact stack...", flush=True)
        compose({}, "build")
        result = run_measurements(scenarios, args.runs)
    finally:
        compose({}, "down", "--volumes", "--remove-orphans", check=False)
    directory = write_result(result, args.output)
    print(f"Report: {directory / 'report.md'}")


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except (RuntimeError, TimeoutError, ValueError, subprocess.CalledProcessError, OSError) as error:
        sys.exit(f"User-impact run failed: {error}")
