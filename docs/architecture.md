# Decisions and roadmap

1. **SSH transport.** The system SSH client owns authentication, host verification and aliases. The container bridge relays one framed session over a Unix socket to a long-running process. Job lifetime is independent of the client after acceptance.
2. **State.** SQLite stores job metadata. Each workspace has an input manifest and content-addressed blobs. The client caches hashes using inode, ctime, mtime and size. Replay restores managed inputs when a previous run changed them. The scheduler serializes writers per workspace and limits total workers. A failed apply is reconciled on the next sync before execution. There is no filesystem-wide atomic snapshot.
3. **Runtime.** Docker starts each step with a bounded lifetime, CPU, memory, process and network policy. A rootless controller has full control over that account's daemon. Worker UID 0 maps to the unprivileged daemon owner. The controller never mounts its socket into a worker.
4. **Extension boundary.** Language knowledge stays in independent packages. WASI returns data, not privileged callbacks. Installation records grants and pins the package. User-specified image bindings are scoped by server and extension.
5. **Compatibility.** Stable API additions should retain existing v1 semantics. Incompatible wire changes require a new protocol number. The first beta can still evolve before stable release.

## Milestones

- Beta 1 — Linux CLI, Docker workers, state recovery, signed catalog, declarative and WASI packages.
- Stabilization — broader clean-host tests, native ARM64 validation, image distribution, queue fairness, stronger disk controls, fuzzing and independent security review.
- Later — other clients, editor and build integrations, explicit local artifact handoff, GPU-aware scheduling and additional languages. Public multi-tenancy requires a separate isolation design.
