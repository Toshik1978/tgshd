# Quickstart: Validating Checker-Error Recovery

## Prerequisites

- Go toolchain from `go.mod`, `task` (go-task), `golangci-lint`.
- No hardware needed: every scenario runs against fakes.

## Gates

```bash
task lint            # 0 issues
task test:coverage   # race detector, 80% floor over COVERPKG (pkg/health/... includes recovery)
CGO_ENABLED=0 task build
```

## Scenarios (unit and runner-level tests)

| # | Scenario | Where | Expected |
| :--- | :--- | :--- | :--- |
| 1 | Incident replay: GPU source returns the mismatch error, then (restart) two clean runs | `pkg/health/runner` with a fake temps check and a store | one CHECKER ERROR `temps/gpu/driver`, one CHECKER OK after the 2nd clean run post-restart, one `checker_ok` alert row |
| 2 | Flapping key (present every other run) | `pkg/health/recovery` table test | no recovery; Clean resets |
| 3 | Not completed runs (not due, paused, overran, skipped) between clean runs | runner tests | recovery unchanged by those ticks |
| 4 | Two keys, one still present | recovery + runner | only the absent key recovers |
| 5 | `resolve_after` longer than two intervals | recovery | OK waits for the time |
| 6 | Emailed error recovers after restart | runner with fake mailer and store | OK also by email |
| 7 | Each runner step key fails once then succeeds | runner tests, table per key | one OK per key |
| 8 | Migration 5 → 6 on a database with alert rows | `pkg/health/store` | rows and ids kept; `checker_ok` insert accepted |
| 9 | Telegram fails past the notice time, email sent, then succeeds (with and without restart) | `pkg/health/notify` | one "Telegram delivery OK" email |
| 10 | Queued RESOLVED / CHECKER OK expires | notify + runner `dropped` | listed in the next "Undelivered earlier" block |
| 11 | Forget of an open condition with and without the check's own event | runner | CLEARED only without the event |
| 12 | Paged memory episode returns to idle; acted-and-recovered episode returns to idle | `pkg/health/memguard` | danger over only for the paged one |
| 13 | nvidia-smi exit 18 with the NVML text on stdout; other failure with text only on stdout | `pkg/host/nvidia` (exec fake via a test binary/script) | `ErrDriverMismatch`; error text includes stdout |

## Manual check on a host (optional)

1. Point a `command` check at a probe script that does not exist yet; wait for the CHECKER ERROR.
2. Create the script (exit 0); after two intervals a silent CHECKER OK appears in the Alerts topic.
3. `/history` shows both lines.
