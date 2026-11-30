# Feature Specification: Alert Detail, Numeric Value Checks and Resolve Delay

**Feature Branch**: `007-value-detail-checks`

**Created**: 2026-11-29

**Status**: Draft

**Input**: User description: "Health checks: alert detail, numeric value assertions, and a generic
resolve delay. Alerts for http and command checks cannot say why, and a regex cannot compare
numbers. Nothing may be specific to one device or one upstream service; any JSON endpoint or probe
script must benefit. Approach A: one `value` block per check that extracts a value once, shows it
and optionally compares it."

An operator wants to alert on a number read from a JSON health endpoint (one JSON document per
entity) with tgshd `http` checks. Doing so exposed two general gaps and
one adjacent one:

- **Alerts cannot say why.** An `http` check whose body does not match reads "status 200; body
  does not match expect_body"; a `command` probe's output never reaches the alert. Probes already
  work around it by writing their reason to the journal, where the person who gets the alert does
  not see it.
- **No numeric limits.** A pattern cannot compare numbers, so "queue depth above 500" must first
  be turned into an on/off value somewhere else.
- **Flapping at a limit.** The existing `threshold` delays a PROBLEM, but RESOLVED is sent on the
  first good reading, so a value hovering at its limit sends a PROBLEM/RESOLVED pair every few
  runs.

Bodies and outputs can contain anything, including credentials, and today the code deliberately
never puts them into alert text. This feature lets a chosen, extracted piece through, and nothing
else.

Not proposed: a dedicated check kind for any one service. With these additions an entity of such a
service is just a JSON URL.

## Clarifications

### Session 2026-11-29

- Q: When a value breaks its limit, should the alert text name the limit as well as the value? →
  A: Yes: detail plus the broken limit, e.g. `http queue-depth: 812 jobs queued (above 500)`.

## User Scenarios & Testing *(mandatory)*

### User Story 1 - See why a check failed (Priority: P1)

The maintainer adds a `value` block to an existing `http` or `command` check naming where the
reason lives (a field of a JSON body, or a capture group of a pattern over the body or the probe
output) and how to show it. The PROBLEM then says, for example, "812 jobs queued" or "no
answer within 15s from worker" instead of a generic pattern miss, and the RESOLVED says
what the value recovered to.

**Why this priority**: it makes every existing alert actionable without changing how anything is
judged, and it is the base the numeric limits build on.

**Independent Test**: configure a command check whose probe prints a reason line and exits
non-zero, with a capture over that line; confirm the PROBLEM carries the captured reason and that
the probe's other output does not appear.

**Acceptance Scenarios**:

1. **Given** a command check with a value capture and a probe that exits non-zero printing
   "job-probe: no answer within 15s from worker", **When** the PROBLEM is sent,
   **Then** its text contains "no answer within 15s from worker".
2. **Given** an http check with a JSON path to a field and a format "{} jobs/s" with one
   decimal, **When** the body holds "78.4321" in that field and the check is bad, **Then** the
   PROBLEM text contains "78.4 jobs/s".
3. **Given** an open PROBLEM whose detail changes on later runs, **When** those runs stay bad,
   **Then** no new alert is sent, and the open problem as shown on demand and in the weekly summary
   carries the latest detail.
4. **Given** an open PROBLEM, **When** the check recovers and the recovering reading has a detail,
   **Then** the RESOLVED text carries the recovering detail ("120 jobs queued"), not the stale
   one.
5. **Given** a probe printing a bare count "3" and the format "{} requests fell back in the last
   hour", **When** the check is bad, **Then** the PROBLEM reads "3 requests fell back in the last
   hour".
6. **Given** a check without a value block, **When** it runs, **Then** its texts are exactly what
   they are today.

---

### User Story 2 - Alert on a number crossing a limit (Priority: P1)

The maintainer sets `above` and/or `below` on the value block. A reading whose value breaks a limit
is bad; the check's existing `threshold` still decides how long it must stay bad before a PROBLEM.
A value that is not a number is handled as the check says: ignored by default, so a device that is
offline (and already alerted on by its own online check) does not cause a second alert.

**Why this priority**: it removes the need to pre-compute on/off values in another system, which is
the second half of the request.

**Independent Test**: serve a JSON body with a numeric field from a test endpoint; configure
`above: 75` and `threshold: 0`; confirm 76 opens a PROBLEM, 74 resolves it, and "unavailable"
changes nothing.

**Acceptance Scenarios**:

1. **Given** `above: 75`, **When** the value is 75.1, **Then** the reading is bad; **When** it is
   75 or lower, **Then** the value aspect is good.
2. **Given** `below: 10`, **When** the value is 9.9, **Then** the reading is bad.
3. **Given** both `below: 10` and `above: 75`, **When** the value is between them inclusive,
   **Then** the value aspect is good, and outside them it is bad.
4. **Given** the default handling of non-numbers, **When** the value is "unavailable", "unknown",
   empty or the path is missing, **Then** the run produces no reading for the condition, nothing
   opens and nothing resolves.
5. **Given** non-numbers are handled as a problem, **When** the value is "unavailable", **Then** the
   reading is bad and its text says what was found.
6. **Given** non-numbers are handled as unreadable, **When** the value stays non-numeric for the
   check's threshold, **Then** a checker error is raised for the condition, as a timed-out probe
   with `timeout_verdict: unreadable` does today, and no PROBLEM opens.
7. **Given** the http status is outside the expected range or `expect_body` fails, **When** the
   check runs, **Then** it is bad for that reason as today, and the detail is added when it can be
   extracted.

---

### User Story 3 - Do not flap at a limit (Priority: P2)

The maintainer sets `resolve_after` on any check. Once a PROBLEM is open, the condition must stay
good for that long before RESOLVED is sent. A bad reading in the meantime keeps the problem open
without a new PROBLEM.

**Why this priority**: it turns a value hovering at its limit into one PROBLEM and one RESOLVED,
and it helps any flapping check, not only value checks. The feature is useful without it.

**Independent Test**: with `threshold: 0`, `resolve_after: 10m` and a 5-minute interval, feed bad,
good, bad, good, good, good; confirm exactly one PROBLEM, and one RESOLVED only after 10 minutes of
uninterrupted good readings.

**Acceptance Scenarios**:

1. **Given** `resolve_after: 10m` and an open PROBLEM, **When** the check turns good, **Then** no
   RESOLVED is sent until it has stayed good for 10 minutes.
2. **Given** a problem waiting to resolve, **When** a bad reading arrives, **Then** the problem
   stays open, no new PROBLEM is sent and the good streak starts again.
3. **Given** `resolve_after` is absent or 0, **When** the check turns good, **Then** RESOLVED is
   sent at once, as today.
4. **Given** a problem waiting to resolve, **When** the daemon restarts, **Then** the problem is
   still open afterwards and resolves under the same rule (it is neither lost nor resolved early).
5. **Given** no PROBLEM was ever opened (the condition was bad for less than `threshold`), **When**
   the check turns good, **Then** nothing is sent, as today.

### Edge Cases

- **Secrets in output.** A command probe inherits the daemon's whole environment and could print a
  token. Every detail, whatever the check kind, has the values of all secrets the daemon knows about
  masked before it is shown (see FR-012). A secret value too short to mask safely (fewer than 6
  characters) is not masked, since masking it would garble ordinary text; this is documented.
- **Long or multi-line values.** Control characters including newlines, and Unicode spaces, are
  replaced by spaces (default-ignorable characters are dropped), and the detail is cut to 100
  characters (with an ellipsis) after masking.
- **Pattern does not match / path missing.** There is no detail; the text falls back to today's
  text for that run. Under limits this is a non-number (see story 2, scenario 4).
- **JSON body is not valid JSON or is larger than what the check reads.** No value; treated as a
  missing path. The body is never shown.
- **Number formats.** Values arrive as JSON numbers or as strings such as "78.4321", "-3", "1e3";
  both are numbers. Only decimal forms count (optional sign, digits, optional fraction and
  exponent): "NaN", infinities and Go literal forms such as "1_000" or "0x1p4" are non-numbers.
  Surrounding whitespace is ignored. A value that rounds to zero is shown without a minus sign.
- **`decimals` on a non-number.** The value is shown as it is.
- **Value block with a probe that exits non-zero.** The detail is still extracted from its output;
  the reading is bad because of the exit status; limits are not needed to make it bad.
- **Command timeout.** No output is judged; the text is today's timeout text.
- **Format referencing a capture group that the pattern does not have.** Rejected when the
  configuration loads.
- **Several readings per run.** http and command checks judge one condition per entry; the value
  block applies to that condition.
- **Quiet windows, dependencies, maintenance.** Unchanged: a skipped run takes no reading. The
  `resolve_after` delay is measured from the first good reading of the streak, and RESOLVED is sent
  only on a good reading taken once the delay has passed (never between runs).

## Requirements *(mandatory)*

### Functional Requirements

**Value block**

- **FR-001**: An `http` and a `command` check entry MUST accept an optional `value` block. Without
  it the check behaves and reads exactly as today.
- **FR-002**: The block MUST name exactly one source: `path`, a field of a JSON body (http only),
  written in a small jq-like form (`.depth`, `.attributes.rate`, `.items[0].value`, `.`),
  or `capture`, a pattern (the same pattern dialect as `expect_body`) applied to the http body or
  the command's output, whose first capture group is the value.
- **FR-003**: For http checks the value MUST be taken from the same part of the body that
  `expect_body` sees (the first 64 KiB), read only when the status is in range; for command checks
  from the probe's combined output, whether the probe exited zero or not, except after a timeout.
- **FR-004**: The block MUST accept an optional `format`, a text in which `{}` stands for the value
  and `{1}`…`{9}` for capture groups (capture only). Without `format` the detail is the value
  itself. A format that references no value, or a group the pattern does not have, MUST be
  rejected at load.
- **FR-005**: The block MUST accept an optional `decimals` (0–6) that rounds a numeric value for
  display only; comparisons use the unrounded value.
- **FR-006**: The rendered detail MUST appear in the reading's text for both bad and good readings,
  so the PROBLEM carries the detail of the reading that opened it and the RESOLVED carries the
  detail of the reading that recovered. When the reading is bad for a reason other than the limits
  (status, body pattern, exit status, container), that reason MUST stay in the text alongside the
  detail. When the reading is bad because the value broke a limit, the text MUST name the broken
  limit after the detail, as `(above 75)` or `(below 10)`, written as configured; a good reading
  names no limit. When the reading is bad for another reason and the value also breaks a limit (or
  is a non-number under `non_numeric: problem`), both checks append the value's reason, limit
  included, after the other reason (`probe exited with status 1; 812 jobs queued (above 500)`).

**Numeric limits**

- **FR-007**: The block MUST accept optional `above` and `below` numbers. A value greater than
  `above` or less than `below` makes the reading bad. Equal is good. When both are set, `below`
  MUST be less than `above`, otherwise the configuration is rejected.
- **FR-008**: Limits MUST combine with the check's other aspects: the reading is bad if any aspect
  is bad. The existing `threshold`, `depends_on`, quiet windows and delivery mode apply unchanged.
- **FR-009**: The block MUST accept `non_numeric`, one of `ignore` (default), `problem`,
  `unreadable`, used only when limits are set and the value is not a number (including a missing
  path or a pattern that did not match):
  - `ignore`: the condition gets no reading in that run (nothing opens, resolves or changes), unless
    another aspect is bad, in which case that bad reading stands.
  - `problem`: the reading is bad; the text says what was found (masked and capped like any
    detail).
  - `unreadable`: the condition is not judged; once it has stayed so for the check's threshold
    (at once with threshold 0) a checker error for the condition is raised, the same way a
    timed-out probe under `timeout_verdict: unreadable` is today.
- **FR-010**: `non_numeric` without any limit MUST be rejected at load (it would have no effect).

**Detail safety**

- **FR-011**: Text from a body or an output MUST reach an alert only through a configured `value`
  block. No implicit source (first line, whole output, raw body) is added.
- **FR-012**: Before a detail is used, every occurrence of the value of each of these MUST be
  replaced by a fixed mask: every environment variable named by any `value_env` (and any other
  `*_env` secret reference) in the health configuration, and the daemon's own secrets (the
  Telegram bot token and its part after the colon, the SMTP password, the gammu connection string
  and the password inside it, the UPS and modem passwords), and the userinfo password and every
  query parameter value of each `http` check URL, decoded and as written (a body may echo the
  request URL; the username is not masked). Values shorter than 6 characters are not masked.
  Each secret is masked twice: as written, in the original text, and then folded as in FR-013,
  in the folded text, when its folded form still has 6+ characters. So a secret split by
  newlines, tabs, runs of spaces, Unicode spaces or default-ignorable characters in the text is
  still masked, a secret that holds padding (a trailing newline) is masked where it appears as
  written, and a secret padded to 6 characters never masks its short core in ordinary text.
  Masking is literal: a secret in another encoding (a JSON escape, base64) is not recognised.
- **FR-013**: The text MUST be folded before the folded secrets are masked: default-ignorable
  characters (Unicode category Cf, Other_Default_Ignorable_Code_Point and Variation_Selector) and
  the braille blank U+2800 dropped, control characters and Unicode spaces replaced by spaces, runs
  of spaces collapsed and the ends trimmed. After masking, the detail MUST be cut to at most 100
  characters with an ellipsis when cut. Masking the folded text means masking sees the text as it
  will be shown, so folding can never rebuild a secret; cutting last means a secret at the limit
  cannot leak a prefix.
- **FR-014**: The detail MUST never include the request URL, its query or any header value.

**Resolve delay**

- **FR-015**: Every check MUST accept an optional `resolve_after` duration (default 0). With 0,
  RESOLVED is sent on the first good reading, as today.
- **FR-016**: With `resolve_after` above 0, an open problem MUST resolve only after its condition
  has had good readings without a bad one for at least `resolve_after`; a bad reading in that time
  keeps it open, sends nothing and restarts the count. The RESOLVED carries the text of the reading
  that completed the delay.
- **FR-017**: A problem waiting to resolve MUST stay open across a daemon restart and keep its good
  streak start, so the delay is neither lost nor restarted from zero after a restart.
- **FR-018**: `resolve_after` MUST NOT change when a PROBLEM opens, nor apply to conditions that
  never opened, nor to event-style alerts that have no resolved state.

**Configuration**

- **FR-019**: All new keys MUST be validated strictly like the rest of the health configuration:
  unknown keys inside `value` are rejected; `path` and `capture` are mutually exclusive and one is
  required; `path` on a command check is rejected; a pattern that does not compile, a path that
  does not parse, a negative `resolve_after` or `decimals` out of range are rejected, each naming
  the check and the key.
- **FR-020**: The example configuration and the user documentation MUST describe every new key
  with an example of a JSON entity value with a limit and of a command probe reason.

### Key Entities

- **Value block**: per check entry; source (`path` or `capture`), `format`, `decimals`, `above`,
  `below`, `non_numeric`.
- **Detail**: the short, masked, capped text rendered from the value for one reading.
- **Resolve delay**: per check `resolve_after`; per open condition, when its current good streak
  began (persisted with the condition).
- **Secret set**: the values the daemon masks in every detail, gathered once at start from the
  configuration's secret references and the daemon's own secrets.

## Success Criteria *(mandatory)*

### Measurable Outcomes

- **SC-001**: A numeric alert on a JSON endpoint is configured with one http entry and no helper
  value in any other system, and its PROBLEM states the measured value with its unit.
- **SC-002**: Every probe that today writes its reason only to the journal can have that reason in
  its PROBLEM by adding a stdout line and a `value` block, with no other change to the probe.
- **SC-003**: In tests, no detail ever contains the value of any configured secret of 6 characters
  or more, for every check kind and source.
- **SC-004**: A value oscillating across its limit every run for an hour, with `resolve_after` set
  longer than one bad-good cycle, produces exactly one PROBLEM, and one RESOLVED after it settles.
- **SC-005**: An existing configuration without the new keys loads and produces byte-identical
  alert texts.

## Assumptions

- Written for users who write a health.yaml; a configuration can switch to these keys once a
  release carries them. The key names and alert texts are in contracts/health-config.md.
- A single value per check is enough for now (approach A); comparing one field while showing
  another is out of scope and can be revisited (separate detail/value blocks, or named fields).
- Freshness checks, including URL freshness, are out of scope: they already judge a timestamp.
- Units are shown only through `format`; there is no unit conversion.
- Exact text matches such as "on"/"off" stay with `expect_body`/`forbid_body`; there is no
  `equals`/`in` comparison.
- "Above" and "below" are strict: equal to a limit is good.
- The detail cap is 100 characters; the masking minimum is 6 characters.
- A changed detail while a PROBLEM is open does not re-alert; this is the existing behaviour of the
  alert engine and is kept.
- The weekly summary and on-demand status show open problems with their latest text, so they show
  the detail without further change.
- No new third-party dependency: JSON and patterns use the standard library.
