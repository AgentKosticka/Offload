# Contributing

Start with an issue describing the behavior and how to reproduce it. Use a minimal public fixture. For a new language or framework, publish an independent extension through the [author guide](docs/extensions.md). Add a generic capability to the core only if the existing contract cannot express it.

Use Go 1.26.12 or newer, Linux, Git and GNU Make. Run `make check`, `make build` and `bash tests/cli.sh bin/offload`. With an isolated configured host, run `bash tests/remote.sh bin/offload`. Run `cargo test --locked --manifest-path sdk/rust/Cargo.toml` for the SDK. Build releases with `make release`.

Include regression tests, schema changes and documentation with public interface changes. Use Conventional Commits and open a pull request. Contributions use Apache-2.0. Never commit signing keys, private project files, host-specific configuration, logs or credentials. Report security issues privately.
