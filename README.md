# Offload

[![Release](https://img.shields.io/github/v/release/AgentKosticka/Offload?include_prereleases)](https://github.com/AgentKosticka/Offload/releases) [![CI](https://github.com/AgentKosticka/Offload/actions/workflows/check.yml/badge.svg)](https://github.com/AgentKosticka/Offload/actions/workflows/check.yml) [![License](https://img.shields.io/github/license/AgentKosticka/Offload)](LICENSE)

Run builds, tests and other commands on a remote Linux machine without moving your development environment there.

Offload sends your project files over SSH, runs the command in a Docker container and brings back the files you ask for. Unchanged inputs, build caches and intermediate files stay on the server between runs.

```sh
offload --image python:3.13 --output report.csv -- python analysis.py
```

You can run arbitrary commands in a Docker image or install an extension that knows how to build and test your project.

[Quick start](#quick-start) · [Manual installation](#manual-installation) · [Usage](#usage) · [Extensions](#extensions) · [Contributing](#contributing)

## Quick start

Offload is in public beta. Both the client and server support Linux (amd64 and arm64). Your server needs a non-root account, SSH key access, systemd and cgroup v2. The client needs Bash, OpenSSH, curl, OpenSSL 3 and standard Linux utilities. Docker is only needed on the server.

### 1. Install and set up

From your **local machine**, connect to your server once to verify its SSH host key and make sure key-based login works:

```sh
ssh user@host
exit
```

Then run the [installer](install.sh), replacing `user@host` with your SSH destination:

```sh
curl -fsSL https://raw.githubusercontent.com/AgentKosticka/Offload/main/install.sh | bash -s -- user@host
```

The installer verifies the signed release and installs the CLI and server binaries in `~/.local/bin`. Guided setup checks the remote host, installs missing rootless Docker tools where needed, deploys Offload and makes that server the default. It may ask for sudo on the server to install apt prerequisites or enable lingering. An administrator may need to allocate subordinate UIDs/GIDs or delegate cgroup controllers; see [server requirements](docs/operations.md#guided-setup).

If `offload` is not found, add `~/.local/bin` to your PATH (and your shell's startup file):

```sh
export PATH="$HOME/.local/bin:$PATH"
```

To install the client now and configure a server later, omit `user@host` from the installer command, then run `offload setup user@host --name lab` when ready.

### 2. Run your first command

```sh
offload doctor

mkdir greeting && cd greeting
printf 'hello from offload\n' > message.txt
offload --image debian:bookworm-slim --output result.txt -- cp message.txt result.txt
cat result.txt
```

`cp` runs on the server. `result.txt` is downloaded to your local directory. Run it again and Offload reuses the content it already has.

## Manual installation

Use these steps if you prefer to download and verify releases yourself, or if you manage Docker on the server separately.

### 1. Install the client

Download the bundle for your **client's** architecture from [v1.0.0-beta.2](https://github.com/AgentKosticka/Offload/releases/tag/v1.0.0-beta.2): `offload-amd64.tar.gz` (x86-64) or `offload-arm64.tar.gz` (ARM64). Both bundles include the server binaries for both architectures.

Download `SHA256SUMS` and `SHA256SUMS.sig` from the same release. Verify them before extracting the archive, following [Verify a release](docs/operations.md#verify-a-release). The verification key is in [api/publisher.pub](api/publisher.pub); obtain it from a trusted checkout.

In the directory containing the verified archive:

```sh
# Use arm64 instead on an ARM64 client.
tar -xzf offload-amd64.tar.gz
mkdir -p ~/.local/bin
install -m 755 offload offloadd-linux-amd64 offloadd-linux-arm64 ~/.local/bin/
export PATH="$HOME/.local/bin:$PATH"
offload version
```

Keep the server binaries alongside the CLI. Setup uses the one matching your server's CPU.

### 2. Prepare the server

Use a dedicated non-root Linux account with Bash, a systemd user session, cgroup v2 and at least 65536 subordinate UIDs and GIDs. Install rootless Docker Engine, Compose and Buildx using the [Docker rootless installation guide](https://docs.docker.com/engine/security/rootless/) and your distribution's package instructions. You may need an administrator to install `uidmap`, enable lingering and delegate the `cpu`, `memory` and `pids` controllers.

In an SSH session as the server account, once the Docker prerequisites are installed:

```sh
dockerd-rootless-setuptool.sh install
docker context use rootless
systemctl --user enable --now docker
docker info
docker compose version
docker buildx version
test -S "$XDG_RUNTIME_DIR/docker.sock"
```

Skip the first command if rootless Docker is already installed. Check that `docker info` reports rootless mode, systemd and cgroup v2. See [manual server preparation](docs/operations.md#manual-preparation) if a check fails.

### 3. Deploy and connect

Back on the **client**, register the SSH destination and deploy the server to the prepared Docker host:

```sh
offload server add lab user@host
offload server setup lab
offload server default lab
offload doctor
```

`server setup` builds the controller image from the bundled server binary and starts it using Compose in `~/offload`. No public HTTP port or prebuilt controller image is required.

<details>
<summary>Deploy the server yourself with Docker Compose</summary>

For a fresh deployment, you can also skip `offload server setup` and build the controller yourself. On the client, get the deployment files from the same release as your verified binaries:

```sh
git clone --branch v1.0.0-beta.2 --depth 1 https://github.com/AgentKosticka/Offload.git
ssh user@host 'umask 077; mkdir -p ~/offload ~/.local/share/offload; uname -m'
scp Offload/deploy/docker/{Dockerfile,compose.yaml} user@host:offload/
# For an aarch64 server, use offloadd-linux-arm64 instead.
scp ~/.local/bin/offloadd-linux-amd64 user@host:offload/offloadd
ssh user@host
```

On the server:

```sh
unset DOCKER_CONTEXT
export DOCKER_HOST="unix://$XDG_RUNTIME_DIR/docker.sock"
cd ~/offload
docker build -t offload-server:local .
docker compose up -d
docker logs offload-server
exit
```

On the client:

```sh
offload server add lab user@host
offload server default lab
offload doctor
```

</details>

Server limits can be changed in `~/offload/.env`. The defaults are 2 CPUs, 2 GiB of RAM, one concurrent job and a 15 GiB storage cleanup budget. See the [operations guide](docs/operations.md#lifecycle) for configuration, upgrades and cleanup.

## Usage

Run Offload from the root of your project.

```sh
# Preview the files and execution plan before sending anything.
offload plan --image python:3.13 -- python analysis.py

# Run remotely and download a specific output.
offload --image python:3.13 --output report.csv -- python analysis.py

# Allow network access for dependency installation.
offload --network --image node:24 -- npm ci

# Download build artifacts into a local directory.
offload --image node:24 --output 'build/**=dist/' -- npm run build
```

Offload respects `.gitignore` and `.offloadignore`. Review the plan before sending a new project, especially if it contains credentials or private files. Workers have no network access by default; use `--network` or a trusted network-enabled extension when needed.

### Background jobs

```sh
offload --detach --image debian:bookworm-slim -- sleep 30
offload jobs
offload logs JOB_ID
offload cancel JOB_ID
offload fetch JOB_ID --output-dir downloads
```

Offload does not silently fall back to local execution if the connection fails. Check `offload jobs` before retrying a disconnected job. Use `offload --local -- COMMAND` only when you want to run the command locally.

For more options, see `offload --help` and the [client reference](docs/operations.md#client-reference).

## Extensions

Extensions provide project detection, toolchains and actions such as `build` and `test`. They are maintained independently of Offload itself.

| Extension | Projects |
| --- | --- |
| [cmake](https://github.com/AgentKosticka/offload-cmake) | C/C++ projects using CMake |
| [frc](https://github.com/AgentKosticka/offload-frc) | FRC projects using WPILib |

```sh
offload extension search
offload extension install cmake

# From a CMake project root:
offload plan build
offload build
offload test
```

The bundled examples use extensions with pinned images for amd64 servers. You can also install extensions directly from GitHub, a URL or a local package:

```sh
offload extension install github:OWNER/REPOSITORY
offload extension install https://example.org/extension.offload
offload extension install ./extension.offload
```

Packages from the [official catalog](https://github.com/AgentKosticka/offload-index) are checked against signed metadata. Direct installations show a checksum for manual verification. Review the source and requested permissions before installing any extension.

To add support for another language or framework, see [Writing an extension](docs/extensions.md).

## Contributing

Bug reports, fixes, documentation and new extensions are welcome. For larger changes, [open an issue](https://github.com/AgentKosticka/Offload/issues/new) first so the approach can be discussed before you start.

To work on the core, fork the repository and clone your fork. You'll need Linux, Git, Go 1.26.12 or newer and GNU Make (and a C compiler for race tests).

```sh
git clone https://github.com/YOUR_USERNAME/Offload.git
cd Offload
git switch -c my-change
make check
make build
bash tests/cli.sh bin/offload
```

The binaries are built into `bin/`. For integration tests against an isolated, configured Offload server, run `bash tests/remote.sh bin/offload`. Rust SDK changes can be tested with `cargo test --locked --manifest-path sdk/rust/Cargo.toml`.

Include regression tests and update documentation for changes to public interfaces. Use Conventional Commits and open a pull request against `main`. New framework support generally belongs in an independent extension rather than the core.

Read [CONTRIBUTING.md](CONTRIBUTING.md) and the [code of conduct](CODE_OF_CONDUCT.md) before submitting a change.

## Documentation

- [Operations and troubleshooting](docs/operations.md)
- [Extension development](docs/extensions.md)
- [Architecture](docs/architecture.md)
- [Protocol and planning contracts](api/protocol/README.md)
- [Security and vulnerability reporting](SECURITY.md)

## Beta limitations

Offload is designed for trusted workloads. Anyone with access to the same server account can manage its jobs, so use separate accounts for separate trust domains. The storage budget is not a hard disk quota. Jobs are noninteractive; multi-tenant isolation, secret injection, automatic command interception, local deployment hooks, graphical applications and IDE integrations are not supported in this beta.

## License

[Apache License 2.0](LICENSE).
