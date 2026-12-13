# Offload

Run a command on a Linux Docker host over SSH. Edit files on your laptop, keep intermediate files on the server and retrieve only the outputs you choose.

**Public beta · Linux amd64 and arm64 · Apache-2.0**

```sh
mkdir greeting && cd greeting
printf 'hello from offload\n' > message.txt
offload --image debian:bookworm-slim --output result.txt -- cp message.txt result.txt
cat result.txt
```

Offload uses the current directory as the project root. A second run sends only missing content. Toolchains, detection rules and actions such as `build` come from independent extensions. Arbitrary argv execution works without an extension.

## Install and connect

Use a non-root Linux account with SSH key access, systemd and cgroup v2. Replace `user@host` with your SSH destination. Review [the installer](install.sh) before running it.

```sh
curl -fsSL https://raw.githubusercontent.com/AgentKosticka/Offload/main/install.sh | bash -s -- user@host
```

Omit the destination to install only, then run `offload setup user@host`. The installer uses curl, Bash, OpenSSL 3 and standard Linux tools to verify the signed bundle and install into `~/.local/bin`. Add that directory to PATH if prompted. [Manual downloads](https://github.com/AgentKosticka/Offload/releases/tag/v1.0.0-beta.2) and [verification](docs/operations.md#verify-a-release) are also available.

After confirmation, setup checks rootless Docker, installs missing user-local tools and may request sudo for apt prerequisites and lingering. It deploys the server under `~/offload` and sets the default after a successful connection. See [server requirements](docs/operations.md) for administrator steps. Run `offload doctor` to check connectivity.

## Use it

```sh
offload plan --image python:3.13 -- python analysis.py
offload --image python:3.13 --output report.csv -- python analysis.py
offload --network --image node:24 -- npm ci
offload --image node:24 --output 'build/**=dist/' -- npm run build
offload --detach --image debian:bookworm-slim -- sleep 30
offload jobs
offload logs JOB_ID
offload cancel JOB_ID
offload fetch JOB_ID --output-dir downloads
```

Preview the selected files before your first transfer. Add local exclusions to `.offloadignore`. Project commands run without network access unless you opt in through `--network` or install a network-enabled extension. Workers get fresh containers and persistent workspace and cache mounts. Use `--local -- COMMAND` only for an intentional local invocation. A lost connection never retries on the client.

## Extensions

```sh
offload extension search
offload extension install cmake
offload extension install frc
offload extension install github:OWNER/REPOSITORY
offload extension install https://example.org/extension.offload
offload extension install ./extension.offload
```

The signed [catalog](https://github.com/AgentKosticka/offload-index) verifies the package digest and publisher signature. Direct installations display the checksum for manual verification. Review each source and the permissions requested. Extension installation never executes a local installer.

The [CMake](https://github.com/AgentKosticka/offload-cmake) and [WPILib](https://github.com/AgentKosticka/offload-frc) extensions pull their pinned public images on first use on amd64 servers. Run these commands from the project root.

```sh
offload plan build
offload build
offload test
offload extension update cmake
offload extension rollback cmake
```

See the [extension author guide](docs/extensions.md), [wire and planning contracts](api/protocol/README.md), [operations manual](docs/operations.md), [design decisions](docs/architecture.md) and [contribution guide](CONTRIBUTING.md).

## Beta boundaries

Use trusted workloads and a separate account per trust domain. Everyone with the same server access can read and manage that account's jobs. The quota is a cleanup budget, not a hard filesystem limit. Jobs are noninteractive. Multi-tenant isolation, secret injection, automatic command interception, local deployment hooks, graphical applications and IDE integrations are outside this beta. See [SECURITY.md](SECURITY.md).
