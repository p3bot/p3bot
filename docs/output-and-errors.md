# Output and errors

How p3bot builds results and errors. `internal/cli/SKILL.md` is the contract users see: the `--json` envelope, tool statuses, exit codes, and how the failures of several tools roll up. Change it with the behaviour.

## Results

- Results go to stdout. Warnings, hints, progress and `--debug` logs go to stderr. Under `--json`, warnings ride in the envelope, including those from the start-of-command check.
- A command that acts on several tools returns its failure through `fault.WithResult`, so `data` still holds every tool's result. It does not print the error itself.
- Roll up several failures with `report.Rollup`, which is `fault.Rollup` plus p3bot's one rule: failures that share an exit-78 code keep it, and failures that are all path check results are `SHADOWED`. `doctor` uses it too.
- Put a tool's next steps in its `next_commands` in `data`. The envelope's `next` is reserved for pagination cursors.
- The `skill` and `completion` commands are `p3bot.text-only`: `--json` on one is `INVALID_ARGUMENT`.

## Building errors

- Build a canonical error with `fault.CodeX.New(message, fix)` and a domain one with `codes.X.New(message, fix)`, adding `WithValidValues` or `WithCause` as needed. Never pass a code as a string literal. Any error that implements `Code() string` also counts as coded.
- Declare each domain code once, with its exit code, in `internal/codes`, which imports only clikit. `fault.MustDomain` fails at start on a canonical or invalid declaration. The package tests fail on a repeated code and on one that exits 2, because usage failures take canonical codes.
- `New` does not check that the message and fix are non-empty, so each new error path needs a test that does:
  - In `internal/cli`, decode the envelope with `requireErrorEnvelope` for a canonical code, or `requireDomainErrorEnvelope` with the code's `Exit()` for a domain code.
  - In an operational package, assert that the message and fix of `fault.Payload(err)` are non-empty.
- Wrapping a coded error with `%w` keeps its code and fix, and the added context shows in the message.
- Encode an error inside `data`, such as one tool's outcome, as the `*fault.ErrorPayload` from `fault.Payload(err)`, so it has the same shape as the envelope's error.
- `transient` is derived: true exactly when the exit code is 75. Exit 75 promises that a retry can help, so use it only for recognised network, proxy, rate-limit and timeout failures.

## The error boundary

- `app.execute` prints every error it returns exactly once and marks it printed. `main` prints only an error that reaches it unprinted, which no current path does.
- An error with no code renders as `UNKNOWN`, exit 1, with the fix `rerun with --debug for details`. A parser failure renders as `INVALID_ARGUMENT` with the fix `<command path> --help`.
- A run that a signal interrupts exits 128 plus the signal number, even when it succeeds. One that fails reports `INTERRUPTED`, followed by any failure other than the cancellation. One that succeeds keeps its normal output and prints no error. A run cancelled without a signal is rendered like any other error.
