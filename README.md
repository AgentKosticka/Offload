# <img src="docs/offload.svg" width="48" height="48" align="absmiddle" alt=""> Offload

[![Release](https://img.shields.io/github/v/release/AgentKosticka/Offload?include_prereleases)](https://github.com/AgentKosticka/Offload/releases) [![CI](https://github.com/AgentKosticka/Offload/actions/workflows/check.yml/badge.svg)](https://github.com/AgentKosticka/Offload/actions/workflows/check.yml) [![License](https://img.shields.io/github/license/AgentKosticka/Offload)](LICENSE)

Run builds, tests and other commands on a remote Linux machine without moving your development environment there.

Offload sends your project files over SSH, runs the command in a Docker container and brings back the files you ask for. Unchanged inputs, build caches and intermediate files stay on the server between runs.

```sh
offload --image python:3.13 --output report.csv -- python analysis.py
```

You can run arbitrary commands in a Docker image or install an extension that knows how to build and test your project.

[Quick start](#quick-start) · [Clients and servers](#clients-and-servers) · [Manual installation](#manual-installation) · [Usage](#usage) · [Extensions](#extensions) · [Contributing](#contributing)

## What’s new in beta 5

The [VS Code extension](https://github.com/AgentKosticka/offload-vs-code/releases/latest) saves a remote worker per workspace folder. Use **Offload: Select Worker** or pass `--server NAME` to a CLI action. Use native CMake, Gradle or WPILib for local builds and simulation.

Approved integrations can share compatible compilation results in both directions. [CMake](https://github.com/AgentKosticka/offload-cmake) uses ccache. [FRC](https://github.com/AgentKosticka/offload-frc) supports roboRIO and the WPILib 2027 Alpha 8 SystemCore template, including Linux Catch2 tests. A verified, unchanged build can return immediately without contacting the worker.

For an existing installation, update the CLI first, run `offload server setup NAME` for each configured worker, then update the project extensions you use. Review the integration prompt before allowing changes to project files or downloading a matching compiler.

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

To configure a server later, omit `user@host` from the installer command. In a terminal, run `offload setup` to choose the SSH destination, server name and default. You can also supply the details directly with `offload setup user@host --name lab`. Review the deployment permissions before confirming.

### 2. Run your first command

```sh
offload doctor

mkdir greeting && cd greeting
printf 'hello from offload\n' > message.txt
offload --image debian:bookworm-slim --output result.txt -- cp message.txt result.txt
cat result.txt
```

`cp` runs on the server. `result.txt` is downloaded to your local directory. Run it again and Offload reuses the content it already has.

## Clients and servers

A server only needs to be deployed once per rootless Docker daemon. Each client keeps its own server list, default server and installed extensions.

### Connect another client to an existing server

On the new client, run the installer **without** an SSH destination. This installs the CLI without redeploying the server.

```sh
curl -fsSL https://raw.githubusercontent.com/AgentKosticka/Offload/main/install.sh | bash
export PATH="$HOME/.local/bin:$PATH"

ssh user@host
exit

offload server add lab user@host
offload server default lab
offload doctor
```

The new client needs its own authorized SSH key (or another working key-based SSH configuration) for the account running Offload. Install any extensions you need on that client as well. Clients using the same server account share access to its jobs and remote data; use separate accounts for separate trust domains.

### Add another server

From a client with Offload installed, verify SSH access to the new host and run guided setup:

```sh
ssh user@other-host
exit

offload setup user@other-host --name compute
offload server list
```

This deploys Offload on the new host and makes `compute` the default. If Offload is already running on that host under the same SSH account, use `offload server add compute user@other-host` instead to avoid redeploying it.

### Choose a server

```sh
# Change the default for future commands.
offload server default lab

# Use another server for just one command.
offload --server compute --image debian:bookworm-slim -- uname -m

# Check a specific server.
offload --server compute doctor

# Remove a connection from this client (does not uninstall the server).
offload server remove compute
```

## Manual installation

<details>
<summary>Download binaries, prepare rootless Docker and deploy manually</summary>

Use these steps if you prefer to download and verify releases yourself, or if you manage Docker on the server separately.

### 1. Install the client

Download the bundle for your **client's** architecture from [v1.0.0-beta.5](https://github.com/AgentKosticka/Offload/releases/tag/v1.0.0-beta.5): `offload-amd64.tar.gz` (x86-64) or `offload-arm64.tar.gz` (ARM64). Both bundles include the server binaries for both architectures.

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
git clone --branch v1.0.0-beta.5 --depth 1 https://github.com/AgentKosticka/Offload.git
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

</details>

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

### Terminal interface

Offload uses a styled interface in interactive terminals. Run `offload server` to choose your default server, `offload init` to create a project configuration, or `offload extension search` to browse the signed catalog. Use the arrow keys to navigate, Enter to select and Esc to cancel. Ordinary builds stay in terminal scrollback.

For scripts and editor integrations, choose the output explicitly, even when the editor allocates a terminal.

```sh
# Keep the command's stdout and stderr separate and suppress progress.
offload --ui=plain --non-interactive --quiet --image python:3.13 -- python analysis.py

# Consume execution events as newline-delimited JSON.
offload --json --non-interactive build

# Inspect the full request, including the input file inventory.
offload --json --non-interactive plan build
```

`--non-interactive` fails if approval is required. Review the project or package first. See [output modes and integration behavior](docs/operations.md#terminal-and-automation) for the stream and exit code contracts.

### Background jobs

```sh
offload --detach --image debian:bookworm-slim -- sleep 30
offload jobs
offload jobs --watch  # Select a job and press Enter to follow its logs.
offload logs JOB_ID
offload cancel JOB_ID
offload fetch JOB_ID --output-dir downloads
```

Offload does not silently fall back to local execution if the connection fails. Check `offload jobs` before retrying a disconnected job. Use `offload --local -- COMMAND` only when you want to run the command locally.

Run `offload --help` for global options or `offload extension --help` for extension commands and arguments. See the [client reference](docs/operations.md#client-reference).

## Project permissions

Run these commands from the project root. They work offline and affect only this checkout on this client.

```sh
offload permissions list
offload permissions revoke frc
offload permissions revoke offload.yaml
offload permissions reset
```

Revoke one integration by name or full ID, or revoke trust in the project configuration. Reset removes all project approvals. Both actions ask for confirmation. In VS Code, choose **Offload: Manage Permissions**.

Offload removes setup lines it added and unchanged scripts it installed. It keeps existing preferences, modified scripts and ambiguous changes. Review warnings for hooks that may still run in native builds. Older approvals lack an edit history, so Offload can remove a matching extension hook and script but leaves cache preferences alone. The next build that needs approval will ask again. Revocation leaves extensions, cached data and previously transferred files in place.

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

These two extensions use pinned images for amd64 servers. You can also install extensions directly from GitHub, a URL or a local package:

```sh
offload extension install github:OWNER/REPOSITORY
offload extension install https://example.org/extension.offload
offload extension install ./extension.offload
```

### Versions and updates

Search shows **LATEST VERIFIED** from the signed catalog and **LATEST** from each extension's GitHub releases. The catalog version has been reviewed and signed into the index; a newer repository release is marked as not catalog reviewed. `offload extension install NAME` installs the latest verified release. Use `offload extension install NAME@latest` to choose the newest repository release; Offload checks its publisher signature against the key trusted by the catalog before installation. In interactive search, choose between those channels or select an older verified version.

```sh
offload extension search cmake --all-versions
offload extension install cmake@VERSION  # Replace VERSION with a verified version.
offload extension install cmake@latest   # Newest repository release, not catalog reviewed.
offload extension list
offload extension update cmake
offload extension rollback cmake
```

Offload keeps one installed version per extension. Rich list and info views show the latest verified and repository versions. `offload extension update NAME` updates to the latest verified version; installing `NAME@latest` is an explicit choice to use a newer release that has not been reviewed into the catalog. Rollback retrieves the prior release and verifies its checksum. See [extension storage and rollback](docs/operations.md#extension-storage-and-rollback).

Packages from the [official catalog](https://github.com/AgentKosticka/offload-index) are checked against signed metadata. Direct installations show a checksum for manual verification. Review the source and requested permissions before installing any extension.

### Create your own extension

You don't need to fork Offload or write Go code. A declarative extension is a YAML manifest that describes which projects it recognizes, which Docker image to use and what commands to run.

**1. Generate a starter extension**

```sh
offload extension new myname/echo-file
cd echo-file
```

Replace `myname` with your publisher name. The CLI creates:

```text
echo-file/
├── offload-extension.yaml
├── README.md
├── LICENSE
├── .gitignore
└── fixtures/
    └── project/
        └── example.txt
```

**2. Define what it does**

The generated `offload-extension.yaml` contains a working example:

```yaml
apiVersion: offload.dev/v1
kind: Extension
metadata:
  id: myname/echo-file
  name: echo-file
  description: Print the contents of example.txt
  version: 1.0.0
  license: Apache-2.0
compatibility: {core: '>=1.0.0 <2.0.0'}
detect: {files: [example.txt]}
environment:
  image: debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e
actions:
  run:
    steps:
      - argv: [cat, example.txt]
```

Change `detect.files` to match your project's marker files, select a digest-pinned Docker image with the tools you need, and define actions such as `build`, `test` or `run`. You can also declare inputs, persistent caches, artifact downloads and network permissions. Update the README and test fixtures to match.

**3. Test locally and on your server**

```sh
offload extension validate .
offload extension test .
offload extension install --dev .

# Try the generated example.
(cd fixtures/project && offload --extension echo-file plan run)
(cd fixtures/project && offload --extension echo-file run)
```

Development installation links to your local extension directory, so edits are picked up without repackaging. Reinstall when changing declared permissions. The first two commands check the manifest and execution plans without running remote workers; the final command runs the action on your configured server.

**4. Publish and share**

Create a public GitHub repository for your extension, commit and push your changes, then authenticate with the [GitHub CLI](https://cli.github.com/).

```sh
gh auth login
offload extension publish --dry-run
offload extension publish
```

The publish command signs the package and creates a GitHub release. Other users can install it with:

```sh
offload extension install github:OWNER/REPOSITORY
```

To also submit it to the [extension catalog](https://github.com/AgentKosticka/offload-index), use `offload extension publish --submit`. This opens a pull request for review; once accepted and signed into the catalog, users can discover the extension with `offload extension search` and install it by name. Keep your publisher key private and bump the manifest version for new releases.

For the full manifest reference, manual packaging and more advanced WASM-based extensions, see the [extension author guide](docs/extensions.md), [JSON Schema](api/schemas/extension.schema.json) and [Rust SDK](sdk/rust).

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
