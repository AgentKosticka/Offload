# Security

This beta is designed for one trusted operator or a group with equivalent server access. Do not expose it as a public remote execution service. Only run workloads you trust. SSH access to the controller account implies control over its rootless Docker daemon. Workloads share persistent data across runs. Keep separate accounts and daemons for different trust domains.

Review `offload plan` before uploading any project. Sensitive-name filters are incomplete by nature. Explicitly exclude secrets, tokens and confidential files. Commands, build logs and artifacts can contain information you did not intend to disclose. Do not pass credentials in command arguments or environment settings. A network-enabled worker can send workspace contents elsewhere.

Check extension publisher identity, source, requested permissions, environment images and checksums. Direct URL checksums establish continuity only after verification. Never install a development link to untrusted sources. WASM planning has bounded resources but has not received a third-party security audit.

Report suspected vulnerabilities privately through the repository's Security tab. If private reporting is unavailable, open a public issue requesting a private channel without including details. Include a version and safe reproducer once a private channel is available.
