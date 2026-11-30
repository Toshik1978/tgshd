---

description: "Task list for alert detail, numeric value checks and resolve delay"
---

# Tasks: Alert Detail, Numeric Value Checks and Resolve Delay

**Input**: Design documents from `/specs/007-value-detail-checks/`

**Prerequisites**: plan.md, spec.md, research.md, data-model.md, contracts/health-config.md, quickstart.md

**Tests**: Every task is implemented test-first (Constitution II): each task writes its own tests,
standard library `testing` only, table-driven with hand-written fakes and `httptest` servers.
There are no standalone test tasks.

**Public repository**: tests, docs and examples use `example.org`, RFC 5737 addresses and generic
names (`queue-depth`, `job-probe`, `QUEUE_TOKEN`-style placeholders) only.

## Format: `[ID] [P?] [Story] Description`

- **[P]**: can run in parallel (different files, no dependency on an incomplete task)
- **[Story]**: US1–US3 from spec.md

---

## Phase 1: Foundational — detail core, config and secret set

**Purpose**: the pure building blocks every story uses. No behaviour change for existing configs.

- [x] T001 [P] Create package pkg/health/detail with pkg/health/detail/doc.go and pkg/health/detail/path.go: `ParsePath(s string) (Path, error)` for the jq-like subset "`.` (the whole document), `.name`, `[\"any name\"]`, `[N]` (non-negative index), chained" (research R1), and `Path.Lookup(body []byte) (text string, found bool)` decoding with `encoding/json` + `UseNumber`: strings as-is, numbers by their literal text, booleans `true`/`false`, null/objects/arrays/missing/invalid JSON → not found; tests in pkg/health/detail/path_test.go cover parse errors (empty, no leading dot, unterminated bracket, negative index), nested `{"state":"78.4321","attributes":{...}}`, nested arrays, quoted names with dots, invalid JSON
- [x] T002 [P] Add pkg/health/detail/mask.go: `NewMasker(values []string) *Masker` keeping values of at least 6 runes as given, plus their normalised forms that still have 6 runes, deduplicated; `(*Masker).Mask(s string) string` replaces every byte covered by any occurrence of any secret with one `***` per run (nil Masker masks nothing); `Sanitize(s string) string` in one coverage pass marks the secrets as given in the original text, normalises (drops default-ignorable characters and U+2800, turns control characters and Unicode spaces into a space, collapses runs of spaces, trims) with a byte map back to the original, projects the marks onto the normalised text, adds the normalised forms, writes one `***` per covered run, and cuts to at most 100 runes with a trailing `…` when cut (mask before cap, research R4); tests in pkg/health/detail/mask_test.go cover overlapping secrets, a secret straddling the 100-rune boundary, short values ignored, multi-line input, UTF-8 rune counting
- [x] T003 [P] Add pkg/health/detail/format.go: `ParseFormat(s string, groups int) (Format, error)` where `{}` is the value and `{1}`…`{9}` capture groups, `{{`/`}}` literal braces; empty format means `{}`; reject a format with no placeholder, an unknown `{x}`, a group index above `groups` (and any `{N}` when `groups` is 0, i.e. a path source); `Format.Render(value string, groups []string) string`; plus `Number(s string) (float64, bool)` = `strconv.ParseFloat(strings.TrimSpace(s), 64)` and finite (research R2) and `Round(s string, decimals int) string` = `strconv.FormatFloat(v, 'f', decimals, 64)` for numbers, unchanged otherwise (R3); tests in pkg/health/detail/format_test.go
- [x] T004 Add `config.Value` in pkg/health/config/checks.go (`path`, `capture`, `format`, `decimals *int`, `above *float64`, `below *float64`, `non_numeric` enum `ignore` (default) | `problem` | `unreadable`) and the field `Value *Value \`yaml:"value"\`` on `HTTP` and `Command`; validate in pkg/health/config/validate.go, naming the check and key: "Exactly one of `path` / `capture`"; `path` on a command entry rejected; capture must compile and have at least one group; path must parse (`detail.ParsePath`); format must parse (`detail.ParseFormat` with the capture's group count); "Decimals 0–6"; "With Above: Below < Above"; `non_numeric` "Only with Above or Below"; unknown keys inside `value` rejected by the strict loader; tests in pkg/health/config/config_test.go (table of valid and invalid YAML snippets) (FR-001, FR-002, FR-004, FR-005, FR-007, FR-010, FR-019)
- [x] T005 Add `(*Config).SecretEnvs() []string` in pkg/health/config/config.go returning, deduplicated and sorted, every env var name referenced by a `*_env` key: `headers[].value_env` of http and freshness entries and `modem_probe.phone_env`; tests in pkg/health/config/config_test.go (FR-012)
- [x] T006 Add `secretValues(getenv func(string) string, cfg *config.Config) []string` in cmd/health_adapters.go collecting the values of `TELEGRAM_TOKEN`, `BOT_SMTP_PASS`, `BOT_GAMMU_DSN` (plus the password inside it when it parses as a URL with userinfo or as a key=value DSN with `password=`), `BOT_NUT_PASS`, `BOT_ZTE_PASS` and every name from `cfg.SecretEnvs()`, skipping empty values; build one `*detail.Masker` from them in the health wiring (cmd/health.go) and provide it to the fx graph; tests in cmd/health_test.go with a fake getenv (FR-012, plan Design Note 6)

**Checkpoint**: the detail package, the config keys and the masker exist; nothing uses them yet.

---

## Phase 2: User Story 1 — See why a check failed (Priority: P1) 🎯 MVP

**Goal**: a `value` block without limits puts a masked, capped detail into PROBLEM and RESOLVED
texts of http and command checks.

**Independent Test**: a command probe that exits 1 printing `job-probe: no answer within 15s`
with `capture: '(?m)^job-probe: (.+)$'` produces `command <name>: probe exited with status 1; no
answer within 15s`; an http body `{"rate":"78.4321"}` with `path: .rate`, `format: "{} jobs/s"`,
`decimals: 1` produces a good reading `http <name>: 78.4 jobs/s`; quickstart.md "command reason".

- [x] T007 [US1] Add pkg/health/detail/spec.go: `New(v config.Value, m *Masker) (*Spec, error)` compiling the block, and `(*Spec).Evaluate(input []byte) Outcome` extracting the value (path lookup, or the capture's first group with all groups available to the format), rendering through the format and `decimals`, then `Sanitize` with the masker; `Outcome{Detail string; Found bool; Numeric bool; Verdict; LimitText string; Raw string}` per data-model.md, with `Verdict` = `NoLimits` in this task; no match / missing path → `Found=false`, empty detail; tests in pkg/health/detail/spec_test.go including a secret in the extracted value rendered as `***` (FR-002, FR-003, FR-004, FR-005, FR-011, FR-013, FR-014)
- [x] T008 [US1] In pkg/health/check/httpcheck/httpcheck.go add `Options.Masker *detail.Masker`, build the entry's `*detail.Spec` in `New`, and in `judgeBody` read the body (first 64 KiB, only when the status is in range) also when only `value` is set; the value becomes one more aspect: with a detail, a good reading reads `http <name>: <detail>` (the plain `status N` text dropped) and a bad body/container aspect keeps its reason with `; <detail>` appended; an out-of-range status keeps today's text (no body read); no `value` block → byte-identical texts; tests in pkg/health/check/httpcheck/httpcheck_test.go with `httptest` servers (FR-003, FR-006, FR-014, SC-005, research R5)
- [x] T009 [US1] In pkg/health/check/command/command.go accept the masker (constructor option `WithMasker(*detail.Masker)`), build the `*detail.Spec`, evaluate it on the probe output whether it exited zero or not (not after a timeout); bad readings read `command <name>: <reason>; <detail>`; good readings with a detail read `command <name>: <detail>` (today's empty good text kept without a value block); tests in pkg/health/check/command/command_test.go, including RESOLVED text taken from the recovering reading through `health.Engine` (FR-003, FR-006, US1 scenarios 1, 4, 5, 6)
- [x] T010 [US1] Pass the fx-provided `*detail.Masker` into every http check (`httpcheck.Options.Masker`) and command check (`command.WithMasker`) in cmd/health_services.go; tests in cmd/health_services_test.go assert a command check built from config with a `value` block masks a secret env value set via `t.Setenv` (FR-012)

**Checkpoint**: details appear in alerts; existing configs read exactly as before.

---

## Phase 3: User Story 2 — Alert on a number crossing a limit (Priority: P1)

**Goal**: `above`/`below` judge the value; `non_numeric` decides what a non-number means.

**Independent Test**: `above: 500`, `threshold: 0`: 501 → PROBLEM `http <name>: 501 jobs queued (above
500)`; 499 → RESOLVED; `"unavailable"` → no reading; quickstart.md "value with a limit".

- [x] T011 [US2] Extend `(*Spec).Evaluate` in pkg/health/detail/spec.go with the limits: "Value > Above is a breach", "Value < Below is a breach", equal is good; `Verdict` `InRange` / `Above` / `Below` / `NonNumeric`; `LimitText` `above 75` / `below 10` written as configured; a missing value or pattern miss counts as `NonNumeric` when limits are set; `Raw` holds the masked, sanitised value text; comparisons use the unrounded value; tests in pkg/health/detail/spec_test.go (FR-005, FR-007)
- [x] T012 [US2] Apply the verdict in pkg/health/check/httpcheck/httpcheck.go: a breach is a bad aspect `<detail> (<LimitText>)`; `non_numeric: problem` is a bad aspect `value "<Raw>" is not a number`; `non_numeric: unreadable` returns an Unknown `Transient` reading with that text (the runner's existing threshold-then-checker-error path, key `http/<name>/unreadable` as the command check uses); `non_numeric: ignore` returns no reading for the condition when no other aspect is bad, else the bad reading stands (research R6); tests in pkg/health/check/httpcheck/httpcheck_test.go for each case plus status out of range combined with a breach (FR-006, FR-008, FR-009, US2 scenarios 1–7)
- [x] T013 [US2] Apply the same verdict rules in pkg/health/check/command/command.go: breach → bad `command <name>: <detail> (<LimitText>)` counting a fix strike like any bad reading; `problem` → bad; `unreadable` → the existing `unreadableTimeout`-style transient Unknown reading (no fix strike); `ignore` → no reading for the condition when the probe exited zero and the output patterns pass, strike count unchanged; tests in pkg/health/check/command/command_test.go (FR-008, FR-009)

**Checkpoint**: numeric limits work on any JSON endpoint and any probe output.

---

## Phase 4: User Story 3 — Do not flap at a limit (Priority: P2)

**Goal**: `resolve_after` on every check holds RESOLVED until the condition has stayed good that
long; the wait survives a restart.

**Independent Test**: engine table test with `threshold: 0`, `resolve_after: 10m`, 5-minute
readings bad, good, bad, good, good, good → exactly one PROBLEM, one RESOLVED at the third
consecutive good reading; quickstart.md "resolve delay".

- [x] T014 [US3] Add `ResolveAfter Duration \`yaml:"resolve_after"\`` to `config.Common` in pkg/health/config/types.go and to `config.Memory` in pkg/health/config/checks.go; validate "≥ 0, default 0 (resolve at once)" in pkg/health/config/validate.go; tests in pkg/health/config/config_test.go (FR-015, FR-019)
- [x] T015 [US3] In pkg/health/engine.go add `Condition.GoodSince time.Time` and a `resolveAfter time.Duration` argument to `Engine.Apply` (update every caller); `good()` for an open condition with `resolveAfter > 0`: set `GoodSince` on the first good reading, update `LastText` with a non-empty text, and send RESOLVED (carrying the completing reading's text, else `LastText`) only when `now − GoodSince ≥ resolveAfter`; `bad()` clears `GoodSince`; non-open conditions and `resolveAfter == 0` behave exactly as today; event readings unaffected; tests in pkg/health/engine_test.go per data-model.md state transitions (FR-016, FR-018, SC-004)
- [x] T016 [US3] Add schema v5 in pkg/health/store/store.go (`ALTER TABLE conditions ADD COLUMN good_since INTEGER`, nullable unix seconds) and read/write `GoodSince` with the other condition columns in pkg/health/store/state.go; tests in pkg/health/store (migration from v4 keeps rows, round trip of a waiting condition, NULL for zero) (FR-017)
- [x] T017 [US3] Pass each check's `resolve_after` from the runner to `Engine.Apply` in pkg/health/runner/runner.go (the runner's per-check struct gains `ResolveAfter`, filled in the cmd wiring for every check kind including memory in cmd/health*.go); tests in pkg/health/runner (a restored waiting condition resolves on schedule after a restart, not early, not lost) (FR-015, FR-017)

**Checkpoint**: a value hovering at its limit sends one PROBLEM and one RESOLVED.

---

## Phase 5: Polish & Cross-Cutting Concerns

- [x] T018 Document `value` (all keys, the JSON entity with a limit example and the command probe reason example from contracts/health-config.md) and `resolve_after` in config/health.example.yaml and the health configuration section of README.md, including the masking rule and the 100-character cap; add `pkg/health/detail` to the package map in .claude/CLAUDE.md (FR-020)
- [x] T019 Run `task lint` and `task test:coverage` (80% floor over COVERPKG) and the quickstart.md manual checks with `tgshd check --once`; fix anything they report in the files they name (SC-001–SC-005)

---

## Dependencies & Execution Order

- Phase 1 blocks everything. T001, T002, T003 are parallel; T004 needs T001 and T003 (validation
  calls `ParsePath`/`ParseFormat`); T005 then T006.
- Phase 2 (US1) needs Phase 1. T007 → T008 and T009 (parallel in different packages, kept
  sequential here for one-commit-per-phase simplicity) → T010.
- Phase 3 (US2) needs Phase 2: T011 → T012 → T013.
- Phase 4 (US3) is independent of Phases 2–3 (needs only Phase 1 for nothing; it may run right
  after Phase 1): T014 → T015 → T016 → T017.
- Phase 5 last.

## Parallel Example

```text
Phase 1: T001 (path.go) | T002 (mask.go) | T003 (format.go)
```

## Implementation Strategy

1. MVP: Phases 1–2 (details in alerts) — already useful for every probe that logs its reason.
2. Phase 3 delivers the numeric limits, so a health.yaml needs no helper probe to compare a value.
3. Phase 4 calms flapping for all checks.
4. Phase 5 documents the final keys and alert texts (README.md, contracts/health-config.md) for
   users who write a health.yaml.

## Phase 6: Convergence

- [x] T020 Add each http entry's URL secrets (userinfo password and query parameter values of at least 6 characters) to the masking set in cmd/health_adapters.go `secretValues`, so a body that echoes the request URL cannot leak them into a detail; tests in cmd/health_adapters_test.go and an httpcheck test where an echoed `user:pass@` or `?token=` shows as `***` per FR-014 (partial)
- [x] T021 Accept `resolve_after` on `modem_probe` (pkg/health/config/checks.go `ModemProbe`, validated ≥ 0 like the other checks) and pass it into the check's runner `Common` in cmd/health_sms.go; update the "not by modem_probe" note in config/health.example.yaml and README.md; tests in pkg/health/config/config_test.go per FR-015 (partial)
- [x] T022 Add masking tests for a secret reached through an http `capture` and through a `{N}` capture-group placeholder in `format` (pkg/health/check/httpcheck/httpcheck_test.go, pkg/health/detail/spec_test.go) per SC-003 (partial)

## Phase 7: Convergence

- [x] T023 Document that `modem_probe` gives one good reading per returned probe, so `resolve_after` above 0 delays RESOLVED until the next passing probe after the delay; fix README.md "Keys every check accepts (`modem_probe` takes none of them)", add `resolve_after` to the README `modem_probe` row and example and to the `modem_probe:` block in config/health.example.yaml per FR-015, FR-020 (partial)
- [x] T024 Stop adding the http URL username to the masking set in cmd/health_adapters.go `urlSecrets` (keep the userinfo password and query values) and update its tests; add a `buildModemProbeCheck` test in cmd asserting a configured `resolve_after` reaches `health.Check.ResolveAfter` per FR-012, FR-015 (partial)

## Phase 8: Convergence

- [x] T025 Document in the README masking paragraph and the config/health.example.yaml `value` comment that each http check URL's userinfo password and query parameter values (6+ characters) are also masked in details, so a non-secret query value can show as `***` per FR-012, FR-014, FR-020 (partial)
