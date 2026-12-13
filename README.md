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

## Install

Download the appropriate client bundle from the [beta release](https://github.com/AgentKosticka/Offload/releases/tag/v1.0.0-beta.1). Each bundle includes both server architectures. Check the [release signature](docs/operations.md#verify-a-release) and SHA-256 sums before installing.

```sh
mkdir -p ~/.local/bin
tar -C ~/.local/bin -xzf offload-amd64.tar.gz
export PATH="$HOME/.local/bin:$PATH"
offload version
```

Use `offload-arm64.tar.gz` for an ARM64 laptop. Alternatively, build from source with Go 1.26.12 or newer using `make build`. Put both binaries under `bin/` on your PATH. For cross-architecture deployment use the release bundle.

## Connect a host

Use a **dedicated account on a trusted Linux server** with rootless Docker, Compose v2 or newer and delegated CPU, memory and PID controllers. [Server prerequisites and upgrades](docs/operations.md) cover the setup. Verify the SSH host key and configure public key access first. Both a host alias and an SSH URI work.

```sh
offload server add lab ssh://offload@host
offload server setup lab
offload server default lab
offload doctor
```

Setup uploads the server binary and builds its Docker image on the host. The server listens on a Unix socket. The client uses SSH and `docker exec` to reach it. No local Docker installation is necessary.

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

**First use of the reference extensions requires a one-time image build on your own host.** Follow the [CMake](https://github.com/AgentKosticka/offload-cmake) or [WPILib](https://github.com/AgentKosticka/offload-frc) environment instructions. You can bind your own immutable image ID. Registry-hosted images in other extensions are pulled automatically.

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
