# Feature Specification: Checker-Error Recovery and Lost "Back to Normal" Notices

**Feature Branch**: `main` (work is committed directly on `main` in this repo)

**Created**: 2026-12-05

**Status**: Draft

**Input**: User description: "Checker-error recovery and lost 'back to normal' notices. Incident
2026-12-05: an NVIDIA driver upgrade left the old kernel module loaded, the temps check raised a
CHECKER ERROR (bare 'exit status 18'), the host rebooted and the GPU worked again, but no CHECKER OK
was ever sent. Generic persisted checker-error recovery (A), a readable NVIDIA driver-mismatch
error (B), and the other notices that page once and never say 'back to normal' (C), all in one
feature."

On 2026-12-05 an unattended upgrade replaced the NVIDIA driver on a monitored host while the old
kernel module stayed loaded. The GPU tool failed with a driver/library version mismatch, which is
expected until a reboot. tgshd sent one checker error, "read gpus: nvidia-smi: run nvidia-smi: exit
status 18", and held back its repeats for 24 hours. The host rebooted half an hour later and the
GPU worked again, but the operator was never told: as far as the chat shows, GPU monitoring is
still broken.

Investigation found three gaps:

- **Checker errors never recover.** Only the state-write failure has a recovery notice. A check
  that fails to run, a reading that cannot be read, and every other problem of the monitoring
  itself is reported once and then left hanging.
- **What was reported is forgotten on restart.** Which checker errors went out, and by which
  channel, is held only in memory, while the 24-hour rate marks are saved. After a restart, a
  repeat of the same error is held back silently, and a recovery could not be sent anyway.
- **Other notices page once and never close.** The Telegram-failing email, a RESOLVED dropped from
  the retry queue, a problem cleared because a check stopped judging it, and the memory guard's
  "could not fix" pages have no matching "back to normal".

The GPU error itself was unreadable: the tool's explanation was printed where tgshd does not look,
so only an exit status reached the operator.

## Clarifications

### Session 2026-12-05

- Q: After how many clean runs is a checker error recovered? → A: 2 consecutive clean runs of the
  check that raised it (flap protection), and no sooner than the check's `resolve_after` if set.
- Q: Should recoveries be recorded in the alert log? → A: Yes, as their own kind, so `/history`
  shows each checker error with its recovery.
- Q: Scope? → A: All of A (generic recovery), B (NVIDIA mismatch) and C (other lost notices) in
  this one feature.

## User Scenarios & Testing *(mandatory)*

### User Story 1 - A checker error says when it is over (Priority: P1)

A check fails to run, or one of its readings cannot be read, and the operator gets a CHECKER ERROR.
Once the check runs cleanly again, twice in a row, the operator gets one silent CHECKER OK in the
Alerts topic naming the error that ended and since when it had lasted. If the error also went by
email, the recovery goes by email too. This holds across a daemon restart and a host reboot.

**Why this priority**: it is the incident. Without it, the chat shows monitoring as broken after it
has healed, and the operator learns to ignore checker errors.

**Independent Test**: make a check fail once (error sent), then let it run cleanly twice; confirm
exactly one CHECKER OK arrives after the second clean run. Repeat with a daemon restart between the
error and the clean runs.

**Acceptance Scenarios**:

1. **Given** a checker error of a check was sent, **When** the check then completes two
   consecutive runs without that error, **Then** one silent CHECKER OK is sent to the Alerts topic
   naming the error and its start time, and nothing more is sent for it.
2. **Given** a checker error was sent and the daemon (or host) restarts, **When** the check then
   runs cleanly twice after the restart, **Then** the CHECKER OK is still sent.
3. **Given** the checker error was sent by email as well as Telegram, **When** it recovers, even
   after a restart, **Then** the CHECKER OK is sent by email too; an error that never went by email
   recovers on Telegram only.
4. **Given** a checker error recovered, **When** the same error occurs again within 24 hours,
   **Then** it is sent at once (its rate limit was given back).
5. **Given** a check has two different checker errors open, **When** a run still has one of them
   and no longer the other, **Then** only the absent one counts toward recovery.
6. **Given** a check has an open checker error, **When** the check does not complete a run in a
   tick (not due, paused in a quiet window, still running, overran or never started, skipped
   because the network is down or a dependency is bad), **Then** that tick neither advances nor
   resets its recovery.
7. **Given** an open checker error was cleanly absent from one run, **When** the next run has it
   again, **Then** the clean-run count starts over and no CHECKER OK is sent.
8. **Given** a check with `resolve_after` set has an open checker error, **When** it runs cleanly
   twice but less than `resolve_after` has passed since its first clean run, **Then** the CHECKER
   OK waits until both conditions are met.
9. **Given** a reading is unreadable but still held back below its check's threshold (transient),
   **When** an open checker error exists for it, **Then** it counts as still present.

---

### User Story 2 - Monitoring's own failures also recover (Priority: P1)

The daemon's own steps (writing the heartbeat, probing the maintenance lock, reading the uptime,
loading or saving state, finishing checks within the tick deadline, running the daily and weekly
jobs) can each raise a checker error. When a later tick performs the same step successfully, the
operator gets the same kind of CHECKER OK. A maintenance lock held too long recovers once the lock
is released or no longer over its limit.

**Why this priority**: same gap as Story 1, for the errors that belong to the daemon rather than to
a configured check.

**Independent Test**: make the heartbeat write fail for one tick (error sent), then succeed;
confirm one CHECKER OK. Hold the maintenance lock past its limit (error sent), release it; confirm
one CHECKER OK.

**Acceptance Scenarios**:

1. **Given** a daemon-step checker error was sent, **When** a later tick performs the same step
   without failing, **Then** one CHECKER OK is sent for it.
2. **Given** the state-write failure was reported and its open entry reached the store, and the
   daemon restarts, **When** the next write succeeds, **Then** the recovery notice is still sent.
   The entry reaches the store only in a write that succeeded, so a restart during the write
   outage itself loses it (see the edge case below).
3. **Given** several checks overran one tick (one combined checker error sent), **When** a later
   tick has no overrun, **Then** the combined error recovers.
4. **Given** the daily or weekly job failed (error sent), **When** its next attempt succeeds,
   **Then** the error recovers.

---

### User Story 3 - A broken NVIDIA driver is named as such (Priority: P2)

After a driver upgrade without a reboot, the operator reads "NVIDIA driver/library mismatch: GPU
down until reboot" instead of an exit status, under its own error, and gets its CHECKER OK after
the reboot.

**Why this priority**: it turns the incident's message into an instruction, but the recovery
(Story 1) matters more than the wording.

**Independent Test**: feed the GPU adapter a tool run that exits with the mismatch status and
prints the NVML mismatch message on standard output; confirm the checker error text and its own
key; then a successful run twice; confirm the CHECKER OK.

**Acceptance Scenarios**:

1. **Given** the GPU tool reports a driver/library version mismatch (its mismatch exit status, or
   the mismatch message on either output), **When** the temperature check runs, **Then** a checker
   error "NVIDIA driver/library mismatch: GPU down until reboot" is raised under its own key,
   separate from the check's general run error.
2. **Given** the GPU tool fails for another reason and prints its explanation only on standard
   output, **When** the error is reported, **Then** the explanation is part of the error text.
3. **Given** the mismatch error is open, **When** the host reboots and the GPU reads again,
   **Then** it recovers as in Story 1, without affecting the check's other errors.

---

### User Story 4 - Recoveries show in history (Priority: P2)

`/history` lists each CHECKER OK alongside the CHECKER ERROR it ends, so the operator can see how
long the monitoring was degraded.

**Why this priority**: valuable for the post-mortem view, but the notice itself (Story 1) comes
first.

**Independent Test**: raise and recover a checker error, then run `/history`; confirm both lines.

**Acceptance Scenarios**:

1. **Given** a checker error recovered, **When** the operator runs `/history`, **Then** a CHECKER
   OK line with its time, check and text appears after the CHECKER ERROR line.
2. **Given** an existing state database from before this feature, **When** the daemon starts,
   **Then** it is upgraded in place with all its history kept.

---

### User Story 5 - The other one-shot notices close too (Priority: P3)

- When Telegram delivery recovers after its failure email (FR-029 of 002) went out, the operator
  gets one email "Telegram delivery OK (failed since …)", even across a restart.
- A RESOLVED or CHECKER OK that ages out of the retry queue undelivered is listed in the
  "Undelivered earlier" block ahead of the next Telegram message, as a dropped PROBLEM already is.
- A problem that was sent and is then cleared because its check stopped judging it, without the
  check saying why, gets one silent "CLEARED: … no longer judged" notice.
- When a memory-guard episode that paged (could not recover, no culprit, action failed, protected)
  returns to normal, the operator gets one silent "memory guard: danger over" notice.

**Why this priority**: each is rarer than checker errors, but each leaves the operator believing
something is still wrong.

**Independent Test**: one test per bullet: fail Telegram past the notice time (email sent), then
succeed (OK email); expire a queued RESOLVED (listed on next message); forget an open sent problem
from a check that gives no reason (CLEARED sent); let a paged memory episode return to idle (danger
over sent).

**Acceptance Scenarios**:

1. **Given** the Telegram-failing email went out, **When** a Telegram send succeeds again, even
   after a restart, **Then** one "Telegram delivery OK" email is sent naming since when it had
   failed; without an email relay the recovery is logged instead.
2. **Given** a Telegram failure that was never reported (shorter than the notice time), **When** it
   recovers, **Then** no recovery email is sent.
3. **Given** a RESOLVED or CHECKER OK is dropped from the retry queue undelivered, **When** the
   next Telegram message is delivered, **Then** it is listed in the "Undelivered earlier" block.
4. **Given** an open problem whose PROBLEM was sent, **When** its check stops judging it and does
   not itself report why in the same run, **Then** one silent "CLEARED: <key> no longer judged"
   notice is sent; when the check does report why (e.g. a temperature sensor "gone" or retired),
   no extra notice is sent.
5. **Given** an operator clears or retires a condition by command, **When** it is cleared, **Then**
   no extra notice is sent (the operator acted and got a reply).
6. **Given** a memory-guard episode sent a page, **When** it returns to normal, **Then** one silent
   "memory guard: danger over" notice is sent; an episode that ended with a successful action and
   its own report sends none.

### Edge Cases

- A check removed from the configuration while one of its checker errors is open: the open error
  is dropped silently (logged) at the next start; no CHECKER OK.
- An open checker error older than 30 days: dropped silently (logged); a later repeat is reported
  as new.
- A checker error held back by its rate limit and never sent: nothing is open, so nothing recovers.
- A checker error sent while the outside is down: it is queued like any Telegram message; its
  recovery is tracked from the moment it was handed over for delivery.
- An error whose text changes between runs under the same key: still the same open error; the
  CHECKER OK names the text first reported.
- A retired drive whose unreadable error is open: the reading is no longer produced; the error
  recovers after two clean runs like any other absent key.
- The state store is unavailable: open errors are kept in memory and saved at the next successful
  write; the store-write error itself recovers on that write. A restart during a state-write
  outage loses the store-write error: if the outage persists after the restart it is reported
  again, otherwise no OK follows.
- A restart between the first and second clean run: the clean-run count is saved, so the second
  clean run after the restart completes the recovery.
- A memory-guard episode in progress at restart: the guard does not save its episode, so its
  "danger over" notice is lost; the memory conditions themselves still send RESOLVED.

## Requirements *(mandatory)*

### Functional Requirements

**Checker-error recovery (Stories 1, 2, 4)**

- **FR-001**: The system MUST remember every checker error that went out on at least one channel
  (open checker errors): its key, the check it belongs to, when it was first reported, its first
  reported text, whether it went by email, and its recovery progress. *Why*: a recovery needs to
  know what was reported and how.
- **FR-002**: Open checker errors MUST survive a daemon restart and a host reboot. *Why*: the
  incident's recovery happened across a reboot.
- **FR-003**: A checker error raised by a check MUST recover only after 2 consecutive completed
  runs of that check without it, and, when the check has `resolve_after`, no sooner than
  `resolve_after` after the first of those runs. *Why*: flap protection; recovery gives back the
  rate limit, so a flapping error would otherwise page on every run.
- **FR-004**: Only a run that started and finished within its tick and whose result was applied
  MUST count toward or reset recovery. A check that was not due, paused, still running, overran,
  never started, or was skipped for lack of internet or a bad dependency MUST leave recovery
  unchanged. *Why*: absence of an error from a run that did not happen says nothing.
- **FR-005**: A completed run that has the error again MUST reset its recovery progress. A
  transient unreadable reading held back below its threshold MUST count as present. *Why*: the
  problem is not over.
- **FR-006**: A checker error raised by a daemon step MUST recover on the first later tick that
  performs the same step without failing: heartbeat write, maintenance-lock probe, uptime read,
  state load, state restore, state save (each persister), state write, tick deadline (no overrun),
  daily job, weekly job, and maintenance lock held too long (lock free or within its limit).
  *Why*: these steps run every tick, or at a known time, so one success is conclusive.
- **FR-007**: A recovery MUST send exactly one "CHECKER OK" message, on the channels the error went
  on (Telegram: silent, Alerts topic; email when it went by email; always logged), that names the
  check, the error's first reported text and since when it lasted; and it MUST give back the
  error's rate limits on every channel. *Why*: the operator was told on those channels; a recurrence must be reported at once.
  (Amends 002 FR-032: the state-write recovery follows this rule; it survives a restart only if the
  open entry was persisted, which a restart during the write outage prevents.)
- **FR-008**: Each recovery MUST be recorded in the alert log as its own kind, and `/history` MUST
  show it as "CHECKER OK". An existing state database MUST be upgraded in place without losing
  history. *Why*: the log should show both ends of a degradation.
- **FR-009**: At start, open checker errors of checks no longer configured, and open checker errors
  first reported more than 30 days ago, MUST be dropped without a message and logged. *Why*: they
  can never recover and must not grow forever.
- **FR-010**: Checker-error rate limiting (001 FR-045 as amended by 002 FR-028) is otherwise
  unchanged: one send per error per channel per 24 hours while it lasts.

**NVIDIA driver mismatch (Story 3)**

- **FR-011**: A GPU tool run that reports a driver/library version mismatch (its mismatch exit
  status, or the mismatch message on standard output or standard error) MUST raise a checker error
  of the temperature check, under its own key, reading "NVIDIA driver/library mismatch: GPU down
  until reboot". *Why*: it tells the operator what to do.
- **FR-012**: Any other GPU tool failure MUST include the tool's explanation in the error text,
  from standard output when standard error is empty. *Why*: the incident's text was a bare exit
  status.
- **FR-013**: GPU temperature conditions MUST be neither started nor cleared while the mismatch
  lasts (unchanged unreadable behaviour, 002 FR-018).

**Other lost notices (Story 5)**

- **FR-014** (amends 002 FR-029): After the Telegram-failing notice went out, the first successful
  Telegram send MUST trigger one "Telegram delivery OK (failed since …)" email, or a log line when
  there is no email relay; this MUST survive a restart. A failure that was never reported MUST NOT
  trigger it.
- **FR-015**: A RESOLVED or CHECKER OK dropped from the retry queue undelivered MUST be listed in
  the "Undelivered earlier" block ahead of the next delivered Telegram message, as dropped
  PROBLEMs are.
- **FR-016**: When a check stops judging a condition whose PROBLEM was sent, and does not report
  why in the same run, the system MUST send one silent "CLEARED: <key> no longer judged" notice.
  Clears and retires by operator command MUST NOT send it.
- **FR-017**: When a memory-guard episode that sent a page (could not recover, no culprit, action
  failed, protected) returns to normal, the system MUST send one silent "memory guard: danger over"
  notice.
- **FR-018** (amends 002 FR-027): The "maintenance lock held too long" checker error recovers per
  FR-006 when the lock is released or back within its limit.

**General**

- **FR-019**: All new notices MUST respect transport limits (Telegram 4096 UTF-16 units) and the
  host prefix used by existing notices.
- **FR-020**: No new configuration is required; existing configurations MUST keep working
  unchanged.

### Key Entities

- **Open checker error**: a checker error that went out and has not recovered. Key, owning check
  (or daemon step, including the Telegram-failing notice), first reported at, first reported text,
  sent on Telegram (yes/no), sent by email (yes/no), consecutive clean runs, first clean run at.
  Saved with the rest of the health state.
- **Recovery record**: an alert-log entry of kind "checker ok": time, check, key, text.
- **Telegram channel health**: existing saved state (failing since, reported), unchanged; its
  failure notice is tracked as an open checker error.
- **Undelivered list**: existing saved list of dropped messages shown ahead of the next Telegram
  message; now also holds dropped RESOLVED and CHECKER OK messages.

## Success Criteria *(mandatory)*

### Measurable Outcomes

- **SC-001**: Replaying the 2026-12-05 incident (GPU tool mismatch, then reboot and healthy GPU)
  produces exactly one "NVIDIA driver/library mismatch" checker error and exactly one CHECKER OK
  within two check intervals after the reboot.
- **SC-002**: Every checker-error key raised during a health tick has a defined recovery path; none
  is left without one (verified by a test per key family). Start-up and configuration errors stay
  one-shot (Assumptions).
- **SC-003**: A checker error that flaps (present on every other run) produces no CHECKER OK and no
  more than one CHECKER ERROR per 24 hours per channel.
- **SC-004**: After a restart, 100% of open checker errors, their email flag and their recovery
  progress are restored.
- **SC-005**: Each of the four "other" notices (Telegram OK, dropped RESOLVED listed, CLEARED,
  danger over) is sent exactly once per occurrence in tests, and never when its trigger did not
  page.
- **SC-006**: An existing state database from the previous release opens and keeps all its alert
  history after the upgrade.

## Assumptions

- "Clean run" is judged per error key: a run with other errors of the same check still counts as
  clean for a key it no longer has.
- The rule of 2 consecutive clean runs uses the existing per-check `resolve_after` setting as an
  additional minimum time; no new setting is introduced.
- CHECKER OK and the other recovery notices are silent and go to the Alerts topic, like the
  existing state-write recovery; "Telegram delivery OK" goes by email only, like its failure
  notice.
- A recovery of a checker error raised while the outside was down is tracked from its hand-over to
  the notifier; delivery itself follows the existing queue and retry rules.
- The NVIDIA mismatch is recognised by the tool's documented mismatch exit status (18) and by its
  "version mismatch" message; other vendors' tools are out of scope.
- The SMS-to-Telegram fallback notice and memory-guard start-up errors stay one-shot: they describe
  static configuration or start-up conditions with no later "fixed" moment.
- The incident's upgrade-message wording on the host side is handled outside this repository.
