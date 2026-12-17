# Public contracts

Core compatibility target 1.0.0, extension API `offload.dev/v1` and wire protocol 1 evolve independently. The beta tests extension compatibility against the 1.0.0 target.

## Planner ABI

WASI stdin contains one JSON object with `hook`, `action`, `inputs` (string map), `files` (approved UTF-8 metadata), optional `server` and optional `diagnostic`. Stdout must contain one JSON result. No preopened directories, environment, subprocess API or network imports are provided. Each call has a fresh interpreter, 64 MiB linear memory limit, three-second context timeout and 1 MiB output cap. Metadata access is limited to 32 regular files of up to 1 MiB each.

Without a hooks list, only detect and plan are called. Declare `hooks` to opt into selected phases. Detect may return `{"match":false}`. Resolve, inputs, plan and artifacts run in that order. They may return a declared `environment` key, replacement `steps`, `artifacts` and additional `exclude` patterns. Later replacements take precedence. Diagnostic hooks receive output chunks and can return `diagnostic` text. Return `{"error":"reason"}` to reject a plan. The preview and fixture tests have no live server capabilities. Use conservative defaults in their absence.

The optional `resolve` result field `native` maps dependency names to version strings. Core accepts up to 128 entries. Names match `[a-zA-Z0-9][a-zA-Z0-9._:/@+-]{0,127}` and versions contain 1–128 printable, non-space ASCII characters. Subsequent inputs, plan and artifacts hooks receive `requirements` with optional `native` and `toolchains` maps. The latter contains only the approved manifest policies for this action. A plugin result cannot override these policies. Discovery runs during preview, cached planning and live planning. Native requirements participate in freshness and remain the native build system’s responsibility.


[Resolved plan schema](../schemas/plan.schema.json). The core validates resources, paths, permitted outputs, steps and network selection. Paths use forward slashes.

## SSH bridge

One request per SSH session. Send big-endian uint32 byte lengths followed by UTF-8 JSON, maximum 32 MiB. The server starts with a `hello` event with protocol in `code` and capabilities in `data`. Control fields are specified by the exported Go types in [model](../../internal/model/model.go).

The client sends a Request. For `run` the server responds with `need` and an ordered subset of regular files. One gzip member follows from the client containing concatenated bytes, sliced by declared sizes. The server checks SHA-256 before applying the manifest, then sends `accepted` and a stream of state, stdout, stderr and done events. An error event terminates a rejected request. Logs replay from the beginning. An accepted job survives disconnect, while controller restart marks interrupted jobs failed.

For `fetch-delta`, the server sends an artifacts event. If files exist the client sends a JSON array of required paths and the server returns a gzip member in manifest order. Legacy `fetch` transfers all files. Other operations include doctor, jobs, logs, cancel, workspace list/remove and cache list/prune. This is a trusted-host protocol over SSH. There is no unauthenticated network listener.

### Worker and environment selection

CLI discovery includes configured server names in `servers` and the default in `defaultServer`. Project actions can select a remote worker with `--server NAME`. The client checks the hello message’s `arch` against declared environments, evaluates manifest and resolve hook version constraints against `provides`, and expands native dependency cache keys before submission. The worker receives a concrete plan. It pulls missing images through Docker. Project wrappers install native dependencies inside the approved environment.
