# Diagnosis

The rules for `doctor` and the commands that only report. Their `--help` describes each check, state and field.

## What each command may run

None of these changes anything but caches.

| Command | `go` | A recorded tool | Network |
| --- | --- | --- | --- |
| `p3bot` with no command | no | no | no |
| `quickstart` | no | no | no |
| `list` | version lookup | no | version lookup |
| `get` | version lookup, or the latest manifest of a tool with no record | yes | the same |
| `env` | `go env` | no | no |
| `doctor` | `go env`, proxy check | yes | proxy check |

- A recorded tool runs only after its hash matches the record. Nothing ever runs a managed tool found by name on `PATH`, or `brew`.
- `list` and `get` look up the latest version only for an intact recorded binary, through the cache and with a short timeout.
- `quickstart` judges a tool from its record and hash alone. It prints no command that runs a tool needing attention: one that is missing, modified, pending, invalid or unreadable.

## Cannot tell is an answer

- Report what p3bot could not find out as unknown, never as missing, current or healthy. A failed lookup makes a `list` row `unknown`.
- For `list`, `get`, `env`, `quickstart` and bare `p3bot`, what they find is never a failure. A tool's state, an unreachable proxy, a missing `go` or an unreadable record is a warning at most. Bad arguments and configuration still fail.
- Bare `p3bot` shows its problem count as `unknown` when a local check could not run.

## Asking a tool about itself

`internal/probe` asks a recorded binary three things: whether its skill is installed (`<tool> skill list`), what skill it installs (`<tool> skill`), and whether its background process runs (the probe in its manifest). The answer is yes, no, cannot tell, missing or modified, and the last two mean nothing ran. `uninstall`, `update`, `get` and `doctor` share it.

Render a recorded tool's command in a fix with `probe.Command`. It uses the recorded path when `PATH` would run another copy.

## Doctor

- Each problem has a code, the problem, its evidence and a fix. Each check that could not run carries its coded error instead.
- Any problem makes the run `PROBLEMS_FOUND` (exit 1). With none, the checks that could not run roll up through `report.Rollup`, so an unreachable proxy alone exits 75.
- A Homebrew copy is one whose path has a `Cellar` component after resolving symlinks. A Homebrew prefix alone is no evidence.
- Bare `p3bot` counts problems from the local checks only, which read files, records and `PATH`. A check that needs `go`, a tool or the network does not belong in `local`.
