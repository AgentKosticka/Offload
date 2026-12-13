# Operations

## Guided setup

Run `offload setup user@host [--name lab]` with a dedicated SSH account and Bash. Verify the SSH host key when prompted. Setup requires a systemd user session, cgroup v2 and 65536 subordinate UIDs and GIDs. It can install missing apt prerequisites with sudo, enable lingering and install digest-checked Docker tools in the account. Administrators may need to delegate cpu, memory and pids or enable rootless namespaces. Rerun after correcting prerequisites. Use `--yes` only with an already verified SSH host.

## Manual preparation

Follow [Docker's rootless installation guide](https://docs.docker.com/engine/security/rootless/) with a dedicated Linux account. Install Docker Engine, the Compose plugin, user session support, uidmap and rootless networking prerequisites as an administrator. Allocate subordinate UIDs/GIDs. Enable lingering for the chosen account if the daemon should run at boot.

In the account's own SSH session run `dockerd-rootless-setuptool.sh install`, `docker context use rootless` and `systemctl --user enable --now docker`. Check `docker info` for rootless mode, systemd, cgroup v2 and CPU, memory and pids support. Check `docker compose version` and `test -S "$XDG_RUNTIME_DIR/docker.sock"`. [Docker resource delegation](https://docs.docker.com/engine/security/rootless/tips/) explains the required systemd controllers.

The CLI uses batch-mode OpenSSH with strict host key checking. Record a verified host key first. SSH agent forwarding and forwarding rules are disabled. The destination must be a hostname, alias or SSH URI. A custom port can be configured through SSH or the URI. The server has a fixed name and supports one installation per daemon.

## Lifecycle

`server setup NAME` replaces the Compose definition under `~/offload` after confirmation. Use that directory only for this deployment. The controller reads the dedicated account's rootless Docker socket. Its bind-mounted data lives in `~/.local/share/offload`. Avoid custom home paths with commas or colons. A controller restart marks unfinished jobs failed and attempts to remove orphaned workers. Wait for running jobs before upgrading.

Set limits in `~/offload/.env` and run `docker compose up -d` from that directory. Defaults are CPUS=2, MEMORY_GIB=2, SLOTS=1, STORAGE_GIB=15, WORKSPACE_DAYS=30 and JOB_DAYS=14. Choose values within the host's available resources. Each slot can use the full per-job limit. Default timeout is 30 minutes, maximum two hours. Check `docker logs offload-server` if the daemon rejects the host.

Storage maintenance runs hourly when idle. Least recently used workspaces, job outputs and caches are eligible for removal under storage pressure. Docker images and layers are managed separately by the operator. Monitor free space. A busy worker can fill storage before the next cleanup.

Use `offload workspace list`, `offload workspace remove ID`, `offload cache list` and `offload cache prune`. Removal discards remote data. Preserve required outputs first. `docker compose down` stops the controller and leaves persistent files in place. Only stop after workers finish.

## Client reference

- `server list`, `server default NAME` and `server remove NAME` manage local connection settings.
- Configuration lives in `$XDG_CONFIG_HOME/offload` or `~/.config/offload`. Use `OFFLOAD_HOME` to isolate installations. Run `config show`, `config set image IMAGE` or `init --image IMAGE`. Optional `offload.yaml` accepts image, extension, inputs and exclude. Its content hash must be trusted again after changes. Command-line values take priority.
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
