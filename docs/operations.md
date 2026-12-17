# Operations

## Guided setup

Run `offload setup` in an interactive terminal or supply the destination directly with `offload setup user@host [--name lab]`. Use a dedicated SSH account and Bash. The wizard lets you keep the previous default. Supplying the destination directly makes the new server the default. The review defaults to Cancel. After approval, SSH takes over the terminal for any host key or sudo questions. Verify the SSH host key when prompted. Setup requires a systemd user session, cgroup v2 and 65536 subordinate UIDs and GIDs. It can install missing apt prerequisites with sudo, enable lingering and install digest-checked Docker tools in the account. Administrators may need to delegate cpu, memory and pids or enable rootless namespaces. Rerun after correcting prerequisites. Use `--yes` only with an already verified SSH host.

## Manual preparation

Follow [Docker's rootless installation guide](https://docs.docker.com/engine/security/rootless/) with a dedicated Linux account. Install Docker Engine, the Compose plugin, user session support, uidmap and rootless networking prerequisites as an administrator. Allocate subordinate UIDs/GIDs. Enable lingering for the chosen account if the daemon should run at boot.

In the account's own SSH session run `dockerd-rootless-setuptool.sh install`, `docker context use rootless` and `systemctl --user enable --now docker`. Check `docker info` for rootless mode, systemd, cgroup v2 and CPU, memory and pids support. Check `docker compose version` and `test -S "$XDG_RUNTIME_DIR/docker.sock"`. [Docker resource delegation](https://docs.docker.com/engine/security/rootless/tips/) explains the required systemd controllers.

The CLI uses batch-mode OpenSSH with strict host key checking. Record a verified host key first. SSH agent forwarding and forwarding rules are disabled. The destination must be a hostname, alias or SSH URI. A custom port can be configured through SSH or the URI. The server has a fixed name and supports one installation per daemon.

## Lifecycle

`server setup NAME` replaces the Compose definition under `~/offload` after confirmation. Use that directory only for this deployment. The controller reads the dedicated account's rootless Docker socket. Its bind-mounted data lives in `~/.local/share/offload`. Avoid custom home paths with commas or colons. A controller restart marks unfinished jobs failed and attempts to remove orphaned workers. Wait for running jobs before upgrading.

Set limits in `~/offload/.env` and run `docker compose up -d` from that directory. Defaults are CPUS=2, MEMORY_GIB=2, SLOTS=1, STORAGE_GIB=15, WORKSPACE_DAYS=30 and JOB_DAYS=14. Choose values within the host's available resources. Each slot can use the full per-job limit. Default timeout is 30 minutes, maximum two hours. Check `docker logs offload-server` if the daemon rejects the host.

Storage maintenance runs hourly when idle. Least recently used workspaces, job outputs and caches are eligible for removal under storage pressure. Docker images and layers are managed separately by the operator. Monitor free space. A busy worker can fill storage before the next cleanup.

Downloaded GCC toolchains and exported SDK archives appear in `offload cache list` alongside build caches. Every version shares the same storage budget and idle expiry. Reuse refreshes its age. Cleanup skips active jobs and compiler negotiations. Pruning removes downloaded toolchains too. Compilers built into worker images are unaffected.

Use `offload workspace list`, `offload workspace remove ID`, `offload cache list` and `offload cache prune`. Removal discards remote data. Preserve required outputs first. `docker compose down` stops the controller and leaves persistent files in place. Only stop after workers finish.

## Terminal and automation

The `--ui` flag overrides `OFFLOAD_UI`. Both accept `auto`, `rich` or `plain`.

| Option | Behavior |
| --- | --- |
| `--ui=auto` (default) | Use rich output when stdin, stdout and stderr are terminals. Use plain output for pipes, redirection, `TERM=dumb` and CI. |
| `--ui=rich` | Request human-readable output. Without a usable terminal, render a static summary without colors, animations or interactive forms. |
| `--ui=plain` | Preserve traditional output, including indented JSON for records and lists. Existing text confirmations still apply. |
| `--non-interactive` | Never ask for input. A missing required argument or unapproved operation fails. Use this independently of the output mode. |
| `--json` | Disable the rich interface and use the existing machine output for that command. |
| `--quiet` | Disable the rich interface and suppress execution progress. With `--json`, JSON events still take priority. |

A nonempty `NO_COLOR` disables color. Forms and live progress still use terminal controls. Use `--ui=plain` for escape-free Offload output. The client treats a nonempty `CI` other than `false` or `0` as non-interactive. `--yes` explicitly accepts permissions, including trust in project configuration. Use it only after review. Local passthrough (`--local -- COMMAND`) preserves the child process's own terminal input, output and exit behavior.

### Interactive commands

- `offload server` or `offload server default` selects a configured default. `server list` reads local configuration. Use `doctor` to verify connectivity and inspect limits.
- `offload init` offers installed extensions and an optional worker image. `init --image IMAGE` creates the file directly.
- `offload extension search` opens the catalog with one row per extension, sorted by semantic version. Press `/` to filter, then Enter to inspect an entry or select an older release. Use `extension search TEXT` for a result table or `extension install` to choose a version and review its permissions.
- Append `--help` to a command group, such as `offload server --help`, to see its supported arguments. Invalid command syntax returns exit code 2 with help on stderr. JSON mode keeps these diagnostics brief.
- `offload jobs --watch` refreshes through a new SSH request every three seconds after the last result. Use ↑ and ↓ to select, Enter to leave the monitor and follow logs, or q to close without cancelling a job.
- During execution, progress appears on stderr. Transfer bars count uncompressed bytes. Once job output starts, the client stops redrawing the line. Ctrl+C requests cancellation of a foreground submission.

### Extension storage and rollback

`offload extension search [TEXT]` and `extension install NAME` use the highest semantic version in the signed catalog, including prereleases. Use `extension search [TEXT] --all-versions` to include older entries, including in JSON output. `extension install NAME@VERSION` selects an exact release. A later `extension update NAME` checks the newest release and never automatically downgrades a catalog install.

Rich `extension list` and `extension info NAME` check for newer versions from the same catalog extension ID. A failed check displays a notice and leaves the installed information available. The HTTP check has a three-second timeout. Plain and JSON list and info queries stay local. Development links and direct packages keep their original update sources.

Replacing or removing an extension clears obsolete managed archives for that name. Offload keeps a receipt for the previous installation. `extension rollback NAME` retrieves that release again and checks its recorded SHA256 before switching. If the release is unavailable or changed, the current installation remains active. A development link points to a working directory, so restoring the link cannot recover earlier edits. Removing the extension also removes its rollback receipt.

### Editor and script contract

Run `offload --discover --json --non-interactive` from the project root for a read-only JSON inventory. Version 1 returns `commands` (argument tokens, usage, description and required parameters), `installed` names and matching `extensions` with their actions and declared inputs. Check optional `warnings` for detection failures. Use `--extension NAME` to override the selection in `offload.yaml`. Otherwise the CLI uses the same file and plugin detection as execution. Discovery never records trust, scans the upload inventory or contacts a server.

Use `--non-interactive` with `--json` or `--ui=plain` even when an editor gives the CLI a pseudo-terminal. Put Offload flags before the `--` separator.

- For execution and `logs`, `--json` writes one event per line to stdout. Read `kind` and handle `workspace`, `accepted`, `state`, `stdout`, `stderr`, `done` and optional artifact events. Stream chunks can split lines. Decode `bytes` as base64 when present. A zero `code` can be omitted. A successful `done` can precede a download failure, so check the final process exit code. The server caps combined stdout and stderr payload at 1 GiB per job; exceeding it fails the job with exit code 125.
- For `plan`, `version`, `doctor`, `jobs` and list queries, parse stdout as one complete JSON value. Setup and publishing can also print external tool output. `--json` does not convert those workflows into event streams.
- Use `--quiet --ui=plain` for separate job stdout and stderr. Existing extension diagnostic mapping still applies. Offload and SSH errors can appear on stderr. For a detached job ID alone, use `--quiet --detach` without `--json`.
- Check the process status even if no event was emitted. Invalid command arguments can return 2. Infrastructure failures return 125, timeouts 124 and cancellation 130. Worker exit codes pass through.

## Client reference

- `server list`, `server default NAME` and `server remove NAME` manage local connection settings.
- Configuration lives in `$XDG_CONFIG_HOME/offload` or `~/.config/offload`. Use `OFFLOAD_HOME` to isolate installations. Run `config show`, `config set image IMAGE` or `init --image IMAGE`. Optional `offload.yaml` accepts image, extension, inputs, exclude and `requireHostVersion`. Set `requireHostVersion: true` to forbid toolchain fallback, or use `offload build --require-host-version` for one run. Its content hash must be trusted again after changes. Command-line values take priority.
- `--server`, `--image` and `--extension` override detection. `--input name=value` is repeatable. Use `--cpus 2 --memory 2GiB --timeout 15m` within server limits. Use `--network` to allow worker egress.
- `--output path` or `--output 'pattern=dir/'` selects outputs. Patterns use doublestar syntax. A trailing destination slash preserves paths below the static source prefix. `--output-dir` sets the local destination. Changed local files require `--overwrite`. Successful jobs fetch outputs by default. `--no-fetch` leaves them on the host.
- `--json` emits JSON events for executions. Non-UTF8 chunks use base64 in `bytes`. `--quiet` suppresses progress. `--quiet --detach` returns the accepted job ID. Use `logs ID` to replay and follow. Ctrl+C cancels the submitted foreground job. Exit 125 denotes infrastructure failure, 124 a timeout and 130 cancellation. Other process exit codes are passed through.
- An interrupted upload can be resubmitted. Previously verified blobs are reused. After acceptance check `jobs` before retrying a disconnected job with side effects.
- `.gitignore` and `.offloadignore` are applied per directory with conservative exclusions. Managed input deletions propagate. Untouched generated files stay remote. Run from the checkout root and preview file selection. Changing the directory, extension ID or image selects a different workspace.

## Verify a release

Obtain `api/publisher.pub` from a trusted checkout. It is the hex-encoded raw Ed25519 public key. Download the bundle, `SHA256SUMS` and `SHA256SUMS.sig` from the same release. On Linux with OpenSSL 3 and xxd run the following in a temporary directory.

```sh
{ printf 302a300506032b6570032100; cat api/publisher.pub; } | xxd -r -p > key.der
xxd -r -p SHA256SUMS.sig > signature.bin
openssl pkeyutl -verify -pubin -inkey key.der -keyform DER -rawin \
  -in SHA256SUMS -sigfile signature.bin
sha256sum --check --ignore-missing SHA256SUMS
```

Require a successful signature and a matching verification line for your selected archive. For a release build, use `OFFLOAD_SIGNING_KEY=/private/path make release`. The signed checksums cover client and server binaries, bundles and the CycloneDX module inventory. Build the controller from the verified binary and digest-pinned base. This beta does not publish prebuilt OCI images.
