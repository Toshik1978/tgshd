---

description: "Task list for checker-error recovery and lost back-to-normal notices"
---

# Tasks: Checker-Error Recovery and Lost "Back to Normal" Notices

**Input**: Design documents from `/specs/008-checker-recovery/`

**Prerequisites**: plan.md, spec.md, research.md, data-model.md, contracts/messages.md, quickstart.md

**Tests**: Every task is implemented test-first (Constitution II): each task writes its own tests,
standard library `testing` only, table-driven with hand-written fakes. There are no standalone
test tasks.

**Public repository**: tests and docs use `host1`, generic check names and RFC 5737 addresses only.

## Format: `[ID] [P?] [Story] Description`

- **[P]**: can run in parallel (different files, no dependency on an incomplete task)
- **[Story]**: US1–US5 from spec.md

---

## Phase 1: Foundational — tracker and checker-error API

**Purpose**: the single open-checker-error mechanism (research R1/R2) every story uses. No
behaviour change visible to the operator yet.

- [x] T001 Create pure package pkg/health/recovery (pkg/health/recovery/doc.go, pkg/health/recovery/tracker.go): `Scope` (`check`, `step`), `Entry` with the fields of data-model.md `Open checker error` (`Entry.Scope`, `Entry.Owner`, `Entry.Check`, `Entry.Since`, `Entry.Text` capped per data-model.md, `Entry.Telegram`, `Entry.Emailed`, `Entry.Clean`, `Entry.CleanSince`), `Tracker` with `Open(key string, e Entry)` (merge rules of data-model.md: keep Since/Text, OR channels, reset Clean/CleanSince), `Get`, `Len`, `Encode() (string, error)` / `Decode(string) (map[string]Entry, error)` (empty = none) and `Restore(stored map[string]Entry)` merging stored into memory (memory wins per key, channels ORed); tests in pkg/health/recovery/tracker_test.go
- [x] T002 Add to pkg/health/recovery/tracker.go `Run(owner string, present map[string]bool, now time.Time, resolveAfter time.Duration) []Recovery` (scope check only; present resets, absent counts, recovered and removed when `Clean >= 2` and `now-CleanSince >= resolveAfter`, research R4) and `Step(key string) (Recovery, bool)` (scope step, recovers at once); `Recovery` carries key and the removed Entry; table tests in pkg/health/recovery/tracker_test.go: flapping key never recovers, two keys one present, resolve_after longer than two runs, owner mismatch untouched, step key, unknown key
- [x] T003 Add `Prune(configured func(owner string) bool, now time.Time, maxAge time.Duration) []string` to pkg/health/recovery/tracker.go: drops scope-check entries whose owner is not configured and any entry with Since older than maxAge (30 days, constant `MaxAge`), returns the dropped keys (research R7); tests in pkg/health/recovery/tracker_test.go
- [x] T004 [P] Change pkg/health/notify/checker.go: `ReportCheck`/`Report` return `Delivery{Telegram, Email bool}` (`CheckerError` keeps its signature); `TelegramFailing` returns the `Delivery` of the notice plus whether it was only logged; `Recovered(key, check, text string, since time.Time, d Delivery)` sends the contracts/messages.md CHECKER OK text (silent, Alerts topic) on Telegram when `d.Telegram`, by email when `d.Email`, always logs, reverts the key's rate marks; remove the `emailed` map; assert a long first text keeps the message within 4096 UTF-16 units with the host prefix (FR-019); update the callers in pkg/health/runner/runner.go so the package compiles (behaviour of `saveRecovered` kept for now); tests in pkg/health/notify/checker_test.go
- [x] T005 Add the tracker to the runner: field `open *recovery.Tracker` in pkg/health/runner/runner.go, a `KVPersister` for kv `health.checker.open` (`KVCheckerOpen`) in `ownPersisters` in pkg/health/runner/persist.go whose restore merges (T001) then prunes (T003) against the configured check names, logging each dropped key at Info; an undecodable value is a restore failure (existing `health/state/restore` path); tests in pkg/health/runner/persist_test.go

**Checkpoint**: the tracker exists and is saved/restored; nothing opens or recovers entries yet.

---

## Phase 2: User Story 1 — A checker error says when it is over (P1) 🎯 MVP

**Goal**: check-raised checker errors recover after 2 clean completed runs, across restarts, on
the channels they went on.

**Independent test**: quickstart scenarios 1–6.

- [x] T006 [US1] In pkg/health/runner/runner.go record per tick which checks completed and their present keys (research R3): `cycle.ran map[string]map[string]bool` filled in `apply` only for results that are not a `tickDeadlineError`; present = every key `failErr`/`apply` raise for the check (sent or rate-held) plus keys held back by `holdUnreadable`; the single-check overrun of `raiseOverruns` marks the check not completed; errors from `failErr`, unreadable readings and the single overrun are raised with scope check and owner `chk.Name` (`checkerErr` gains `scope`, `owner`); tests in pkg/health/runner/runner_test.go
- [x] T007 [US1] In pkg/health/runner/runner.go `raise` opens a tracker entry (data-model.md `Open checker error`, `Entry.Scope`=check, `Entry.Owner`) for every scope-check error whose `Delivery` went out; new `recoverChecks(c)` called right after `raise` runs `open.Run` for each completed check with its `ResolveAfter` and calls `checker.Recovered` per recovery; tests in pkg/health/runner/runner_test.go: one OK after the 2nd clean run, not-due/paused/running/overran/skipped ticks leave progress unchanged, partial failure, rate-held repeat keeps it open, emailed error recovers by email, recurrence after recovery is sent at once
- [x] T008 [US1] Restart replay test in pkg/health/runner/runner_test.go with the in-memory store fake: error sent, checkpoint, new runner loads, two clean runs → one CHECKER OK (by email too when emailed); a restart between the 1st and 2nd clean run still recovers on the next clean run; a removed check's entry is pruned with no message (SC-001 shape with a fake temps check, SC-004)

**Checkpoint**: the incident's recovery works for any check.

---

## Phase 3: User Story 2 — Monitoring's own failures also recover (P1)

**Goal**: every runner-step checker error recovers on the first tick that performs the step
(FR-006, FR-018), replacing `saveReported`.

**Independent test**: quickstart scenario 7.

- [x] T009 [US2] Add `cycle.stepOK []string` and `cycle.fail` with scope step in pkg/health/runner/runner.go; mark OK: heartbeat written (`writeHeartbeat`), maintenance probe succeeded and uptime read (`quietReason`), no overrun in a completed `runChecks` (`health/tick/overrun`); in pkg/health/runner/maintenance.go mark `health/maintenance/stuck` OK when the lock is free or within its limit; in pkg/health/runner/schedule.go mark `health/daily/error` / `health/weekly/error` OK when `attempt` succeeds; `raise` opens step entries, new `recoverSteps(c)` after `recoverChecks` calls `open.Step` for each OK key; table test per key in pkg/health/runner/runner_test.go, pkg/health/runner/maintenance_test.go, pkg/health/runner/schedule_jobs_test.go
- [x] T010 [US2] Route the load and save keys through the tracker: `raiseLoadFailure` opens `health/store/load` / `health/state/restore` entries from the `Delivery`, a successful Load with no restore failure marks both OK; `save` in pkg/health/runner/persist.go marks `health/state/save` OK when every persister saved; `health/state/save` and `health/store/write` are evaluated inside `checkpoint`, which runs after `recoverSteps`, so they open and recover there (as `saveRecovered` does today) and their `checker_ok` rows go into the logged records of the next checkpoint: `checkpoint` opens `health/store/write` on a reported failure and recovers it on a non-degraded success (state-write text from contracts/messages.md); remove `saveReported` and `saveRecovered`; tests in pkg/health/runner/persist_test.go and pkg/health/runner/runner_test.go, including the state-write recovery after a restart (US2 scenario 2); an existing health config loads and runs unchanged (FR-020)

**Checkpoint**: no checker-error key raised inside a tick is left without a recovery path (SC-002).

---

## Phase 4: User Story 3 — A broken NVIDIA driver is named as such (P2)

**Goal**: the mismatch is reported as its own key with an actionable text (FR-011–FR-013).

**Independent test**: quickstart scenario 13, plus scenario 1 with the real temps check.

- [x] T011 [P] [US3] In pkg/host/nvidia/nvidia.go add `ErrDriverMismatch`, returned when the run fails with exit status 18 or stdout/stderr contains "version mismatch" (case-insensitive); other failures append stderr, or stdout when stderr is empty, trimmed and capped at 256 bytes (research R12); tests in pkg/host/nvidia/nvidia_test.go with a fake binary script in `t.TempDir()`
- [x] T012 [P] [US3] In pkg/health/check/temps/temps.go add `ErrDriverMismatch`; `applyGPUs` turns it into `health.CheckError{Subject: "gpu", Kind: "driver"}` with the contracts/messages.md text, GPU conditions untouched; tests in pkg/health/check/temps/temps_test.go (key `temps/gpu/driver`, not `temps/run/error`)
- [x] T013 [US3] Map `nvidia.ErrDriverMismatch` to `temps.ErrDriverMismatch` in `nvidiaSource.GPUs` in cmd/health_hardware.go; test in cmd/health_hardware_test.go (or the existing hardware adapter test file)

**Checkpoint**: the incident replays as one mismatch error and one CHECKER OK.

---

## Phase 5: User Story 4 — Recoveries show in history (P2)

**Goal**: a `checker_ok` alert-log kind, shown by `/history` (FR-008).

**Independent test**: quickstart scenario 8 and US4 acceptance scenarios.

- [x] T014 [P] [US4] In pkg/health/store add `KindCheckerOK = "checker_ok"` (pkg/health/store/state.go), accept it in `validate`, accept queue kind `checker_ok` in `validateQueued` (data-model.md `Queued message` field `QueuedMessage.Kind`), and add migration 6 in pkg/health/store/store.go rebuilding `alerts` with the extended CHECK, ids kept, indexes recreated (research R6); tests in pkg/health/store/store_test.go: a v5 database with rows migrates with rows and ids intact, `checker_ok` insert accepted, unknown kind still refused
- [x] T015 [US4] Record each recovery (check and step, including Telegram from US5) as a data-model.md `Alert-log record` (field `Alert.Kind` = checker_ok) in the tick's records in pkg/health/runner/runner.go; test in pkg/health/runner/runner_test.go; test in pkg/health/report/history_test.go that a `checker_ok` row renders as "CHECKER OK"

**Checkpoint**: `/history` shows CHECKER ERROR and CHECKER OK pairs.

---

## Phase 6: User Story 5 — The other one-shot notices close too (P3)

**Goal**: FR-014–FR-017.

**Independent test**: quickstart scenarios 9–12.

- [x] T016 [US5] Telegram failing as step key `notify/telegram/failing` (research R9): in pkg/health/runner/runner.go `noticeTelegramFailing` opens a step entry from `TelegramFailing`'s `Delivery` (also when only logged), and marks the step OK when the tick ends with `TelegramHealth()` not failing; the recovery text is "Telegram delivery OK (failed since …)" (contracts/messages.md), delivered on the channels the failure went on; tests in pkg/health/runner/runner_test.go: email then OK email, logged-only then OK log, unreported short failure sends nothing, restart between failure email and recovery
- [x] T017 [P] [US5] In pkg/health/notify add notifier kind `KindCheckerOK` (rendered without an extra label) used by `Recovered` (pkg/health/notify/checker.go, pkg/health/notify/notify.go); add data-model.md `Undelivered list item` `Kind` to `UndeliveredProblem`, per-kind lines and the "… and N more undelivered messages" tail per contracts/messages.md in pkg/health/notify/channels.go; `undeliveredFrom` keeps the kind; old kv lists decode as PROBLEMs; assert the prefix stays within the message limit (FR-019); tests in pkg/health/notify/channels_test.go and pkg/health/notify/notify_test.go
- [x] T018 [US5] In `Runner.dropped` (pkg/health/runner/runner.go) list a dropped `resolved` or `checker_ok` message with `ListUndelivered`; tests in pkg/health/runner/runner_test.go
- [x] T019 [US5] In `Runner.forget` (pkg/health/runner/runner.go) push a silent Alerts-topic "CLEARED: <key> no longer judged" event (contracts/messages.md) when the cleared condition was `Open` and the result has no `Event` reading for that key (research R10); operator `/clear` and retire unchanged; tests in pkg/health/runner/runner_test.go: network 001-key forget of an open condition sends CLEARED, temps "gone" forget does not, closed condition does not
- [x] T020 [P] [US5] In pkg/health/memguard add data-model.md `Memory-guard episode` fields `Episode.Paged` (set on not_recovered, no_culprit, action_failed, protected) and outcome kind `danger_over` (`OutcomeDangerOver`), returned by `ObserveHost` when a paged episode returns to idle; render "memory guard: danger over (since …)" in pkg/health/memguard/outcome.go (contracts/messages.md); tests in pkg/health/memguard/episode_test.go and pkg/health/memguard/outcome_test.go: acted-and-recovered episode sends none, would_* previews send none
- [x] T021 [US5] In cmd/health_memory.go `guardReporter.Report` delivers `OutcomeDangerOver` silently to the Alerts topic via `PushRoute`; test in cmd/health_memory_test.go

**Checkpoint**: every notice found in the audit has its counterpart.

---

## Phase 7: Polish & Cross-Cutting

- [x] T022 Update .claude/CLAUDE.md package map with `pkg/health/recovery` and the checker-error recovery note; in README.md add CHECKER OK, CLEARED and memory-guard danger over to the message/topic table (silent, Alerts topic) and one sentence on checker-error recovery (2 clean runs, survives restart)
- [x] T023 Run the gates from quickstart.md: `task lint` (0 issues), `task test:coverage` (80% floor), `CGO_ENABLED=0 task build`; scan the diff for real host data (Constitution VI)

---

## Dependencies & Execution Order

- Phase 1 (T001→T002→T003; T004 in parallel with T001–T003; T005 after T001–T004) blocks all stories.
- US1 (T006→T007→T008) after Phase 1. **MVP**.
- US2 (T009→T010) after US1 (shares `raise` and the recovery calls in runner.go).
- US3 (T011, T012 in parallel; T013 after both) is independent of Phase 1 for the message; its
  recovery needs US1.
- US4: T014 any time; T015 after US1/US2 (and re-touched by T016 if done later).
- US5: T016 after US2; T017 any time after T004; T018 after T017; T019 after US1; T020 any time;
  T021 after T020.
- Phase 7 last.

runner.go is touched by T006, T007, T009, T010, T015, T016, T018, T019: run those sequentially.

## Parallel Examples

```text
Phase 1:  T001 → T002 → T003   ‖   T004
US3:      T011   ‖   T012        → T013
Anytime:  T014   ‖   T017   ‖   T020
```

## Implementation Strategy

1. Phase 1 + US1 = MVP: the incident's missing CHECKER OK is fixed for every check.
2. US2 closes the daemon's own keys; US3 makes the incident's message actionable.
3. US4 adds the history view; US5 closes the remaining audit items.
4. Commit per task with Conventional Commits on `main` (e.g. `feat(health): add checker-error recovery tracker`).

## Phase 8: Convergence

- [x] T024 Make the `temps/gpu/driver` checker error and its CHECKER OK read exactly `temps: NVIDIA driver/library mismatch: GPU down until reboot`, without the `gpu/driver: ` subject/kind prefix that `health.CheckError.Error()` adds (pkg/health/check/temps/temps.go, pkg/health/runner/runner.go or pkg/health/check.go; tests asserting the full rendered CHECKER ERROR and CHECKER OK texts) per US3/AC1, FR-011, contracts/messages.md (contradicts)
- [x] T025 Render the memory-guard "danger over (since …)" time like the checker-error `formatSince` (`15:04` today, `02 Jan 15:04` on an earlier day) in pkg/health/memguard/outcome.go, with tests in pkg/health/memguard/outcome_test.go per FR-017, contracts/messages.md (contradicts)
