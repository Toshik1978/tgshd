# Data Model: Alert Detail, Numeric Value Checks and Resolve Delay

## config.Value (YAML `value:` on an `http` or `command` entry)

| Field | YAML | Type | Rules |
| --- | --- | --- | --- |
| Path | `path` | string | JSON path (research R1). http only. Exactly one of `path` / `capture`. |
| Capture | `capture` | string | RE2; must compile and have at least one capture group. |
| Format | `format` | string | Optional. Must contain `{}` or `{N}`; `{N}` (1–9) only with `capture` and N ≤ group count. Without it the detail is the value. `{{`/`}}` write literal braces. |
| Decimals | `decimals` | *int | Optional, 0–6. Display rounding of a numeric value. |
| Above | `above` | *float64 | Optional, finite. Value > Above is a breach. |
| Below | `below` | *float64 | Optional, finite. Value < Below is a breach. With Above: Below < Above. |
| NonNumeric | `non_numeric` | enum | `ignore` (default when a limit is set) \| `problem` \| `unreadable`. Only with Above or Below. |

Unknown keys inside `value` are rejected (strict loader). `Value.DetailConfig()` converts the block
to a `detail.Config`. The loader checks only what is YAML-specific (`path` is http only) and then
calls `detail.New` for every other rule, so the rules live in one place; `detail.New`'s errors name
the key (`value.decimals 7 must be within 0-6`).

## config.Common / config.Memory / config.ModemProbe

| Field | YAML | Type | Rules |
| --- | --- | --- | --- |
| ResolveAfter | `resolve_after` | Duration | ≥ 0, default 0 (resolve at once). |

## config.Config.SecretEnvs() []string

Every environment variable name referenced by a `*_env` key in the loaded configuration
(`headers[].value_env` of http and freshness entries, `modem_probe.phone_env`), deduplicated.

## Daemon secrets (`cmd`)

The `config` struct in `cmd/main.go` (and the nested `mail.Config`) tags each secret field with
`secret:"<kind>"`; `secretEnvs` lists them by reflection, so there is no second list to keep in
step. Kinds: `true` (the value), `token` (also the part after the colon: `TELEGRAM_TOKEN`), `dsn`
(also the password inside it: `BOT_GAMMU_DSN`, from the URL userinfo, a `password` query parameter
or a `password=` key). `secretValues` adds the `SecretEnvs()` values and each http URL's userinfo
password and query values (decoded and as written).

## detail.Config (pure, owned by `pkg/health/detail`)

The detail-owned form of a value block: `Path`, `Capture`, `Format`, `Decimals *int`,
`Above *float64`, `Below *float64`, `NonNumeric NonNumericPolicy` (empty means ignore). `detail`
does not import `config`; `config` imports `detail`.

## detail.Spec (compiled, pure)

`New(c detail.Config, m *detail.Masker) (*Spec, error)` checks every rule of the table above
(except `path` being http only) and compiles the parsed path or regexp, the parsed format,
decimals, limits and the non_numeric policy. A nil masker masks nothing but still sanitises.

`Evaluate(input []byte) Outcome`

## detail.Outcome

| Field | Meaning |
| --- | --- |
| Detail | Rendered text: normalised, masked, ≤ 100 runes; empty when nothing was extracted. A good reading shows it. |
| Action | What the check does with its condition (below). The zero Outcome is `Good` with no detail. |
| Reason | Why, for any Action but `Good`, without the check's prefix: `<detail> (above 75)` for a breach, `value "<raw>" is not a number` or `value not found` otherwise. The raw value is masked and sanitised. |

Unexported diagnostics, used by the package's own tests: whether a value was found, whether it is
numeric, the verdict against the limits (no limits, in range, above, below, non-numeric) and the
limit text (`above 75`).

## detail.Action and detail.NonNumericPolicy

| Verdict | Action |
| --- | --- |
| no limits, in range | `Good` |
| above, below | `Bad` |
| non-numeric or missing, policy `ignore` (or empty) | `Ignore`: no reading, the condition is untouched |
| non-numeric or missing, policy `problem` | `Bad` |
| non-numeric or missing, policy `unreadable` | `Unreadable`: a transient Unknown reading |

Each check keeps its own precedence: a failed status, exit or pattern stands whatever the value
says; the value's `Reason` is then appended when the Action is `Bad`, else its `Detail`.

## detail.Masker

`NewMasker(values []string)` keeps each value of at least 6 runes as given, and its normalised
form (default-ignorable characters and U+2800 dropped, control characters and Unicode spaces as
spaces, runs of spaces collapsed, trimmed) when that still has 6 runes; each list is
deduplicated. `Mask(s)` marks every byte of every occurrence of every secret, overlaps included,
and replaces each maximal marked run with one `***`, so the order of the secrets does not matter.
`Sanitize(s)` is one coverage pass: it folds `s` with a map from each normalised byte back to its
original bytes, marks the secrets as given in `s` and projects those marks onto the normalised
bytes (a collapsed space joins the mask only between two covered bytes), adds the occurrences of the normalised forms in the normalised text, writes the normalised
text once with one `***` per covered run, then caps at 100 runes with `…`. So the order of the
secrets does not matter for `Sanitize` either, and overlapping secrets leave no fragment. A nil Masker masks nothing (tests, hand-built configs).

## health.Timing

`Engine.Apply(now, check, t Timing, readings)` takes the check's `Interval`, `Threshold` and
`ResolveAfter` as one struct with named fields, so the three durations cannot be swapped at a call
site; `health.Check.Timing()` builds it.

## health.Condition (engine, persisted)

| Field | Change |
| --- | --- |
| GoodSince | NEW. When the current uninterrupted good streak of an open condition began; zero when the condition is bad or not waiting. |

State transitions with `resolve_after = R > 0`:

```text
closed/bad-streak --threshold reached--> OPEN --good--> OPEN(waiting, GoodSince=t)
OPEN(waiting) --bad--> OPEN (GoodSince cleared, no alert)
OPEN(waiting) --good at t' with t'-GoodSince >= R--> RESOLVED (condition deleted)
```

With R = 0 the first good reading resolves, as today.

## store: conditions table (schema v5)

`ALTER TABLE conditions ADD COLUMN good_since INTEGER` (unix seconds, NULL when zero).
