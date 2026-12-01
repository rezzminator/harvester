---
description: 'Checks install and connection health — asks like "is harvester working", "why is search_web missing", "reads fail". Returns each health row, every warning with its fix, and what went unchecked.'
---

# Harvester health

Report only; the user decides on fixes.

1. Run with Bash: `"${CLAUDE_PLUGIN_ROOT}/libexec/doctor"`, the offline checks. Each line is one check, `{ok|WARN|FAIL} {check}: {text}`, its fix after ` — fix: `: `ok` healthy, `WARN` degraded or recent faults, `FAIL` broken or losing data. Exit 2, or no lines: the doctor itself failed; quote its stderr and go on.
2. Run with Bash: `"${CLAUDE_PLUGIN_ROOT}/libexec/harvester" doctor`, the full rows, `doctor: {area} key=value…`, with the network and conversion ones. Take from it only the rows starting `doctor: search`, `doctor: harvester search`, `doctor: harvestpy` or `doctor: harvestpy_browser`; the rest repeat step 1's lines. A row's fix is its `hint=` text or `remove=` command. Exit 1 with rows: at least one warning. Any other exit, or no rows: quote its output and go on.
3. Call `mcp__plugin_harvester_harvester__read` once with `{"urls": ["https://example.com"], "refresh": true}`, so the page is fetched rather than served from cache. Healthy: one `=== [1/1]` block holding the page's text. The tool absent from this chat: the harvester's MCP server is not connected here; reconnect it with `/mcp` or start a new chat. An `error:` answer: quote it.
4. When this chat lists `mcp__plugin_harvester_harvester__search_web`, call it once with `{"query": "harvester"}`: one result or more is healthy, `No results found` is a working backend that matched nothing, an error answer is a failed backend; quote it. When it is not listed, give the reason the `tools` line names; a chat keeps the tool list it started with, so once that line says `search_web=listed`, a new chat has the tool.
5. Report in plain words, grouped by check: each check's state; every `WARN` and `FAIL` line and every row carrying `error=`, `hint=` or `remove=`, with its fix; the read's and the search's outcome; then, under "Not checked", each step that could not run and why.
