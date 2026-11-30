# Contract: health configuration keys and alert texts

This is the interface users who write a health.yaml write against.

## `value` block (on `http` and `command` entries)

```yaml
http:
  - name: queue-depth
    url: http://192.0.2.10:8080/api/queue
    headers:
      - { name: Authorization, value_env: QUEUE_TOKEN, prefix: "Bearer " }
    interval: 1m
    threshold: 10m
    resolve_after: 15m
    value:
      path: .depth                  # JSON path: .a.b, ["a b"], [0]; http only
      format: "{} jobs queued"      # {} = value; {1}..{9} = capture groups (capture only)
      # decimals: 1                 # 0-6, display only (rounds a numeric value)
      above: 500                    # breach when value > 500
      # below: 5                    # breach when value < 5; with above: below < above
      non_numeric: ignore           # ignore (default) | problem | unreadable; needs above or below

command:
  - name: job-probe
    run: [ "/usr/local/bin/job-probe" ]
    value:
      capture: '(?m)^job-probe: (.+)$'   # first group is the value
```

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `value.path` | string | — | JSON path into the body (first 64 KiB). http only. |
| `value.capture` | RE2 | — | Pattern over the body (http) or combined output (command); group 1 is the value. |
| `value.format` | string | `{}` | Detail template. |
| `value.decimals` | int 0–6 | unset | Round a numeric value for display. |
| `value.above` | number | unset | Bad when value > above. |
| `value.below` | number | unset | Bad when value < below. |
| `value.non_numeric` | enum | `ignore` | What a non-number (or missing value) means when a limit is set; rejected without `above` or `below`. |
| `resolve_after` | duration | `0` | Any check: stay good this long before RESOLVED. |

Exactly one of `path` / `capture`. Unknown keys are rejected. A value is a number when it is
written in decimal (optional sign, digits, optional fraction and exponent, surrounding spaces
ignored), as a JSON number or a string; `NaN`, infinities, `1_000` and `0x10` are not numbers.

## Alert texts

| Situation | Text |
| --- | --- |
| http, value breaks a limit | `http queue-depth: 812 jobs queued (above 500)` |
| http, recovered | `http queue-depth: 120 jobs queued` |
| http, status out of range | `http queue-depth: status 503, expected 200-399` (body not read, no detail; as today) |
| http, non_numeric: problem | `http queue-depth: value "unavailable" is not a number` |
| http, non_numeric: problem, value not found | `http queue-depth: value not found` |
| command, non_numeric: problem, value not found | `command job-probe: value not found` |
| http, body pattern fails and the value breaks a limit | `http queue-depth: status 200; body does not match expect_body; 812 jobs queued (above 500)` |
| command, non-zero exit with capture | `command job-probe: probe exited with status 1; no answer within 15s from worker` |
| command, non-zero exit (or failed pattern) and the value breaks a limit | `command queue-probe: probe exited with status 1; 812 jobs queued (above 500)` |
| command or http, other bad reason and `non_numeric: problem` | `command queue-probe: probe exited with status 1; value "unavailable" is not a number` |
| command, good with detail | `command job-probe: <detail>` |
| no `value` block | unchanged from today |

The detail is built in this order:

1. Every occurrence of a known secret value of 6+ characters, as written, is marked in the
   original text (so a password with a trailing newline is caught as it is).
2. The text is folded: default-ignorable characters are dropped (Unicode category Cf,
   Other_Default_Ignorable_Code_Point and Variation_Selector, such as a zero-width space, a soft
   hyphen, the combining grapheme joiner, variation selectors and the Hangul fillers), and so is
   the braille blank U+2800; control characters (newlines included) and every Unicode space
   (no-break space, EM SPACE, U+2028, U+3000, …) become spaces; runs of spaces collapse to one;
   and the ends are trimmed.
3. Each secret is folded the same way, and its folded form, when it still has 6+ characters, is
   marked in the folded text, together with what step 1 marked; each run of marked text then
   becomes one `***`, so a secret split by newlines, tabs, extra or
   look-alike spaces or invisible characters is still masked. A folded form under 6 characters
   is not used, so a secret padded to 6 characters never masks its short core in ordinary text.

   The known secrets are:
   - the values of tgshd's own secret variables: `TELEGRAM_TOKEN` (and its part after the colon),
     `BOT_SMTP_PASS`, `BOT_GAMMU_DSN` (and the password in it, from the userinfo, a `password`
     query parameter or a `password=` key), `BOT_NUT_PASS`, `BOT_ZTE_PASS`;
   - the values of every variable named by a `*_env` key in the health file (`value_env`,
     `phone_env`);
   - for each `http` check URL, the userinfo password and every query parameter value, both
     decoded and as written (percent-encoded); the username is not masked, and a non-secret
     query value of 6+ characters can show as `***`.
4. The detail is cut to 100 characters, ending with `…` when cut.

Masking is literal: a secret carried in another encoding (a JSON `\/` escape, percent-encoding
other than the URL forms above, base64) is not recognised. For JSON prefer `path`, which decodes
escapes before masking.

## Semantics

- A changed detail while a PROBLEM is open does not send a new alert; `/status` and the weekly
  summary show the latest text.
- `non_numeric: ignore`: the run leaves the condition untouched (unless another aspect is bad).
- `non_numeric: unreadable`: checker error `http/<name>/unreadable` or `command/<name>/unreadable`
  once the value has stayed non-numeric for `threshold`.
- `resolve_after`: a bad reading while waiting keeps the problem open, sends nothing and restarts
  the wait. The wait survives a restart.
