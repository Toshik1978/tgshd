# Data Model: Checker-Error Recovery

## Open checker error (`recovery.Entry`, kv `health.checker.open`)

kv value: JSON object keyed by checker-error key.

| Field | JSON | Meaning |
| :--- | :--- | :--- |
| Scope | `scope` | `check` or `step` (R2) |
| Owner | `owner` | configured check name (scope check); empty for step |
| Check | `check` | label used in messages (whole check name, or first key segment) |
| Since | `since` | first time it went out |
| Text | `text` | first reported text (capped at 256 UTF-8 bytes) |
| Telegram | `telegram,omitempty` | went out on Telegram at least once |
| Emailed | `emailed,omitempty` | went out by email at least once |
| Clean | `clean,omitempty` | consecutive clean completed runs (scope check) |
| CleanSince | `clean_since,omitzero` | first of those runs |

Rules:

- Opened when a report went out on a channel (for `notify/telegram/failing` also when, without a
  relay, it was only logged); a later report ORs `Telegram`/`Emailed`, keeps `Since` and
  `Text`, resets `Clean`/`CleanSince`.
- Scope check: on each completed run of `Owner`: present → reset; absent → `Clean++` (set
  `CleanSince` when it was 0). Recovered and removed when `Clean >= 2` and
  `now - CleanSince >= ResolveAfter`.
- Scope step: removed and recovered when the tick performs the step without failing.
- Restore: merged with memory (memory wins per key, `Telegram`/`Emailed` ORed); entries with an unknown owner
  (scope check) or `Since` older than 30 days are dropped and logged.
- Empty or missing kv = no open errors. A value that cannot be decoded is a restore checker error
  (existing `health/state/restore` path) and memory is kept.

State transitions (one key):

```text
(none) ──report sent──▶ open(clean=0)
open ──run, key present──▶ open(clean=0)
open ──run, key absent──▶ open(clean+1)
open(clean>=2, resolve_after met) ──▶ CHECKER OK ──▶ (none)
open(step) ──step ok──▶ CHECKER OK ──▶ (none)
open ──pruned at restore──▶ (none, logged)
```

## Alert-log record (`store.Alert`)

New kind `checker_ok`: `At` (recovery time), `Check` (label), `Key`, `Text` (the CHECKER OK text
without host prefix and label). Migration 6 extends the `alerts.kind` CHECK.

## Telegram channel health (`notify.ChannelHealth`, kv `notify.channels`)

Unchanged. Its failure notice is tracked as the step key `notify/telegram/failing` in the open
checker-error set above.

## Undelivered list item (`notify.UndeliveredProblem`, kv `notify.undelivered`)

New field `Kind` (`kind,omitempty`): empty or `problem`, `resolved`, `checker_ok`. Older stored
lists decode as PROBLEMs.

## Queued message (`notify.QueuedMessage`)

`Kind` may now also be `checker_ok` (a queued CHECKER OK). `validateQueued` accepts it.

## Memory-guard episode (`memguard.Episode`, in memory)

New field `Paged bool`; new outcome kind `danger_over`.
