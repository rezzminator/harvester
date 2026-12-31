#!/usr/bin/env bash
# The Claude Code agents the plugin ships, plugins/harvester/agents/*.md, written by engine-sync from the omp agents in
# plugins/harvester/omp/agents/; scripts/agents-map.json holds what differs in Claude Code.
#   scripts/agents-render.sh           writes them (removing one whose source is gone)
#   scripts/agents-render.sh --check   writes nothing; one FAIL line per stale, missing or extra file, exits 1
# Needs engine-sync on PATH, or named by $ENGINE_SYNC; a missing one fails, never skips.
set -euo pipefail
cd "$(dirname "$0")/.."
case "${1-}" in ''|--check) ;; *) echo 'usage: agents-render.sh [--check]' >&2; exit 2;; esac
engine_sync=${ENGINE_SYNC:-engine-sync}
command -v "$engine_sync" >/dev/null || { echo "agents-render: $engine_sync not found; install engine-sync at the ENGINE_SYNC_REF of .github/workflows/check.yml" >&2; exit 2; }
exec "$engine_sync" omp claude --source plugins/harvester/omp/agents --output plugins/harvester/agents --map scripts/agents-map.json "$@"
