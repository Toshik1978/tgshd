# Quickstart: validating feature 007

## Prerequisites

`task setup`, a test health config (based on `config/health.example.yaml`) and a local HTTP server
that serves a JSON file you can edit, e.g. `python3 -m http.server -d /tmp/v 8099` with
`/tmp/v/queue` containing `{"depth": "812"}`.

## Automated

```bash
task lint
task test:coverage     # 80% floor over COVERPKG, race detector on
```

The behaviour is covered by unit tests in `pkg/health/detail`, `pkg/health/config`,
`pkg/health/check/httpcheck`, `pkg/health/check/command`, `pkg/health/engine_test.go` and
`pkg/health/store`.

## Manual: value with a limit (story 2)

1. Add an `http` entry with `url: http://127.0.0.1:8099/queue`, `threshold: 0`,
   `value: { path: .depth, format: "{} jobs queued", above: 500 }`.
2. `tgshd check --once` → the check is bad: `http <name>: 812 jobs queued (above 500)`.
3. Change the file to `{"depth": "120"}` → good: `http <name>: 120 jobs queued`.
4. Change it to `{"depth": "unavailable"}` → no reading for the condition (ignore).

## Manual: command reason (story 1)

1. A probe script printing `job-probe: no answer within 15s` and exiting 1, with
   `value: { capture: '(?m)^job-probe: (.+)$' }`.
2. `tgshd check --once` → `command <name>: probe exited with status 1; no answer within 15s`.
3. Print a configured secret's value from the probe → the detail shows `***`, also when the probe
   splits it with a newline or extra spaces.
4. Add `above: 500` with `capture: 'queued: (\d+)'`, print `queued: 812` and exit 1 →
   `command <name>: probe exited with status 1; 812 (above 500)`.

## Manual: resolve delay (story 3)

Run the daemon with the http entry above, `interval: 1m`, `resolve_after: 3m`. Toggle the file
between 812 and 120 each minute: one PROBLEM, no RESOLVED. Leave it at 120: RESOLVED after 3
minutes.
Restart the daemon during the wait: the problem stays open and resolves on schedule.

## Contract

See [contracts/health-config.md](contracts/health-config.md) for keys and exact texts.
