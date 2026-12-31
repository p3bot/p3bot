# p3bot

Guidance for AI agents working in this repository. `p3bot` is the first p3bot tool a user installs, and the one that manages the rest. It installs, updates, uninstalls, lists, and diagnoses the tools in the [p3bot](https://github.com/p3bot) organisation and their dependencies, for people and for the AI agents working on their behalf.

## Status

Commands that exist:

| Command | Behaviour |
| --- | --- |
| `p3bot` | Offline summary: version, `Tools: <n> of <m> installed`, `Problems: <n> (p3bot doctor)` from doctor's local checks (`unknown` when one could not run), and the sorted catalog ids of agents on `PATH`. Runs no `go`, no tool, and no network. Resolves configuration first, so a broken config exits 78. Help is `--help` |
| `p3bot --version` | Version from build info through `clikit/version`, `dev` when none is recorded; p3bot has no ldflags variable |
| `p3bot completion bash\|zsh\|fish` | Completion script on stdout. Ignores configuration |
| `p3bot install <tool>[@version]...\|--all [--timeout 10m]` | Installs tools as transactions, records each binary, and checks each against `PATH`. A recorded intact tool is `existing` offline. Claims the running p3bot when the bootstrap `go install` put it in the bin dir |
| `p3bot uninstall <tool>...\|--all [--force]` | Alias `remove`. Settles a change in flight, then removes each binary whose hash matches its record, and its record. Refuses an installed skill or running background process unless `--force`, and never removes an unrecorded or changed file. `--all` keeps p3bot; `uninstall p3bot` refuses while other tools are recorded. Tool data is kept and named |
| `p3bot update [tool[@version]...] [--force] [--timeout 10m]` | No names means every recorded tool and p3bot. Moves every recorded binary of a module in one transaction, restores a missing one, never downgrades without a pin, and never touches a changed file. Probes a background process from the recorded manifest first; running is `CONFLICT` unless `--force`. Updates p3bot first and, when it moved to a newer version, execs it by absolute path with the user's arguments plus the hidden `--handoff` flag carrying p3bot's result and the warnings its update raised (format 1 in `internal/update`, read by every later p3bot), so the run prints one report. p3bot with no record is `unmanaged` |
| `p3bot list [--fields tool,installed,latest,state]` | Alias `ls`. One row per index binary with state `current`, `outdated`, `not-installed`, `unknown`, `modified`, `missing`, `invalid`, or `pending` (`internal/inventory`). Only an intact recorded binary consults the latest version, through the cache with a short lookup timeout; a failed lookup is `unknown` with a warning. `invalid` and `pending` rows warn. No state it finds is a failure |
| `p3bot get <tool>` | Alias `view`. One tool in depth: record fields, latest, path and what `PATH` runs, siblings, dependencies with their state, skill and service declarations, and the live answers from `internal/probe` for a recorded tool. A tool with no record reads the latest manifest. What cannot be told is null in JSON and `unknown` in text, with a warning, exit 0. An unknown tool is `NOT_FOUND` |
| `p3bot doctor` | Read-only checks from `internal/doctor`: go, bin-dir, shadowing, drift, outside-bin-dir, pending, records, staging, dependencies, homebrew, skills, services, proxy. Each problem has a code, problem, evidence, and fix; each check that could not run carries its coded error. Any problem is `PROBLEMS_FOUND` (exit 1); with none, the could-not-checks roll up through `report.Rollup`, so an unreachable proxy alone exits 75. Runs a recorded binary only after its hash matches, never a name on `PATH`, and never `brew`. A Homebrew copy is one with a `Cellar` component after resolving symlinks |
| `p3bot env` | Directories, version cache TTL, `PATH` order, the `go` on `PATH` and `go env` values, and agents whose binaries are on `PATH` with their global skills roots. Facts only; Go or skills roots it cannot read are null with a warning, exit 0 |
| `p3bot quickstart` | Onboarding prompt on stdout (`internal/quickstart`): agents on `PATH`, intact recorded binaries, missing dependencies of those, binaries needing attention (missing, modified, pending, invalid, unreadable) with `p3bot doctor` and no command that runs them, unrecorded tools with `p3bot get` and `p3bot install`, and each intact binary's skill install when its recorded manifest declares one (`probe.Command`). Judges from record and hash only: no network, no `go`, no tool. An unreadable home warns `HOME_UNKNOWN`, exit 0. `--json` data is `{"prompt"}` |
| `p3bot skill` | Alias `skills`. Prints the embedded `internal/cli/SKILL.md`, ignoring configuration |
| `p3bot skill install\|list\|uninstall [agents...] [--local]` | Thin calls into `x/skill`: install prints each written path, list prints `<path>\t<agents>` (nothing installed is a stderr hint, exit 0), uninstall prints `<outcome>\t<dir>[\t<reason>]`. Install and uninstall are mutating, list read-only. `TestSkillCatalogueMatchesTree` keeps the skill's Commands block in step with the Cobra tree |

The accepted design is `p3bot-x6fh` in the tk board (`tk design get p3bot-x6fh`).

Every command that resolves configuration runs the start-of-command path check for p3bot itself and declares in its `p3bot.access` annotation whether it is `read-only` or `mutating`; `TestCommandsDeclareAccess` fails on one that does not. A read-only command warns when a p3bot other than the recorded one runs, the record is invalid, or it holds only an unfinished first install; a mutating command refuses, except that installing p3bot settles an unfinished first install. `completion`, `p3bot skill` with no subcommand, help, and `--version` skip the check and configuration; the `skip-config` annotation covers its own command only. The skill and completion commands are `text-only`: `--json` on one is `INVALID_ARGUMENT`.

Settled decisions:

- Each tool's data (packages, platforms, dependencies, skill, service, data paths) lives in a `p3bot.cue` manifest at the root of that tool's repository, read per version through the Go module proxy
- p3bot does not install through Homebrew and publishes no formulae. `doctor` reports leftover Homebrew copies, and retiring the tap belongs to `p3bot-dw7j`

Output is read by AI agents as well as people. Keep it plain, stable, and parseable.

## Managed tools

The embedded index in `internal/index` names each managed binary and its module. Package paths are not fixed here; they come from each version's manifest. Change this table, and the tool names in the description of `internal/cli/SKILL.md`, in the same edit as the index. `TestAgentsTableMatchesIndex` and `TestSkillDescriptionNamesTools` fail when they differ.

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

`p3bot/library` is a CUE module library consumed by `start` through the CUE Central Registry. It is not a binary.

## Stack and layout

| Concern | Choice | Notes |
| --- | --- | --- |
| Module path | `github.com/p3bot/p3bot` | |
| Language | Go | Pure Go, no cgo. Build and test with `CGO_ENABLED=0` |
| Go version | The `go` line in `go.mod` (1.27.1) | The version the tool repositories are aligning on |
| CLI framework | Cobra | Consistent with the other p3bot CLIs |
| Platforms | Linux and macOS, amd64 and arm64 | Windows is a non-goal |
| License | MPL-2.0 | |

Dependencies are limited to `github.com/p3bot/x`, `cobra`, `cuelang.org/go`, and `golang.org/x/mod`. `golang.org/x/term` and `fatih/color` arrive through x's clikit packages, and `goccy/go-yaml` through x's `skill` package. Agent detection and skill roots come from x's `skill` and `skill/catalog`, never agentdex. Add each in the change that first uses it. `spf13/pflag` is Cobra's flag library, not a separate dependency, and may be imported directly.

Layout:

| Path | Holds |
| --- | --- |
| `p3bot.cue` | p3bot's own manifest, which `p3bot install p3bot` reads from the published version. `TestOwnManifest` validates it |
| `cmd/p3bot/main.go` | Entry point, the three-line `main` from the x README: `interrupt.Run(cli.Execute)`, then `output.New(os.Stdout, os.Stderr, mode.Modes{}).Err`, then `os.Exit(fault.ExitCode(err))` |
| `internal/cli` | Cobra tree, global flags, mode detection, and the error boundary. One app, tree, and `output.Output` per run, no package-level flag state. Embeds p3bot's agent skill, `SKILL.md`, which must change with the commands it lists |
| `internal/codes` | p3bot's domain error codes, each declared once with its exit code. Imports only clikit |
| `internal/config` | Bin dir and `config.cue` loading; tiers come from `clikit/xdg` |
| `internal/index` | Embedded index of managed binaries and modules |
| `internal/manifest` | The `p3bot.cue` schema (`schema.cue`, usable with `cue vet`) and manifest validation |
| `internal/gotool` | Runs `go` with the caller's environment and classifies its failures; `gotooltest` is the fake `go` for tests |
| `internal/resolve` | A module at a version: resolved version, manifest, and `go.mod` requirement |
| `internal/latest` | Latest-version lookups and their cache in the cache tier |
| `internal/cueerr` | One-line rendering of CUE errors, shared by config and manifest |
| `internal/binfo` | A binary's Go build info, the only evidence of what it is; `binfotest` writes minimal ELF files with chosen build info |
| `internal/record` | Ownership records in the state tier, the state lock, and each binary's state on disk (`Inspect`), read a module at a time with the rules that block a whole module (`InspectModule`) |
| `internal/txn` | The transaction: staging, build, verification, commit with undo, settling a pending change, the staging sweep and the leftovers it would remove (`LeftoverStaging`), and the bootstrap claim |
| `internal/request` | Named tools as `tool[@version]`, validated against the index, and grouped by module with one pin each. Shared by install and update |
| `internal/install` | The install command's logic: the per-module state table, sibling version rules, the bootstrap claim, and hints |
| `internal/update` | The update command's logic: the version decision, module-wide moves with the hash, declaration, and service guards, restoring missing binaries, and the self-update hand-off and its payload format |
| `internal/uninstall` | The uninstall command's logic: the per-binary state table, the skill, service, and p3bot guards, and removal under the state lock |
| `internal/probe` | Asks a recorded binary, after checking its hash, whether its skill is installed (`skill list`), what skill it installs (`skill`), and whether its background process runs (the manifest's probe); answers yes, no, cannot tell, missing, or modified. Renders the recorded command named in a fix (`Command`). Shared by uninstall, update, get, and doctor |
| `internal/inventory` | What p3bot knows without changing anything: each binary's list state from its record, file hash, and latest version (`Lister`; with no `Latest`, an intact binary stays `intact`), and one tool in depth for `get` (`Describer`) |
| `internal/doctor` | Doctor's checks and the run's exit decision (`Report.Err`), the local checks alone for bare `p3bot` (`Summary`), and the finding model: problem, evidence, fix, or could-not-check |
| `internal/envinfo` | The environment's facts for `env`: directories, `PATH`, `go env` values, and detected agents |
| `internal/quickstart` | The onboarding prompt for `quickstart`, from records, files, `PATH`, and agent detection only |
| `internal/busy` | Retries starting a just-written binary the kernel refuses with ETXTBSY. Shared by probe and the self-update exec |
| `internal/report` | Per-tool outcomes for commands that act on several tools, rolled up into the run's error by `Rollup`, `fault.Rollup` with p3bot's one rule (a shared exit-78 code, and SHADOWED over path check results), which doctor shares |
| `internal/pathcheck` | What `PATH` runs for a tool, compared with the recorded file |
| `internal/deps` | Runtime dependency detection: each dependency's state (`Check`), and warnings for the missing ones (`Missing`) |
| `internal/datadir` | Where a tool keeps its data here: the manifest's XDG tiers and extra paths resolved with `clikit/xdg`, and which of them exist. Shared by uninstall and get |
| `internal/shellquote` | Shell quoting for commands printed in fixes |

The clikit packages of the shared module `github.com/p3bot/x` own exit codes, error and warning payloads, the canonical code table, output and the envelope, runtime modes and colour, signal exit codes, the duration grammar, version, XDG directories, atomic writes, and file locks. p3bot keeps no copy of any of them; a gap in clikit is fixed in `x` and released with a new x tag.

Keep the operational logic out of `internal/cli`. Operational packages import no Cobra, read the environment only through values passed in, and return coded errors; `internal/cli` renders them unchanged. A user interface beyond the CLI (a local web page served on `127.0.0.1`, or a desktop UI) may be added later and must reuse the same packages. A GUI toolkit that needs cgo is out.

The Go CLI design guide (`start get contexts:golang/design/cli`) is advisory. Adopt its repo-shape conventions. Decisions recorded in this file override it. Where p3bot departs from it: the error contract lives in `clikit/fault`, not `internal/cli`; there is no `--config` flag, system config, profiles, jobs, API client, or pagination; p3bot never prompts.

## Output and errors

- Results go to stdout. Warnings, hints, progress, and `--debug` logs go to stderr
- Global flags: `--json`, `--quiet`, `--no-input`, `--color auto|always|never`, `--verbose`, `--debug`
- `--json` puts one envelope on stdout: `{"status":"ok","data":...,"warnings":[...]}` or `{"status":"error","error":{"code","message","fix","transient","valid_values","retry_after","details"},"data":...,"warnings":[...]}`. Optional fields are left out when empty: `valid_values`, `retry_after`, `details`, a warning's `fix`, and an error's `data` and `warnings`. Warnings ride in `warnings`, including those from the start-of-command check. A command that acts on several tools returns its failure through `fault.WithResult`, so `data` holds every tool's result as `{"tools":[{"tool","status","version","path","error","next_commands","kept_data"}]}`; it never calls `Output` itself. Statuses are `installed`, `existing`, `updated`, `unmanaged`, `removed`, `kept`, `absent`, and `failed`, and `kept_data` lists the data paths on disk that an uninstall left in place. The read-only `list`, `get`, `env`, and bare `p3bot` report what they find as `data`: a tool's state, an unreachable proxy, a missing `go`, or an unreadable record is a warning at most, never a failure. Bad arguments and configuration fail as in any command. In their JSON, null means p3bot could not tell, and an empty value means there is none. Next steps for a tool ride in a per-tool `next_commands` list in `data`, because the envelope's `next` is reserved for pagination cursors
- p3bot never prompts. Missing input is `INPUT_REQUIRED` (exit 2) with `valid_values`
- A coded error is a clikit `*fault.Error` or any error implementing `Code() string`. Build a canonical one with `fault.CodeX.New(message, fix)` and a domain one with `codes.X.New(message, fix)`, adding `WithValidValues` or `WithCause` as needed. Never pass a code string literal
- Every error p3bot builds carries a non-empty message and fix. `New` does not check this. Give each new error path a test that fails on an empty message or fix: in `internal/cli`, decode the envelope with `requireErrorEnvelope` for a canonical code, or `requireDomainErrorEnvelope` with the domain code's `Exit()` for a domain code; in an operational package, assert that the message and fix of `fault.Payload(err)` are non-empty. Wrapping a coded error with `%w` keeps its code and fix, and the added context shows in the rendered message
- Canonical codes take their exit from clikit's table. Domain codes and their exits are declared once in `internal/codes` with `fault.MustDomain`, which fails at start on a canonical or invalid declaration; the package tests fail on a code declared twice and on a domain code that exits 2. `transient` is derived from the exit: true exactly when it is 75
- An error carried inside `data`, such as a per-tool outcome, is encoded as `*fault.ErrorPayload` from `fault.Payload(err)`, so it has the same shape and derived `transient` as the envelope's error
- An error with no code renders as `UNKNOWN`, exit 1, with fix `rerun with --debug for details`. A parser failure renders as `INVALID_ARGUMENT` with fix `<command path> --help`. Exit 75 is a promise that retrying can help; use it only for recognised network, proxy, rate-limit, and timeout failures
- The error boundary (`app.execute`) prints every error it returns exactly once and marks it printed. `main` prints only an error that reaches it unprinted, which no current path does
- A run that a signal interrupts exits 128+signum (Ctrl-C is 130), even when it succeeds. One that fails reports `INTERRUPTED`, with any failure other than the cancellation after the interrupt text. One that succeeds keeps its normal output and prints no error. A run cancelled without a signal is rendered like any other error

Exit codes: 0 ok, 1 failure, 2 usage, 3 not found, 4 permission, 5 conflict, 75 transient, 78 configuration.

## Directories and configuration

| Location | Linux default | macOS default | Holds |
| --- | --- | --- | --- |
| Bin dir | `~/.local/bin` | `~/.local/bin` | Installed binaries |
| Config tier | `~/.config/p3bot` | `~/Library/Application Support/p3bot/config` | `config.cue` |
| Data tier | `~/.local/share/p3bot` | `~/Library/Application Support/p3bot/data` | Reserved for a later binary store. Resolved, nothing written |
| State tier | `~/.local/state/p3bot` | `~/Library/Application Support/p3bot/state` | Ownership records and the lock file. Never synced |
| Cache tier | `~/.cache/p3bot` | `~/Library/Caches/p3bot` | Latest-version lookups |

- An absolute `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME`, or `XDG_CACHE_HOME` replaces the base on both platforms. Relative values are ignored
- Bin dir precedence: `P3BOT_BIN_DIR`, then `bin_dir` in `config.cue`, then `~/.local/bin`. An empty `P3BOT_BIN_DIR` counts as unset. A value must be absolute or start with `~/`; anything else is `CONFIG_INVALID` naming the value and its source
- `config.cue` holds only `bin_dir` and `version_cache_ttl` (duration grammar, default `1h`). Unknown fields, bad values, and an unreadable file are `CONFIG_INVALID` (exit 78), with every problem reported at once. A missing file is not an error
- `P3BOT_DEBUG` turns on `--debug` and `P3BOT_NO_INPUT` turns on `--no-input`. Each accepts 1, 0, true, false, yes, or no; any other value is `CONFIG_INVALID` for every command that resolves configuration
- There is no `--config` flag and no other p3bot environment variable
- Every file write another process may read (ownership records, the version cache) goes through `clikit/atomicfile`, and directories are created with `xdg.Ensure`
- The state lock is taken through x's clikit file lock package. p3bot calls no `flock` and imports no locking library

## Checks

| Check | Command |
| --- | --- |
| Build | `CGO_ENABLED=0 go build ./...` |
| Test | `CGO_ENABLED=0 go test ./...` |
| Format | `gofmt -l .` prints nothing |
| Vet | `go vet ./...` |
| Lint | `golangci-lint run` (`.golangci.yml`, schema v2) |

`go test -race` needs cgo and is not a project check.

Tests must not touch the real machine. Isolate `$HOME`, XDG directories, and install targets under `t.TempDir()`, and never reach the network in unit tests. `internal/cli` tests drive `app.execute` with an injected `system` (writers, environment, version), so they can run in parallel.

## Conventions

- Commit messages use Scoped Commits (`<scope>: <description>`), with no `Co-Authored-By` trailers
- Do not commit, push, tag, or release without an explicit request
- Agent-facing markdown uses no bold, italic, emojis, horizontal rules, HTML comments, task lists, or headings deeper than `###`
- This repository is cloned into the org workspace at `p3bot/` and is listed in the workspace `scripts/clone-refresh`, `scripts/pull-push`, and `scripts/go-install`
