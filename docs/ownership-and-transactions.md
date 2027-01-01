# Ownership and transactions

The rules behind `install`, `update` and `uninstall`. Each command's `--help` covers its use, and `internal/txn` documents the commit, undo and settle steps.

## Ownership

- p3bot owns a file only when a record names its path and the file's hash matches the record. It never replaces or removes an unrecorded or changed file, with or without `--force`.
- A binary's Go build info, read by `internal/binfo`, is the only evidence of what it is.
- p3bot runs a recorded binary only after its hash matches, checked immediately before the run.
- The one file p3bot records without having placed it is itself. `p3bot install p3bot` claims the file at the target path when that file is the running p3bot, and its build info shows that `go install` built it from a published version of p3bot. This is how the bootstrap `go install` copy becomes managed.

## All three commands

- Settle any change a crash left in flight for the module before deciding anything else.
- Change installed binaries and records only under the state lock. Take it through `clikit/filelock`; p3bot calls no `flock` and imports no other locking library.
- Write a file another process may read, such as a record or the version cache, through `clikit/atomicfile`, and create its directory with `xdg.Ensure`.

## Install

- A recorded, intact tool is `existing`, and answering that needs no network when no version is named or the named version is the recorded one.
- Each tool is checked against `PATH` after the work.

## Update

- With no names, update covers every recorded tool, and p3bot even when it has no record. p3bot with no record is `unmanaged`, which is not a failure.
- Every recorded binary of a module moves in one transaction, and a missing one is restored. p3bot itself is the exception: its missing file is `SHADOWED`, with the fix `p3bot install p3bot`.
- Without a pin, a tool never moves to an older version.
- These block the whole module:
  - A changed file. `--force` does not pass it.
  - A target version whose manifest does not declare a recorded binary. `--force` does not pass it.
  - A running background process (`CONFLICT`), or one p3bot cannot tell about, unless `--force`. Probe before replacing anything, using the probe in the recorded manifest, not the target version's.

### Self-update

- p3bot's module goes first. When p3bot moved to a newer version, it execs the new binary to update the rest, so the new index and manifest code handle them and the run prints one report.
- The exec uses the recorded absolute path and the user's own arguments, plus the hidden `--handoff` flag. The flag carries p3bot's own result and the warnings its update raised.
- The payload format in `internal/update` is a contract between p3bot versions. Every later p3bot must read format 1, so add formats and never change or remove one.
- If the exec fails, the running p3bot updates the rest itself and warns `HANDOFF_FAILED`.

## Uninstall

- Remove a binary, then its record, only when the hash matches. When the file is already gone, remove the record.
- Refuse these unless `--force`: an installed agent skill, a running background process, either one when p3bot cannot tell, and p3bot itself while other tools are recorded.
- `--all` keeps p3bot and reports it as `kept`.
- Tool data is never removed. The result names the paths that exist in `kept_data`.

## Start-of-command check

Every command that resolves configuration first compares the running p3bot with p3bot's record (`checkSelf` in `internal/cli/self.go`). The command's `p3bot.access` annotation decides the outcome.

| Finding | `read-only` | `mutating` |
| --- | --- | --- |
| The record is invalid | warns | refuses |
| The record holds only an unfinished first install | warns | refuses, unless the command installs p3bot, which settles it |
| Another p3bot than the recorded one runs | warns | refuses, unless the recorded file is gone and the command is `p3bot install p3bot` alone, which repairs it |
| The recorded p3bot runs, but `PATH` finds another or none | warns | does the work, then fails with `SHADOWED` or `NOT_ON_PATH` |

With no record at all, p3bot hints at `p3bot install p3bot` and carries on.

`completion`, `p3bot skill` with no subcommand, help and `--version` skip both the check and configuration.
