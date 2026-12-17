# Build an independent extension

Start from an empty directory with the CLI installed. No fork of Offload is required.

```sh
offload extension new myname/echo-file
cd echo-file
offload extension validate .
offload extension test .
offload extension install --dev .
(cd fixtures/project && offload plan run)
```

Edit the generated README, manifest and fixture. Review the included LICENSE. The starter metadata assumes Apache-2.0. Use the [JSON Schema](../api/schemas/extension.schema.json) in a YAML editor. IDs use `publisher/name`. Short names must be distinct on the client. A detection rule matches when every named regular file exists. Ambiguity requires `--extension NAME`.

```yaml
apiVersion: offload.dev/v1
kind: Extension
metadata: {id: community/echo-file, name: Echo, version: 1.0.0, license: Apache-2.0}
compatibility: {core: ">=1.0.0 <2.0.0"}
detect: {files: [example.txt]}
environment:
  image: debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e
inputs:
  count: {type: integer, default: "5"}
permissions:
  artifactWrite: [dist/]
sync:
  exclude: [dist/]
actions:
  run:
    steps:
      - argv: [head, "-n", "{{inputs.count}}", example.txt]
      - argv: [cp, example.txt, copy.txt]
    artifacts:
      - {from: copy.txt, to: dist/example.txt}
```

Arguments are literal strings. Use `{{workspace}}` for the container path. Inputs support string, integer and boolean values with optional choices. Steps run sequentially in separate containers. The working tree and declared cache mounts persist. Set an optional relative `dir` or `allowFailure: true` per step. A cache entry takes `id`, `path` under `/cache` and a compatibility `key`. An extension may declare environment variables under `environment.env`. Never include credentials.

## Native build integration

Use the following optional fields for a deterministic build with a native directory cache. Leave tests, deployment and other commands with side effects uncached.

```yaml
integration:
  script: gradle/project-cache.gradle
  append:
    settings.gradle: "apply from: new File(settingsDir, 'gradle/project-cache.gradle')"
  defaults:
    gradle.properties: org.gradle.caching=true
  cache: .gradle/project-cache
permissions:
  artifactWrite: [dist/]
sync:
  exclude: ["/build/", "/dist/", ".gradle/"]
actions:
  build:
    fresh: [dist/program]
    steps: [{argv: [sh, ./gradlew, assemble]}]
    artifacts: [{from: build/program, to: dist/program}]
  clean:
    clean: [build]
    steps: [{argv: [sh, ./gradlew, clean]}]
```

- `fresh` lists mandatory, nonempty output files. A successful foreground build with default destinations records the effective plan, inputs, client workspace, server, package identity and all output hashes. An unchanged build validates that record locally using the last worker capabilities. A miss replans against the connected worker. Keep generated files out of the scan and include every dependency. Use pinned toolchains and locked dependencies. Changes outside the scanned tree, such as a mutable dependency repository, require explicit invalidation. Use `--overwrite` to force a remote run and allow replacement of local outputs.
- `clean` lists actions whose records should be cleared on success. Core removes unchanged downloads from these records and prunes obsolete files on the next successful build. Edited files are preserved. Detached jobs, custom outputs, manual fetch and no-fetch runs bypass this lifecycle.
- `integration` is optional. Include a plain file named `integration` in the package. Before a managed build, Core requests approval to install that file at `script`, append missing lines to existing project files and supply absent key/value defaults. Project files are replaced individually. Core refuses to overwrite a locally modified script. Native commands may execute the installed code. Review the package before approving it, especially when using `--yes`. WASM and job outputs cannot supply the installation script.
- `cache` optionally shares a private directory of flat, 32- or 64-digit lowercase hexadecimal keys or 33-character keys with four hex digits followed by 29 lowercase base32hex digits. Core sends regular files as content-addressed inputs on misses, omitting entries identical to the last download. This directory is separate from the source fingerprint. Have the worker import these seeds into its own persistent cache. The native tool must validate compatibility using its own input fingerprints. Keep history, locks and dependency stores out of this directory.

### Compiler agreement

Declare requirements in `integration.toolchains`, keyed by provider ID. Each entry applies only to its listed actions. Core negotiates the providers in sorted order before submitting a job and includes every selection in its freshness check. GCC (`gcc`) is the first built-in provider. Older `integration.gcc` declarations still work. Unknown providers and duplicate declarations are rejected.

Core owns the selection prompt, saved decisions, archive verification, staging, cache retention and read-only mounts. To add a provider, implement `internal/toolchain.Provider` and register its ID in Core. Providers supply canonical identities, local and worker probes, acquisition, archive export and local setup. Extensions select trusted providers through YAML.

 The default `requireMatch: false` gives users a choice when the worker image and shared cache have no exact match. The CLI and VS Code offer a matching download when networking is enabled, cached compilers for this image and target, and the image compiler if available. Choosing a different compiler may require local recompilation. In non-interactive mode, Offload can download an exact match but never silently chooses an alternative.

For extensions such as FRC that need interchangeable native outputs, require a match.

```yaml
integration:
  script: gradle/offload-frc.gradle
  toolchains:
    gcc:
      actions: [build, test]
      requireMatch: true
      # Optionally pin the worker image's GCC archive by SHA-256.
```

With `requireMatch: true`, Offload automatically checks the worker image and shared cache, then tries a matching download if allowed. The client and worker must agree on GCC version, target, vendor and preprocessed header fingerprints before dispatch. If the requested compiler is unavailable, the client can install the image’s Debian-layout compiler under `~/.cache/offload/toolchains/<digest>/bin` only when `integration.toolchains.gcc.archive` pins the archive’s lowercase SHA-256. Review and verify that digest independently. Without a verified match the build stops before project upload. The worker fetches packages from the pinned image's configured APT repositories and tests compiler packages offline before publishing them in the shared cache.

For GCC, `sysroot: true` requests an archive containing the pinned worker’s linker scripts, startup objects and runtime libraries. This requires `requireMatch: true` and an independent archive digest. The SDK uses the private sysroot during linking and leaves the system dynamic loader unchanged. The worker stores this archive separately from compiler-only archives.

Use `imageArchives` under a matching toolchain policy to associate declared immutable image references with SHA-256 SDK digests. Each mapping selects the compiler built into that image and replaces the default archive pin for that plan. This supports native projects that invoke versioned tools. Core checks the compiler identity before accepting the downloaded SDK. With strict host matching, a mismatch stops the build.

Set `requireHostVersion: true` for a provider to make the client’s normal toolchain authoritative. This implies matching and overrides `requireMatch`, the chooser and any pinned archive. The worker must already have the exact version, target and fingerprint or acquire them from permitted repositories. If it cannot, the action stops before upload. Projects can enforce this for every declared provider with top-level `requireHostVersion: true` in `offload.yaml`. For one build use `offload build --require-host-version`. Neither override can weaken an extension’s requirements.

Offload remembers a verified selection for the checkout, server, image, host compiler identity, network setting and GCC policy. It survives client and server restarts. On the next remote build an exact hit takes priority. If the saved compiler disappears, Offload resolves again. There is no hourly retry. Use `offload build --reselect-compiler` to reconsider a saved choice, for example after a repository adds a requested version.

For GCC, the approved integration must read `~/.cache/offload/toolchains/selected/<sha256>`, keyed by the SHA-256 of the UTF-8 canonical project path. A value of `native` selects the host default. Otherwise only accept a lowercase SHA-256 and look up its directory under the toolchain cache. Keep native task fingerprints and normal test execution enabled.

## Programmatic extensions

Build a WASI Preview 1 command targeting `wasm32-wasip1` and set `plugin: plugin.wasm`. The [Rust SDK](../sdk/rust) exposes `serve` and `serde_json` values. The [public ABI](../api/protocol/README.md) also supports other languages. See the [independent reference implementation](https://github.com/AgentKosticka/offload-frc).

To discover project dependencies, declare `hooks: [detect, resolve, plan]` and grant read access to the project metadata through `permissions.projectRead`. For example, a resolve hook can return the following from the project's wrapper configuration.

```json
{"native":{"example-wrapper":"3.2.1"}}
```

Declare `arch` and a `provides` map of tool versions in each immutable environment. Top-level `requires` and the resolve result’s `requires` map both constrain those versions using semver ranges. For example, `{"requires":{"java":">=17"}}` requires a matching Java declaration. Core tries the default first, then named environments in sorted order. A plan selecting a name restricts selection to that environment. An image override cannot replace an image with declared capabilities or constraints.

Use a complete cache key such as `key: "{{native.example-wrapper}}"` to hash the dependency name and discovered version into the cache identity. Missing versions fail planning. Literal keys remain unchanged.

The plan hook can read `requirements.native` and `requirements.toolchains` to choose a declared environment and construct native commands. Core includes the discovered versions in its freshness check. The wrapper handles its own dependencies. Core inspects and negotiates the toolchains declared for the action even if the package has no resolve hook. Keep discovery deterministic and support planning without a live worker.

Test fixture directories under `fixtures/` should contain normal project markers. Optional `ACTION.json` files contain the expected compact execution plan. An `expected-error.txt` substring checks unsupported projects. `extension test` only evaluates detection and planning. Use your own trusted Docker host to test workers.

## Publish

Use GitHub CLI (`gh auth login`). From your clean public repository, push your reviewed commit, then run the following. Build any plugin.wasm first. Pin environment images by SHA-256 digest.

```sh
offload extension publish --dry-run
offload extension publish --submit
```

The preview validates fixtures and builds the package offline. Publishing generates a signing key on first use, creates a signed GitHub release from the manifest version and prints the install command. Back up `~/.config/offload/publisher.key` privately (or your configured Offload home). Omit `--submit` for direct GitHub distribution only. With `--submit` the CLI also opens an index pull request for review, including the repository pointer used to discover its newest release. Retry with identical assets to finish a submission. Bump the version for changes.

## Manual publishing

```sh
offload extension pack .
offload extension keygen /private/path/publisher.key
offload extension sign /private/path/publisher.key extension.offload
sha256sum extension.offload
```

Generate a publisher key once and store it outside the repository. Publish `extension.offload`, its detached hex signature and public key with a tagged GitHub release. The package is a ZIP containing the manifest, LICENSE, optional README, integration and WASM, plus a checksum map. The compressed and expanded size limits are both 24 MiB. No executable installer or extraction into the checkout is supported. Image references must include a SHA-256 digest. For privately built images, bind a local immutable ID using `offload extension bind NAME sha256:…` after installation.

Submit a catalog entry following [the index guide](https://github.com/AgentKosticka/offload-index). Direct GitHub and HTTPS installations remain available without review. Clients pin the downloaded digest and prompt before updates. Development links intentionally follow changes to the local directory. Changes to declared permissions require reinstallation.
