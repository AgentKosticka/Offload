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

## Programmatic extensions

Build a WASI Preview 1 command targeting `wasm32-wasip1` and set `plugin: plugin.wasm`. The [Rust SDK](../sdk/rust) exposes `serve` and `serde_json` values. The [public ABI](../api/protocol/README.md) also supports other languages. See the [independent reference implementation](https://github.com/AgentKosticka/offload-frc).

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

Generate a publisher key once and store it outside the repository. Publish `extension.offload`, its detached hex signature and public key with a tagged GitHub release. The package is a ZIP containing the manifest, LICENSE, optional README and WASM, plus a checksum map. The compressed and expanded size limits are both 24 MiB. No executable installer or extraction into the checkout is supported. Image references must include a SHA-256 digest. For privately built images, bind a local immutable ID using `offload extension bind NAME sha256:…` after installation.

Submit a catalog entry following [the index guide](https://github.com/AgentKosticka/offload-index). Direct GitHub and HTTPS installations remain available without review. Clients pin the downloaded digest and prompt before updates. Development links intentionally follow changes to the local directory. Changes to declared permissions require reinstallation.
