# Contract: Messages

`<host>` is the configured host prefix. Times use the existing `formatSince` (`15:04` today,
`02 Jan 15:04` otherwise). Every Telegram text is capped at 4096 UTF-16 units by the existing
render; quoted first texts are capped at 256 UTF-8 bytes.

## CHECKER OK (Telegram, silent, Alerts topic; email when the error was emailed)

```text
<host>: CHECKER OK: <check>: <first text> (since <since>)
```

Email subject: `<host>: CHECKER OK: <check>`; body: as the Telegram text.

Example (the incident):

```text
host1: CHECKER OK: temps: NVIDIA driver/library mismatch: GPU down until reboot (since 03:40)
```

The state-write recovery keeps its own text: `CHECKER OK: health: state can be saved again
(since <since>)`.

## NVIDIA mismatch (CHECKER ERROR, key `temps/gpu/driver`)

```text
<host>: CHECKER ERROR: temps: NVIDIA driver/library mismatch: GPU down until reboot
```

Other GPU tool failures: `read gpus: nvidia-smi: run nvidia-smi: exit status N: <tool output>`.

## Telegram delivery OK (email only; a log line without a relay)

Subject: `<host>: CHECKER OK: notify`; body:

```text
<host>: CHECKER OK: notify: Telegram delivery OK (failed since <since>)
```

## Undelivered earlier (prefix lines)

```text
PROBLEM: <text> (since <since>), no longer open      ← unchanged
RESOLVED: <text> (at <dropped-message created time>)
CHECKER OK: <text>
```

The folded tail becomes `… and N more undelivered messages`.

## CLEARED (Telegram, silent, Alerts topic)

```text
<host>: CLEARED: <key> no longer judged
```

## Memory guard danger over (Telegram, silent, Alerts topic)

```text
<host>: memory guard: danger over (since <episode start>)
```

## `/history`

New line kind, rendered by the existing formatter: `CHECKER OK` with time, check and text.
