# Research: Alert Detail, Numeric Value Checks and Resolve Delay

## R1. JSON path syntax and implementation

- **Decision**: a tiny jq-like subset parsed at config load: `.` (the whole document), `.name`,
  `["any name"]`, `[N]` (non-negative index), chained (`.attributes.rate`,
  `.items[0].value`). Decoded with `encoding/json` into `any` (numbers via `json.Number` so the
  literal text is kept).
- **Rationale**: covers flat and nested health JSON (`.depth`, `.attributes.x`) and exporter-style
  documents; about 100 lines of pure code; no dependency (Principle III).
- **Alternatives**: a jq or JSONPath library (rejected: dependency for one feature; jq semantics are
  much larger than needed); RFC 6901 JSON Pointer `/a/b/0` (rejected: less familiar to the
  users, who write `.depth`); RE2 capture only (kept as the non-JSON fallback, not the only way).

## R2. What counts as a number

- **Decision**: after trimming surrounding whitespace, the text uses only decimal characters
  (digits, sign, `.`, `e`/`E`), `strconv.ParseFloat(s, 64)` succeeds, and the result is finite.
  JSON numbers and numeric strings are both numbers; `NaN`, `Inf`, empty, `unavailable` are not,
  and neither are the Go literal forms `ParseFloat` also takes (`1_1`, `0x1p4`).
- **Rationale**: Many JSON APIs send numbers as strings ("78.4321"); others send real numbers. One
  rule for both. Go literal syntax is not what a device or API means by a number, and accepting it
  would let `"1_1"` break `above: 10`.
- **Alternatives**: accept units inside the value ("78 °C") by stripping a suffix (rejected:
  ambiguous; use a capture group instead).

## R3. Rounding for display

- **Decision**: `strconv.FormatFloat(v, 'f', decimals, 64)` only when `decimals` is set, the value
  is a number and the raw value holds no secret; otherwise the value text is shown unchanged. A
  result that rounds to zero drops its minus sign (`-0.04` with one decimal shows `0.0`).
  Comparison uses the unrounded float.
- **Alternatives**: always normalise numbers (rejected: changes texts users did not ask to change).

## R4. Masking secrets

- **Decision**: a `Masker` holding two lists: the secret values of at least 6 runes as given, and
  their normalised forms that still have at least 6 runes. Normalising drops default-ignorable
  characters (Cf, Other_Default_Ignorable_Code_Point, Variation_Selector) and U+2800, folds
  control characters and Unicode spaces into spaces, collapses runs of spaces and trims.
  `Sanitize` is one coverage pass:
  1. fold the text into its normalised form, keeping for each normalised byte the span of
     original bytes it came from (a collapsed space maps to its whole run);
  2. mark every occurrence of every secret as given in the original text and project the marks
     onto the normalised bytes (a byte is covered when any original byte it came from is; a
     collapsed space only when the bytes on both sides of it are covered too, so `***` is never
     glued to the next word);
  3. add the occurrences of the normalised secret forms in the normalised text;
  4. write the normalised text once, each maximal covered run as one `***`, then cap at 100
     runes with `…`.

  Every occurrence is marked, overlapping ones included. Doing both kinds of coverage before any
  substitution means two overlapping secrets, one matched as given and one only after folding
  (a DSN and its password with a zero-width space inside the host), leave no fragment: an
  earlier two-pass version substituted the raw matches first and left `***ghi` for `abcdef` and
  `defghi` over `abcdef` + ZWSP + `ghi`.
- **Rationale**: a command probe inherits the whole environment; masking the values that tgshd
  knows are secret is the only enforceable guarantee without parsing output. Byte coverage is
  order-independent, so two overlapping secrets (`abcdef` and `defghi` in `abcdefghi`) leave no
  fragment behind; a replace-each loop (`strings.ReplaceAll` per secret, longest first) leaked the
  tail of the second one. Masking the normalised text means the masker sees the text as it will
  be shown: masking only before folding whitespace would turn `abcd\nefgh ijkl` into the
  secret `abcd efgh ijkl` in clear. Normalising the secrets too keeps a secret that itself holds a
  newline or a run of spaces matchable. Masking the raw forms first catches a secret whose
  padding folding would remove (`abcd\r\n`), and the 6-rune floor on the normalised forms keeps
  a padded secret (`a\n\n\n\n\n`) from masking its one-rune core all over ordinary text.
  Capping last means a secret at the cap cannot leak a prefix.
- **Limits**: masking is literal. A secret carried in another encoding (a JSON `\/` escape,
  percent-encoding, base64) is not found; the percent-encoded URL secrets below are the one
  exception. `path` decodes JSON escapes before masking, so it is preferred for JSON.
- **Alternatives**: mask only the check's own header secret (rejected: protects nothing for command
  checks); mask every environment variable (rejected: would mask ordinary values like paths and
  numbers and garble details); regex-based token detection (rejected: guesswork).
- **Gathering**: the daemon's secret env vars are the `config` fields in `cmd/main.go` tagged
  `secret` (`TELEGRAM_TOKEN`, `BOT_SMTP_PASS` in `mail.Config`, `BOT_GAMMU_DSN`, `BOT_NUT_PASS`,
  `BOT_ZTE_PASS`), so a new secret is masked by tagging it, with no second list. The tag kind adds
  derived parts: `token` the part of the bot token after the colon, `dsn` the password inside the
  DSN (URL userinfo, `password` query parameter, or `password=` key). The health config's
  `value_env` (http and freshness headers) and `phone_env` (modem probe) are listed by
  `Config.SecretEnvs()`. Each http URL adds its userinfo password and query values, decoded and as
  written; the username is not a secret.

## R5. Text composition with the existing aspect model

- **Decision**: the http check already joins aspect texts with `; ` (status, container). The value
  becomes one more aspect. When a detail exists, the plain `status N` good text is dropped so the
  PROBLEM reads `http queue-depth: 812 jobs queued (above 500)`; failing status/body/container texts
  stay. The command check prefixes `command <name>: ` as today and appends the detail after its
  reason (`probe exited with status 1; no answer within 15s …`). When the value is bad too (a
  breach, or a non-number under `problem`), both checks append the value's `Reason` instead of the
  plain detail, so the broken limit is named either way
  (`probe exited with status 1; 812 jobs queued (above 500)`). The verdict policy lives in
  `detail`: `Spec.Evaluate` returns an `Action` and a `Reason`, and each check only maps them onto
  its readings.
- **Alternatives**: a separate `Detail` field on `health.Reading` rendered by the notifier
  (rejected: every consumer — Telegram, SMS, email, /status, summary, alert log — would need to
  learn it; the text already flows everywhere).

## R6. non_numeric = ignore

- **Decision**: return a result with no reading for the condition (and no error) when the value is
  not a number and no other aspect is bad. The engine leaves the condition untouched: an open
  problem stays open, a bad streak neither grows nor resets.
- **Rationale**: matches "changes nothing"; the runner already tolerates checks that omit a
  condition.
- **Alternatives**: a Good reading (rejected: would resolve an open problem while the device is
  offline).

## R7. resolve_after state and persistence

- **Decision**: `Condition.GoodSince time.Time` in the engine; store schema v5
  `ALTER TABLE conditions ADD COLUMN good_since INTEGER` (nullable unix seconds), read and written
  with the other condition columns. The delay is measured from the first good reading to the
  current good reading; RESOLVED needs a reading (it is not sent between runs).
- **Rationale**: FR-017 needs the streak start to survive a restart; the conditions table is
  already the persisted engine state.
- **Alternatives**: keep it in memory only (rejected: a restart would either lose the open problem
  or restart the delay); reuse `BadFor` counting backwards (rejected: obscure).
- **Defaults**: `resolve_after` is a `Common` key (and on `memory`, which does not embed `Common`);
  the `defaults` block does not get it in this feature.
