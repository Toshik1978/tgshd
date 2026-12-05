# Implementation Plan: Checker-Error Recovery and Lost "Back to Normal" Notices

**Branch**: `main` (feature dir `008-checker-recovery`) | **Date**: 2026-12-05 | **Spec**: [spec.md](spec.md)

**Input**: Feature specification from `specs/008-checker-recovery/spec.md`

## Summary

Checker errors are fire-and-forget today: only the state-write failure recovers, and what was
reported (and by email) is lost on restart. A new pure package `pkg/health/recovery` tracks open
checker errors with explicit scope (configured check or runner step), clean-run counting (2 runs,
plus `resolve_after`) and pruning. The runner persists it in kv `health.checker.open`, feeds it the
keys of each completed run and each step's outcome (including the Telegram-failing notice), and sends the existing silent CHECKER OK
(email too when emailed), recording a new `checker_ok` alert-log kind (migration 6). The NVIDIA
adapter recognises the driver/library mismatch and keeps stdout text. Four other one-shot notices
get their counterpart: Telegram delivery OK email, dropped RESOLVED/CHECKER OK listed as
undelivered, CLEARED for silently forgotten open conditions, memory-guard danger over.
Decisions: [research.md](research.md); data: [data-model.md](data-model.md); texts:
[contracts/messages.md](contracts/messages.md); validation: [quickstart.md](quickstart.md).

## Technical Context

**Language/Version**: Go (toolchain in `go.mod`)

**Primary Dependencies**: existing only (uber/fx, zap, telebot, modernc SQLite driver already in
use). No new dependency.

**Storage**: existing SQLite state store: kv `health.checker.open` (new key), kv
`notify.undelivered` (new optional JSON field), migration 6 (alerts table
rebuild for the `checker_ok` kind).

**Testing**: standard library `testing`, table-driven, hand-written fakes.

**Target Platform**: Linux server (Ubuntu), static binary, distroless image.

**Project Type**: daemon (single Go module).

**Performance Goals**: negligible: a map of at most a few dozen keys per 30 s tick.

**Constraints**: `CGO_ENABLED=0`; Telegram 4096 UTF-16 units; no secrets in texts (first texts are
already checker-error texts, which are sanitised at their source); daemon keeps running when the
store is unavailable (tracker lives in memory and is saved at the next write).

**Scale/Scope**: ~12 files touched across `pkg/health/{recovery,runner,notify,store,memguard,check/temps}`,
`pkg/host/nvidia`, `cmd/health_hardware.go`, `cmd/health_memory.go`; docs (`.claude/CLAUDE.md` package map row for
`pkg/health/recovery`, README message table).

## Constitution Check

*GATE: Must pass before Phase 0 research. Re-check after Phase 1 design.*

| Principle | Check | Status |
| :--- | :--- | :--- |
| I. Idiomatic Go, stdlib first | Pure tracker package, small interfaces, `%w` wrapping, existing patterns (KVPersister, migrations) | PASS |
| II. Test-first, stdlib testing | Every change test-first; `pkg/health/recovery` is pure and inside `pkg/health/...` (COVERPKG unchanged); `pkg/host/nvidia` tested outside the gate | PASS |
| III. Dependency discipline | No new dependency | PASS |
| IV. CGO-free | No cgo | PASS |
| V. Env-gated, always starts | No new optional feature; store failure degrades to memory as today | PASS |
| VI. Public repo hygiene | Examples use `host1`, no real host names; incident described generically | PASS |
| VII. Commits | Conventional commits on `main`, no attribution, push only on request | PASS |

Post-design re-check (after Phase 1): PASS, no violations; Complexity Tracking empty.

## Project Structure

### Documentation (this feature)

```text
specs/008-checker-recovery/
├── plan.md
├── research.md
├── data-model.md
├── quickstart.md
├── contracts/messages.md
├── checklists/requirements.md
└── tasks.md             # /speckit-tasks
```

### Source Code (repository root)

```text
pkg/health/recovery/           # NEW pure package: Tracker, Entry, Scope, encode/decode, prune
pkg/health/runner/
├── runner.go                  # cycle: ran/present/stepsOK; recover(c) after raise; dropped(); forget() CLEARED
├── persist.go                 # ownPersisters: + health.checker.open; persister save → step ok
├── schedule.go                # daily/weekly attempt success → step ok
└── maintenance.go             # stuck / not stuck → step ok
pkg/health/notify/
├── checker.go                 # ReportCheck/TelegramFailing → Delivery; Recovered(channels, since); drop emailed map
├── channels.go                # Undelivered item Kind; per-kind lines
└── notify.go                  # KindCheckerOK render
pkg/health/store/              # KindCheckerOK, migration 6, validate/validateQueued
pkg/health/memguard/           # Episode.Paged, OutcomeDangerOver, message
pkg/health/check/temps/        # ErrDriverMismatch → CheckError temps/gpu/driver
pkg/host/nvidia/               # ErrDriverMismatch detection, stdout in error text
cmd/health_hardware.go         # map nvidia.ErrDriverMismatch → temps.ErrDriverMismatch
```

**Structure Decision**: single Go module; the only new package is `pkg/health/recovery`, pure,
inside the existing `pkg/health/...` coverage scope.

## Delivery order (for tasks)

1. B (NVIDIA adapter + temps key): independent, small.
2. Store kind + migration 6.
3. `pkg/health/recovery` tracker.
4. CheckerErrors API change (Delivery, Recovered byEmail) and runner integration: check scope,
   step scope, persistence, alert rows; remove `saveReported` and `emailed`.
5. Telegram recovery: `notify/telegram/failing` as a tracker step key.
6. Dropped RESOLVED / CHECKER OK listing.
7. CLEARED on forget.
8. Memory guard danger over.
9. Docs: `.claude/CLAUDE.md` package map, spec cross-references.

## Complexity Tracking

No violations.
