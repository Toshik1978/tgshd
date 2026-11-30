# Implementation Plan: Alert Detail, Numeric Value Checks and Resolve Delay

**Branch**: `007-value-detail-checks` (work is committed on `main`) | **Date**: 2026-11-29 | **Spec**: [spec.md](spec.md)

**Input**: Feature specification from `specs/007-value-detail-checks/spec.md`

## Summary

`http` and `command` checks gain an optional `value` block. It extracts one value from the http
body (a jq-like JSON path or an RE2 capture) or the command output (RE2 capture), renders a short
masked detail through `format`/`decimals`, and optionally compares the number against `above` /
`below`, with `non_numeric` deciding what a non-number means. Every check gains `resolve_after`,
a delay the alert engine waits through good readings before it sends RESOLVED.

The extraction, rendering, masking and comparison are one new pure package,
`pkg/health/detail`, used by both checks. The secret set is gathered once in `cmd` from the
daemon's own secret environment variables and the health configuration's `*_env` references, and
handed to the checks. `resolve_after` lives in the engine, with one new persisted condition field.

### Approach (chosen in brainstorming)

- **A, chosen**: one `value` block per check. The value is extracted once; the same value is shown
  and compared. Trade-off: one field cannot be compared while another is shown; `{1}`…`{9}`
  capture references in `format` cover most of that.
- **B, rejected**: separate `detail` and `value` blocks, each with its own source. More flexible,
  but the common case repeats the same path twice and the two can drift apart.
- **C, rejected**: named fields plus references (`fields:` map, `detail:` template,
  `value: {field: …}`). Most expressive and most to write; nothing needs it yet.
- Revisit B or C if a need appears to compare one field and show another.
- **Hysteresis** (a second, resolve-side limit) was replaced by a generic `resolve_after` on every
  check: it needs no numeric concept, and it also calms flapping http and command checks.

## Technical Context

**Language/Version**: Go 1.27 (`go.mod`)

**Primary Dependencies**: standard library only for the new code (`encoding/json`, `regexp`,
`strconv`, `strings`, `unicode`); existing uber/fx, zap, yaml loader. No new dependency.

**Storage**: SQLite state store (`pkg/health/store`): one forward migration (schema v5) adds the
condition's good-streak start.

**Testing**: standard library `testing`, table-driven, hand-written fakes.

**Target Platform**: Linux server (Ubuntu), static `CGO_ENABLED=0` binary, distroless image.

**Project Type**: daemon (single Go module).

**Performance Goals**: negligible: one JSON decode of at most 64 KiB, or one regexp match over
output already captured, per run of a configured check.

**Constraints**: no secret may reach Telegram/SMS/email; Telegram 4096-unit limit (detail capped
at 100 characters); existing configs produce byte-identical texts (SC-005).

**Scale/Scope**: tens of checks per host.

## Constitution Check

*GATE: Must pass before Phase 0 research. Re-check after Phase 1 design.*

| Principle | Status | Notes |
| --- | --- | --- |
| I. Idiomatic Go, stdlib first | Pass | New pure package with one responsibility; stdlib only; errors wrapped with `%w`. |
| II. Test-first, stdlib testing | Pass | `pkg/health/detail` is pure and inside `COVERPKG` (`pkg/health/...`); engine, config, checks, store already are. Secret gathering in `cmd` is a thin function with its own tests. |
| III. Dependency discipline | Pass | No new dependency. A JSON-path library was considered and rejected (research R1). |
| IV. CGO-free | Pass | Nothing new touches cgo. |
| V. Env-gated, always starts | Pass | No new optional feature. A value block that cannot extract never stops the daemon; it degrades to today's text. |
| VI. Public repo hygiene | Pass | Examples use `example.org`, RFC 5737 addresses, generic names (`queue-depth`, `job-probe`). No real host data. |
| VII. Commit discipline | Pass | Conventional Commits on `main`; no push without request. |

Post-design re-check: Pass (no change).

## Project Structure

### Documentation (this feature)

```text
specs/007-value-detail-checks/
├── plan.md
├── research.md
├── data-model.md
├── quickstart.md
├── contracts/
│   └── health-config.md     # the new YAML keys and the alert texts they produce
└── tasks.md                 # /speckit-tasks
```

### Source Code (repository root)

```text
pkg/health/detail/           # NEW, pure: Config, Spec (compiled value block, owns every value
                             #   rule), JSON path, extract, render (format/decimals), normalise +
                             #   mask + cap, compare, Outcome{Detail, Action, Reason}
pkg/health/config/           # Value type + DetailConfig(); validation = path http-only + detail.New;
                             #   Common.ResolveAfter (+ Memory, ModemProbe);
                             #   SecretEnvs() listing every *_env name in the config
pkg/health/check/httpcheck/  # Options.Detail (secret masker); judge value from the body
pkg/health/check/command/    # value from output; detail on Good and Bad readings
pkg/health/engine.go         # resolve delay: Condition.GoodSince; Apply takes a Timing
pkg/health/runner/           # passes the check's Timing (resolve_after included) to the engine
pkg/health/store/            # schema v5: conditions.good_since
cmd/health*.go               # build the secret set (secret-tagged config fields, *_env values,
                             #   http URL secrets); pass it to the checks
config/health.example.yaml   # documents the keys
README.md                    # health config reference
```

**Structure Decision**: one new pure package (`pkg/health/detail`) shared by the two checks keeps
the decision logic test-only and inside the coverage gate; checks stay thin. The engine change is
local to `engine.go` plus a store migration.

## Design Notes

1. **`pkg/health/detail`** exposes a compiled `Spec` built by `detail.New(detail.Config, *Masker)`
   (`config.Value.DetailConfig()` converts the YAML block; `detail` never imports `config`) and an
   `Evaluate(input []byte) Outcome`. `detail.New` owns every value rule (source, format, decimals
   0–6, finite limits with below < above, non_numeric only with a limit); the config loader adds
   only that `path` is http only. `Outcome` holds the rendered `Detail` (already normalised,
   masked and capped), the `Action` the check takes (`Good`, `Bad`, `Ignore`, `Unreadable`: the
   limit verdict with the non_numeric policy applied) and the `Reason` text for any Action but
   Good. The verdict itself stays unexported. The masker is a `Masker` value built once from the
   secret values (`NewMasker(values []string)`); the Spec takes it at build time.
2. **JSON path** (research R1): `.` then segments `.name`, `["quoted name"]`, `[N]`; parsed at load.
   Strings are taken as-is, numbers by their literal text, booleans as `true`/`false`, null
   and objects/arrays count as missing.
3. **Text composition** (FR-006, clarification): the check's existing reason texts stay; the detail
   is joined with `; `. A limit breach adds `detail (above 75)` as the bad aspect; when another
   aspect is bad too, both checks append the value's reason, so the limit is still named. With a value
   block and no other bad aspect, the http text is `http <name>: <detail>` (the `status 200`
   aspect is dropped when a detail exists, so the PROBLEM reads as the value alone); command
   good readings get `command <name>: <detail>`. Without a value block nothing changes.
4. **non_numeric** maps onto existing mechanisms: `ignore` returns no reading for the condition
   when no other aspect is bad (the condition is untouched, like an omitted reading today);
   `problem` is a Bad aspect `value "<masked text>" is not a number`; `unreadable` returns an
   Unknown `Transient` reading, which the runner already turns into a checker error after
   `threshold` (the `timeout_verdict: unreadable` path).
5. **resolve_after**: `Condition` gains `GoodSince`. In `good()`, an open condition with
   `resolveAfter > 0` records `GoodSince` on the first good reading, updates `LastText`, and sends
   RESOLVED only when a good reading arrives with `now − GoodSince ≥ resolveAfter`. `bad()` clears
   `GoodSince`. A non-open condition is deleted as today. `Apply` takes a `health.Timing`
   (`Interval`, `Threshold`, `ResolveAfter`) in place of loose durations; the runner passes
   `chk.Timing()`. Store schema v5 adds `good_since` (nullable unix).
6. **Secret set**: `cmd` collects the values of the daemon variables whose `config` fields are
   tagged `secret` (`TELEGRAM_TOKEN` and its part after the colon, `BOT_SMTP_PASS`,
   `BOT_GAMMU_DSN` and the password inside it from the userinfo, a `password` query parameter or a
   key=value DSN, `BOT_NUT_PASS`, `BOT_ZTE_PASS`), every env var named by a `*_env` key in the
   health config (`config.Config.SecretEnvs()`), and each http URL's userinfo password and query
   values, decoded and as written. Values under 6 characters are skipped (FR-012). `Sanitize`
   marks the secrets as given in the original text, normalises the text (default-ignorable
   characters dropped, control characters and Unicode spaces folded) and projects those marks onto
   it, adds the normalised secret forms of 6+ runes, writes one `***` per covered run, then caps:
   one coverage pass (research R4).

## Complexity Tracking

No constitution violations.
