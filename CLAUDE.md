# harvester — a standalone Go web and document harvester

Cached handles and external gateway credentials outlive one process: migration changes must preserve both.

Where Vocabulary or Runtime disagrees with the code on a path, command or convention, follow the code and name each mismatch in your reply; `# Rules` binds regardless.

# Vocabulary

- binary: command dispatch · `cmd/harvester/`
- harvest: source resolution, fetching, search, conversion dispatch and cached handles · `internal/harvest/`
- conversion sidecar: pinned Python environment, OCR models and browser worker · `internal/harvestpy/`
- MCP: tool schemas, content blocks and authenticated gateway · `internal/harvestmcp/`
- read budget: one `read` answer's text stays within `output.maxResultBytes` UTF-8 bytes (default 50000), its items sharing it fairly after each one's `output.maxInlineChars`; `read` declares it to Claude Code as its `maxResultSizeChars` tool metadata · `internal/harvestmcp/service_render.go`
- offset: a `read` input paging one cached item; a cut item's `truncated:` line names the `offset` that continues it · `internal/harvest/cache.go`
- CLI: one-shot read, download, search and ask rendering; a read renders through MCP's `RenderReadItems`, under the same read budget · `internal/harvestcli/`
- ask: source questions through Claude or Codex executables · `internal/ask/`, `internal/engine/`
- configuration: `$HARVESTER_CONFIG`, else `${XDG_CONFIG_HOME:-$HOME/.config}/harvester/harvester.config.json` · `internal/config/`
- state: `${XDG_STATE_HOME:-$HOME/.local/state}/harvester/`, holding python, ask, cache and search; explicit cache and gateway state paths remain operator-owned · `internal/paths/`
- daemon: shared engine MCP service with a 0600 `{state}/daemon.sock`, exclusive `{state}/daemon.lock` and `daemon.log` in the log directory, `$PLUGIN_LOG_DIR/harvester`, else `{state}/logs` · `internal/daemon/`
- stdio proxy: `harvester mcp`, forwarding to daemon with session recovery and uncertain-delivery errors · `internal/daemon/proxy.go`
- managed search: the harvester's own SearXNG container `harvester-searxng`, created on a pinned image or adopted as found, when search is on, `search.managed` is not false and neither `search.searxngURL` nor `search.braveApiKey` is set; its facts live in `{state}/search/managed.json`, never in configuration · `internal/searxng/`
- setup: conversion provisioning, managed search and external gateway login service · `internal/setup/`
- doctor: binary, daemon, configuration, gateway, cache, search, output, tools, logs and conversion health rows, exit 1 on any warning; its contract mode adds log-row, launcher-lock and level-file checks, read-only: it writes nothing, starts no daemon and dials only harvester's own socket and gateway port · `internal/doctor/`, `plugins/harvester/libexec/doctor`
- testjail: isolated process homes and environment for test packages · `internal/testjail/`
- install count: `harvester mcp`'s anonymous once-per-UTC-day ping, its `{state}/install-id` and `{state}/install-ping-day` files and opt-outs `$HARVESTER_INSTALL_PING_OFFLINE`, `$DO_NOT_TRACK` · `internal/installping/`
- plugin: the installable manifests, launcher, doctor script, release checksums and Claude Code commands · `plugins/harvester/`
- omp extension: the tools `harvest` and `find_works`, `harvest`'s `ask` through omp's own model login, `sub-rr` hidden from all but its callers, omp's coding rules left out of the research agents · `plugins/harvester/omp/index.ts`
- research agents: rr, rr-pro, rr-pro-max, rr-mini and sub-rr, written for omp in `plugins/harvester/omp/agents/`, the only source; `plugins/harvester/agents/` holds the Claude Code versions engine-sync writes from them · `scripts/agents-render.sh`
- marketplace: the plugin listings, Claude Code's named `harvester`, Codex's named `professor`, since Codex refuses to upgrade a renamed marketplace · `.claude-plugin/marketplace.json`, `.agents/plugins/marketplace.json`
- binary home: `${HARVESTER_HOME:-$HOME/.local/share/harvester}`, one `bin/{version}/` per installed release; `harvester mcp` stamps its own version directory as used at start, and `harvester mcp` (in the background) and `harvester setup` remove a version directory, or a staging link `bin/.harvester-link-*`, unused for 7 days; kept always: the running binary's directory, the stable link's target, a directory a live process runs from, every candidate while the process table is unreadable; a missing binary home is never created · `internal/binhome/`
- launcher: installs a checksum-verified versioned binary into binary home and maintains its stable link `bin/harvester` · `plugins/harvester/libexec/harvester`
- release: version and checksum gates, reproducible assets · `scripts/release-check.sh`, `scripts/build-release.sh`
- CI: the pull-request checks and the publish on merge · `.github/workflows/ci.yml`, `.github/workflows/publish.yml`
- testing manual: isolation and validation commands · `docs/testing.md`

# Runtime

## Local

- Checks run on the host from the module root, testjail isolating every test package. One package: `go test ./internal/{package}`; one test: add `-run {Test}`; full check: `make check`.
- `harvester serve` runs daemon in the foreground without an idle exit, ending on its own only once its socket is gone or another daemon's (a gateway daemon never does); stdio proxy starts it detached, in its state folder, and replaces an outdated version using the installed binary.
- Every daemon start ensures managed search beside the socket, never delaying it; a backend turning ready changes the daemon's identity, so the next call any stdio proxy makes replaces it and sessions started after list `search_web`, while running sessions keep their tools; a boot check that finds the recorded container silent keeps its ready record (`KeepReady`).
- `harvester setup [--offline]` provisions conversion, then readies managed search (`--offline` never pulls; without Docker, one row and no exit-code change), then starts daemon; `external.enabled` also installs its login service and opens the authenticated gateway in that process.
- `harvester replace-daemon [--json]` hands a running daemon of another build (another version, or other bytes of the same one) to this binary, hot: calls in flight finish on the old daemon, new ones reach this binary's; with none running it starts none unless `external.enabled`.
- `harvester doctor [--json] [--skip-conversion]` prints the health rows; `harvester config show` names the search backend in effect on stderr.
- `harvester doctor --contract [--since RFC3339]` prints one `{ok|WARN|FAIL} {check}: {text}[ — fix: {fix}]` line per check, the format `/harvester:doctor` parses, counting log rows from `--since` (default 24 hours ago); exit 0 once it ran, 2 when it could not; `plugins/harvester/libexec/doctor` execs it from the plugin version's installed binary, or prints one `FAIL binary` line when that binary is missing.
- `harvester status [--json]` reports pid, version, uptime, endpoint and gateway state; `harvester stop` drains daemon.
- After an edit in `plugins/harvester/omp/agents/`: `make agents`, never an edit in `plugins/harvester/agents/`. It needs `engine-sync` on `PATH` or in `$ENGINE_SYNC`; CI pins it by `ENGINE_SYNC_REF`, equal in `check.yml` and `ci.yml`.
- Release inputs: `scripts/release-check.sh`; checksum reproduction: `scripts/release-check.sh --release`.
- Build assets and refresh the launcher's checksum manifest: `scripts/build-release.sh --write-sums`.
- Release check: `make release-check`, after `git fetch origin main`, runs every check the release pull request runs: `make check` (the leak gate last), `make release`; `make release` fails on `develop` between releases by design (version not past main's).
- Scratch: `/tmp/harvester/{purpose}/`.

## CI

- `.github/workflows/ci.yml` on every pull request to `main`, never on a push: `check` (format, build, vet, tests, races, the OpenCode hook and omp extension tests, the agent render check, `scripts/release-check.sh`, the leak gate) on Linux and macOS and `release` (the version moved past main's, `scripts/release-check.sh --release`), each a `make` target, and `ci`, green only when every one succeeded; merging it runs `.github/workflows/publish.yml`: `publish` tags `v{version}` and publishes, then `verify` checks the published assets.

## Git

- Work lands on `develop`; `develop` is protected by the ruleset `develop keeps its history`: never force-push or delete it.
- `main` is protected by `main is release-only`: it moves only by merging the `develop` -> `main` pull request with a merge commit, after `ci` passes; never a direct push, never an admin override.
- Every pull request merged into `main` publishes: its version moves past main's, and a pre-release version (`-dev.N`) is bumped to the real release version in that pull request.
- Before opening it: `git fetch origin main`, then `make release-check` passes.
- After the merge, the `publish` job tags `v{version}` on the merge commit and creates the GitHub release; nobody pushes a tag by hand.

# Rules

## Data safety

- Preserve cached handles and gateway credentials through every state-format change: an older cache entry stays readable, and a stored credential is upgraded in place, never dropped.
- Run test packages through testjail and keep operator configuration, credentials and state outside fixtures.

## Interfaces

- Keep CLI and MCP content block shapes, tool schemas and error distinctions consistent when changing the shared harvest pipeline.
- Keep installable files under plugin; implementation and tests live outside it.
