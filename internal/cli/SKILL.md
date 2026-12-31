---
name: p3bot
description: >-
  Installing and maintaining the p3bot command-line tools (start, tk, tkv,
  kagi, snag, webctl, hotseat, kb) with the p3bot CLI. Use when setting up a
  machine or an agent, installing, updating, or uninstalling a p3bot tool,
  checking what is installed or outdated, or when a p3bot tool is missing,
  broken, not found, or shadowed on PATH — even if they only say "install
  tk", "update my tools", "is snag installed", "set up this machine", or
  "the tool isn't on my PATH".
---

# Installing and maintaining tools with p3bot

- p3bot never prompts. Missing input fails with INPUT_REQUIRED and lists `valid_values`
- Results go to stdout; warnings, hints, and progress go to stderr. Use `--json` when branching on the result
- p3bot owns only the binaries it installed. It records each file's hash and never replaces or deletes a file it did not install or that changed since, even with `--force`. A copy from Homebrew or `go install` is left alone and is no evidence a tool is installed
- Each install, update, and uninstall of a module is a transaction: it ends at the new state or the old one. With several tools named, one tool's failure neither undoes nor hides another's result: read each entry of `data.tools`
- Binaries built from one module share a version: tk and tkv move together
- `p3bot`, `quickstart`, `list`, `get`, `env`, and `doctor` change nothing but caches. Run them freely
- Never infer a tool is missing, current, or removed from a network, proxy, or timeout failure: those are exit 75 or a state of `unknown`
- `P3BOT_BIN_DIR` sets the install directory (default `~/.local/bin`). The tools need it on PATH; p3bot never edits shell startup files
- Installed copies of this skill are snapshots. After `p3bot update`, rerun `p3bot skill install`

## Commands

```
p3bot                                                # offline summary: version, tools installed, problems, agents
p3bot quickstart                                     # what to run next on this machine
p3bot list [--fields tool,installed,latest,state]
p3bot get <tool>                                     # versions, path, dependencies, skill, service; works before install
p3bot env                                            # directories, PATH, Go settings, detected agents
p3bot doctor                                         # read-only checks, each problem with evidence and fix

p3bot install <tool>[@version]... [--timeout 10m]
p3bot install --all
p3bot update [<tool>[@version]...] [--force] [--timeout 10m]   # no tools: every recorded tool and p3bot
p3bot uninstall <tool>... [--force]
p3bot uninstall --all                                # every tool except p3bot

p3bot skill                                          # print this skill
p3bot skill install [<agent>...] [--local]
p3bot skill list [--local]
p3bot skill uninstall [<agent>...] [--local]
```

`--force` passes a running or unknown background process, an installed agent skill on uninstall, or other recorded tools when uninstalling p3bot. It never passes a file p3bot cannot vouch for.

## Contract

- Exit: 0 ok, 1 failure, 2 usage, 3 not found, 4 permission, 5 conflict, 75 retry may help, 78 configuration or environment, 130 interrupted
- `--json`: `{"status":"ok","data":...,"warnings":[...]}` or `{"status":"error","error":{"code","message","fix","transient","valid_values","retry_after","details"},"data":...,"warnings":[...]}`. A warning is `{"code","message","fix","retry_after","details"}`. Left out when empty: `valid_values`, `retry_after`, `details`, a warning's `fix`, and an error's `data` and `warnings`. In `p3bot`, `list`, `get`, and `env` data, null means p3bot could not tell; an empty value means there is none
- install, update, uninstall data: `{"tools":[{"tool","status","version","path","error","next_commands","kept_data"}]}`. Status is `installed`, `existing`, `updated`, `unmanaged`, `removed`, `kept`, `absent`, or `failed`. Run `next_commands` as given, except a tool's `skill install`, which follows the path rule under Workflows
- With one tool named, the run fails with that tool's error. With several tools, the first rule that matches the failures decides: all transient is their shared code, else UPSTREAM_ERROR (exit 75); all one code that exits 78 is that code; all SHADOWED or NOT_ON_PATH is SHADOWED (exit 78); anything else is PARTIAL_FAILURE (exit 1). Fix each failed tool's `error`, then rerun for those tools only
- `list` states: `current`, `outdated`, `not-installed`, `unknown`, `modified`, `missing`, `invalid`, `pending`
- `skill` commands print text only; `--json` on them is INVALID_ARGUMENT

| Code | Exit | Action |
| --- | --- | --- |
| SHADOWED, NOT_ON_PATH | 78 | PATH runs another copy or none, or this p3bot is not the recorded one. Follow the fix or report it to the user; do not edit shell files |
| GO_MISSING, GO_TOO_OLD, CONFIG_INVALID | 78 | Report the fix to the user, then rerun |
| CONFLICT | 5 | A modified or foreign file, a running process, an installed skill, or a change in flight. Follow the fix; use `--force` only when the fix offers it |
| UPSTREAM_ERROR, TIMEOUT | 75 | Retry later. Nothing changed for that tool |
| PROBLEMS_FOUND | 1 | From `doctor`: apply each problem's fix, then rerun `p3bot doctor` |
| DEPENDENCY_MISSING | warning | The tool installed but needs the named program at run time. Install it per the fix or tell the user |

## Workflows

Run `<tool> skill install` and `<tool> skill uninstall` by name only when `p3bot get <tool>` shows `found` equal to `path`. Otherwise run the file at `path`: `<path> skill install` or `<path> skill uninstall`. The same rule overrides "Run next_commands as given" when a next command is a tool's `skill install`. `p3bot skill install` is always run by name.

onboard: `p3bot quickstart` -> run the commands it prints
install: `p3bot get <tool>` -> `p3bot install <tool>` -> `<tool> skill install` when `get` shows a skill
keep current: `p3bot list` -> `p3bot update` -> `p3bot skill install`
diagnose: `p3bot doctor --json` -> apply each `fix` -> `p3bot doctor`
remove: `<tool> skill uninstall` -> `p3bot uninstall <tool>`
remove all: `<tool> skill uninstall` for each tool with a skill -> `p3bot uninstall --all` -> `p3bot skill uninstall` -> `p3bot uninstall p3bot`
