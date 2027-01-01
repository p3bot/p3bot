# p3bot

Go CLI that installs, updates, uninstalls, lists and diagnoses the tools of the [p3bot](https://github.com/p3bot) organisation and their dependencies. It is the first p3bot tool a user installs. People and AI agents both run it, and agents parse its output.

## Layout

- `cmd/p3bot/`: entry point
- `internal/cli/`: Cobra tree, global flags, the error boundary, and `SKILL.md`, p3bot's embedded agent skill
- `internal/`: one package per command's logic (`inventory` serves `list` and `get`), and the packages they share
- `p3bot.cue`: p3bot's own manifest, which `p3bot install p3bot` reads from the published version

`go list -f '{{.ImportPath}}: {{.Doc}}' ./...` prints what each package is for. Run it before writing a helper, because one may exist.

## Commands

```bash
CGO_ENABLED=0 go build ./...
CGO_ENABLED=0 go test ./...
gofmt -l .
go vet ./...
golangci-lint run
```

`go test -race` needs cgo and is not a project check. Two tests in `internal/txn` fail when run as root. The version comes from Go's build info, so there is no version ldflag.

Warning: p3bot changes the binaries of whoever runs it. To try `install`, `update`, `uninstall` or `skill install`, set `HOME` to a temporary directory and unset `P3BOT_BIN_DIR` and the `XDG_*_HOME` variables.

## Managed tools

The index in `internal/index` names each managed binary and its module. Package paths come from each version's manifest instead.

| Tool | Module |
| --- | --- |
| start | `github.com/p3bot/start` |
| tk | `github.com/p3bot/tk` |
| tkv | `github.com/p3bot/tk` |
| kagi | `github.com/p3bot/kagi` |
| snag | `github.com/p3bot/snag` |
| webctl | `github.com/p3bot/webctl` |
| hotseat | `github.com/p3bot/hotseat` |
| kb | `github.com/p3bot/kb` |
| p3bot | `github.com/p3bot/p3bot` |

## Changes that go together

- Index: update the table above and the tool names in the description of `internal/cli/SKILL.md`. Tests compare both.
- Command or flag: update its help and the Commands block of `internal/cli/SKILL.md`. `TestSkillCatalogueMatchesTree` catches a missing command, but not a missing flag.
- New command: set its `p3bot.access` annotation to `read-only` or `mutating`, which decides whether a stray copy of p3bot may run it. Only a command that must work with a broken configuration takes `p3bot.skip-config` instead, and that covers the command itself, not its subcommands.
- Output shape, error codes or exit codes: update the Contract section of `internal/cli/SKILL.md`.

## Rules

Settled decisions:

- p3bot does not install through Homebrew and publishes no formulae. `doctor` only reports leftover Homebrew copies. Retiring the tap is ticket `p3bot-dw7j`.
- Each tool's packages, platforms, dependencies, skill, service and data paths live in a `p3bot.cue` at the root of that tool's repository, read per version through the Go module proxy. Do not add them to p3bot.
- p3bot never prompts. Missing input is `INPUT_REQUIRED` with `valid_values`.
- There is no `--config` flag, system config, profiles, jobs, API client or pagination.
- Never replace, remove or run a managed tool's file unless p3bot's record names it and its hash matches, even with `--force`. A name on `PATH` is no evidence.

Code:

- Pure Go for Linux and macOS on amd64 and arm64. No cgo, including in any GUI toolkit. Windows is a non-goal.
- Keep operational logic out of `internal/cli`. Operational packages import no Cobra, read the environment only through values passed in, and return coded errors, which `internal/cli` renders unchanged. A later web or desktop UI must be able to reuse them.
- Build one app and command tree per run, with no package-level flag state.
- Direct dependencies are limited to `github.com/p3bot/x`, `cobra` (with its `pflag`), `cuelang.org/go` and `golang.org/x/mod`.
- `github.com/p3bot/x/clikit` owns exit codes, error payloads, output, modes, signals, durations, version, XDG directories, atomic writes and file locks. Keep no copy here; fix a gap in `x` and release it. Agent detection and skills roots come from x's `skill` packages, never agentdex.
- Every error p3bot builds has a code, a message and a fix, and a test that fails when the message or fix is empty.

Tests must not touch the real machine or the network. Keep `HOME`, the XDG directories and install targets under `t.TempDir()`, and use the fake `go` in `internal/gotool/gotooltest`. `internal/cli` tests drive `app.execute` with an injected `system`, so they can run in parallel.

## Conventions

- Scoped Commits: `<scope>: <description>`, for example `cli: group help commands into sections`. No `Co-Authored-By` trailers.
- Do not commit, push, tag or release without an explicit request.
- Agent-facing markdown, including this file, `docs/` and `SKILL.md`, uses no bold, italic, emojis, horizontal rules, HTML comments, task lists, or headings deeper than `###`.

## Further reading

- `docs/ownership-and-transactions.md`: before changing install, update, uninstall, self-update, records, or the check p3bot runs on itself at the start of a command.
- `docs/diagnosis.md`: before changing `doctor`, `list`, `get`, `env`, `quickstart`, bare `p3bot`, or how p3bot asks a tool about itself.
- `docs/output-and-errors.md`: before adding an error, or changing output, `--json` or exit codes.
- `docs/configuration.md`: before changing directories, `config.cue` or environment variables.
- `tk design get p3bot-x6fh` prints the path of p3bot's design, for the reasons behind decisions. Where it differs from the code or `docs/`, they are newer.
- `start get contexts:golang/design/cli` prints the p3bot Go CLI design guide. Use its repository conventions; decisions here and in `docs/` override the rest.
