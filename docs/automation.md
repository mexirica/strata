# CLI Automation

[User guide](user-guide.md) | [Global flags](cli-reference.md#global-flags)

## JSON output

Use `--json` to select the structured CLI protocol. Its version is independent
of the on-disk repository format. Success writes one result object to stdout:

```json
{
  "schema": "strata.v1",
  "ok": true,
  "command": "add",
  "data": {
    "cid": "..."
  }
}
```

Failure writes an error object to stderr:

```json
{
  "schema": "strata.v1",
  "ok": false,
  "error": {
    "code": "corruption",
    "message": "..."
  }
}
```

Scripts should branch on exit status and machine-readable `error.code`, not
human-readable messages. Command results and restrictions are described in the
[CLI reference](cli-reference.md).

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success |
| `1` | Unclassified failure |
| `2` | Invalid input or configuration |
| `3` | Repository or destination conflict |
| `4` | Corruption detected |
| `5` | Cancellation |
| `6` | I/O failure |

## Progress

Progress goes to stderr only in interactive sessions. It is disabled in JSON
mode or when either output stream is redirected. `--no-progress` and `--quiet`
disable progress without suppressing results or errors.

## Operation logs

`--operation-log` enables structured start/completion records on stderr for
`gc`, `scrub`, `backup`, and `restore`:

```bash
strata gc --dry-run --operation-log
```

Logs include timestamps, operation names, duration, outcome, and
success/failure counters. Combined with `--json`, stderr can contain both
operation records and error envelopes. Distinguish operation records using
their `operation` and `msg` fields rather than assuming stderr is one JSON
object.

When the storage engine warns during an operation, `storage_warning` records
precede the completion record. Each has an `event` (the warning's template,
without keys or paths) and a `count`. Warnings alone do not change the outcome.
