# Directories and configuration

`p3bot --help` covers the settings users change, and `p3bot env` prints the directories in use. `internal/config` resolves them, with the tiers from `clikit/xdg`.

| Location | Linux default | macOS default | Holds |
| --- | --- | --- | --- |
| Bin dir | `~/.local/bin` | `~/.local/bin` | Installed binaries |
| Config tier | `~/.config/p3bot` | `~/Library/Application Support/p3bot/config` | `config.cue` |
| Data tier | `~/.local/share/p3bot` | `~/Library/Application Support/p3bot/data` | Nothing yet; reserved for a later binary store |
| State tier | `~/.local/state/p3bot` | `~/Library/Application Support/p3bot/state` | Ownership records and the lock file. Never synced |
| Cache tier | `~/.cache/p3bot` | `~/Library/Caches/p3bot` | Latest-version lookups |

- An absolute `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME` or `XDG_CACHE_HOME` replaces that tier's base on both platforms. A relative value is ignored.
- The bin dir is `P3BOT_BIN_DIR`, then `bin_dir` in `config.cue`, then the default. An empty `P3BOT_BIN_DIR` counts as unset. A value must be absolute or start with `~/`; anything else is `CONFIG_INVALID`, naming the value and its source.
- `config.cue` holds only `bin_dir` and `version_cache_ttl`, a clikit duration that defaults to `1h`. A missing file is not an error. An unknown field, a bad value or an unreadable file is `CONFIG_INVALID` (exit 78).
- One error reports every problem found, but a file that fails its schema is not checked further, so a bad `bin_dir` beside an unknown field shows only on the next run.
- p3bot has no environment variables of its own beyond `P3BOT_BIN_DIR`, `P3BOT_DEBUG` and `P3BOT_NO_INPUT`. A malformed value of the last two is `CONFIG_INVALID` for every command that resolves configuration.
