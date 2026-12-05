# Research: Checker-Error Recovery and Lost "Back to Normal" Notices

All Technical Context items were known from the code; no NEEDS CLARIFICATION remained. Each
decision below was read against the current code (2026-12-05, after `0b2d434`).

## R1. Where open checker errors are tracked

- **Decision**: a new pure package `pkg/health/recovery` holds the open-error set (`Tracker`):
  open, mark present, count clean runs, decide recovery, prune, encode/decode. The runner owns one
  `Tracker` and persists it as kv `health.checker.open` through a `KVPersister` in `ownPersisters`.
  `notify.CheckerErrors` stops tracking state: `ReportCheck` and `TelegramFailing` return what
  went out (`Delivery{Telegram, Email bool}`) and `Recovered` takes the channels explicitly. Its
  in-memory `emailed` map and `Runner.saveReported` are removed. This tracker is the only
  pending-recovery mechanism for checker errors in the app.
- **Rationale**: Principle II wants decision logic pure and inside the coverage gate; the runner is
  already 1213 lines. The runner already knows, per tick, which checks completed and which keys
  each raised; `CheckerErrors` only knows keys. kv persistence follows the existing
  maintenance-lock and notifier patterns, so no schema change is needed for it.
- **Alternatives**: keep state in `CheckerErrors` (no knowledge of owners or completed runs, would
  need the runner to feed it anyway); a new SQL table (heavier, a migration for a small map).

## R2. Which checker errors are tracked (ownership)

- **Decision**: three scopes.
  - **check**: raised by the runner for a configured check (`failErr`, `apply` unreadable,
    single-check overrun in `raiseOverruns`). Owner = the check name (`chk.Name`, e.g.
    `command/backup`). Recovery per FR-003/FR-004.
  - **step**: the runner's own steps (`health/heartbeat/write`, `health/maintenance/probe`,
    `health/maintenance/stuck`, `health/uptime/read`, `health/store/load`, `health/state/restore`,
    `health/state/save`, `health/store/write`, `health/tick/overrun`, `health/daily/error`,
    `health/weekly/error`, `notify/telegram/failing`). Recovery on the first tick that performs the
    step without failing (for `notify/telegram/failing`: the tick ends with Telegram not failing).
  - **untracked**: everything raised from outside a tick through `Runner.CheckerError` (start-up
    configuration errors, memory-guard start errors) and the notifier's SMS→Telegram degrade.
    They stay one-shot (spec Assumptions).
- **Rationale**: keying ownership on the first key segment would let a memory-guard start error
  "recover" because the memory check ran. Explicit scope at the raise site is unambiguous.
- **Alternatives**: infer owner from the key prefix (wrong for shared prefixes such as
  `command/*`, `http/*`, `memory/*`).

## R3. What counts as a completed run, and what counts as present

- **Decision**: the cycle records `ran[check] = present keys` only for results that reach `apply`
  from a run that started and finished: not a `tickDeadlineError` (overran or never started).
  Checks not due, paused, still running, or skipped (no internet, `depends_on`) never reach `apply`,
  so they leave recovery unchanged. Present keys = every key raised for that check in the run
  (whether or not its rate limit let it out), plus keys of unreadable readings held back by
  `holdUnreadable`. Recovery evaluation runs after `raise(c)` in the tick, so a key opened this
  tick is present in the same tick.
- **Rationale**: matches FR-004/FR-005 exactly with the data the runner already has.
- **Alternatives**: count by wall-clock time (fails across pauses and quiet windows).

## R4. Flap protection

- **Decision**: per open key, `Clean` (consecutive clean completed runs) and `CleanSince` (time of
  the first of them). Recovered when `Clean >= 2` and `now - CleanSince >= check.ResolveAfter`. A
  present key resets both. Both are persisted, so a restart between the clean runs keeps progress.
  Step keys recover on the first success (no counter).
- **Rationale**: owner decision (2 clean runs); `resolve_after` (007) already means "stay good this
  long before RESOLVED", so reusing it adds no setting.

## R5. Recovery delivery and rate marks

- **Decision**: unchanged `Recovered` behaviour (silent, Alerts topic, rate marks reverted), plus:
  the recovery goes on the channels the error went on (`Telegram`, `Emailed` from the persisted
  entry; it is always logged); message text per `contracts/messages.md`; the Telegram
  message uses a new notifier kind `checker_ok` (rendered with no label of its own, the text
  carries "CHECKER OK: ") so a dropped one can be listed (R8). The runner records a
  `store.KindCheckerOK` alert-log row for each recovery.
- **Rationale**: FR-007, FR-008, FR-015.

## R6. Alert-log kind and migration

- **Decision**: `store.KindCheckerOK = "checker_ok"`; `validate` accepts it; migration 6 rebuilds
  `alerts` with the extended `CHECK` (create `alerts_v6`, copy rows with ids, drop, rename,
  recreate `alerts_at` and `alerts_check_at`), inside the existing per-step transaction. The queue
  kind `checker_ok` is accepted by `validateQueued` (the queue `kind` column has no SQL CHECK).
  `/history` already renders `strings.ToUpper(kind with _→space)`, giving "CHECKER OK".
- **Rationale**: SQLite cannot alter a CHECK constraint in place; the 12-step "create new, copy,
  rename" is the documented method. An older binary opening a v6 database already runs
  memory-only (existing behaviour).
- **Alternatives**: store recoveries as `checker_error` with an "OK" text (ambiguous in history and
  counts); drop the CHECK (weakens the schema).

## R7. Pruning

- **Decision**: on restore (and only then), drop silently with an Info log: entries of scope check
  whose owner is not a configured check, and entries with `Since` older than 30 days. Step entries
  are never pruned by owner.
- **Rationale**: FR-009; restore is the only time configuration can have changed.

## R8. Dropped RESOLVED and CHECKER OK

- **Decision**: `UndeliveredProblem` gains `Kind` (`json:"kind,omitempty"`, empty = problem, so
  stored lists stay valid). `Runner.dropped` lists a dropped `resolved` or `checker_ok` with
  `ListUndelivered`, as it does a PROBLEM that is no longer current. `undeliveredLine` renders per
  kind (contracts/messages.md). The type name stays; its doc widens.
- **Rationale**: FR-015 with a backward-compatible kv format.

## R9. Telegram recovery (amends 002 FR-029)

- **Decision**: no new notifier state. `notify/telegram/failing` is a step key of the same
  tracker (R1/R2). `CheckerErrors.TelegramFailing` reports what went out (email, or a log line
  without a relay) and the runner opens the entry with those channels. On a tick that ends with
  `TelegramHealth()` not failing, the step is OK and the entry recovers through the common path:
  "Telegram delivery OK (failed since …)" on the channels the failure went on (email only; a log
  line when it was only logged). After a restart the tracker entry is restored from kv; channel
  health restore is unchanged.
- **Rationale**: one mechanism for every "a notice went out, send its OK later" in the app; the
  owner asked for no parallel solution.
- **Alternatives**: a `RecoveryDue` field in `ChannelHealth` (rejected: a second, separate
  pending-recovery mechanism).

## R10. CLEARED notice for forgotten conditions

- **Decision**: in `Runner.forget`, when the cleared condition was `Open` and the same result has
  no `Event` reading for that key, push a silent Alerts-topic event "CLEARED: <key> no longer
  judged" (key = condition key). Operator `/clear` and retire do not go through `forget`.
- **Rationale**: temps already emits a "gone"/retired event for open forgotten sensors (002
  FR-019); the network 001-key forget does not. `Open` means its PROBLEM was handed to the
  notifier; a PROBLEM later dropped is already listed as undelivered.

## R11. Memory guard "danger over"

- **Decision**: `memguard.Episode` gains `Paged bool`, set when the episode produces one of
  not_recovered, no_culprit, action_failed or protected. When an episode with `Paged` returns to
  idle, `ObserveHost` returns a decision with a new outcome `OutcomeDangerOver`; `Config.Message`
  renders it ("memory guard: danger over") and the reporter delivers it silently to the Alerts
  topic. The episode is not
  persisted today; a restart mid-episode loses the notice (the `memory/*` conditions still RESOLVE
  through the engine). Spec edge case updated accordingly.
- **Rationale**: keeps the guard pure; persisting the episode is out of scope.

## R12. NVIDIA driver/library mismatch

- **Decision**: `pkg/host/nvidia` returns `ErrDriverMismatch` when the run fails with exit status 18
  (`NVML_ERROR_LIB_RM_VERSION_MISMATCH`) or either output contains "version mismatch"
  (case-insensitive). Other failures include stderr, or stdout when stderr is empty, trimmed and
  capped (256 bytes). `cmd/health_hardware.go` maps it to `temps.ErrDriverMismatch`; `applyGPUs`
  adds `health.CheckError{Subject: "gpu", Kind: "driver", Err: ...}` → key `temps/gpu/driver`,
  text "NVIDIA driver/library mismatch: GPU down until reboot". GPU conditions are left untouched
  as for any failed read.
- **Rationale**: nvidia-smi prints "Failed to initialize NVML: Driver/library version mismatch" on
  stdout and exits 18; the journal line of the incident shows no stderr text.
