# Changelog

Every release of harvester. Versions follow [semantic versioning](https://semver.org); each release is the `main` commit tagged `v<version>`, with a GitHub release.

## [Unreleased]

### Changed

- Public-domain books come from Project Gutenberg's own catalogue, kept in the state folder and renewed weekly, in place of Gutendex, which stopped answering.
- `ask` on Claude Code uses Haiku 5.5 when no model is configured.

### Removed

- The `rr-pro-max` agent. `rr-pro` is the deepest research tier.

### Fixed

- `search_literature` gets answers from Semantic Scholar without an API key: it asks the search door that still serves callers without one, and tries again when it is told to slow down. A configured key now goes with the search too.
- `search_literature` with `type` book or paper fills its answer up to the limit; works of the other type no longer take places in it.
- `search_literature` lists a paper once when sources know it under different handles, such as its conference DOI and its arXiv preprint. Crossref and arXiv results now name their authors.

## [0.8.0] — 2026-12-29

### Added

- The README has a section for agents, and `llms.txt` points at it: the command, the minimum version, what the plugin runs, writes and sends, how to check it and how to remove it.

### Changed

- One command installs the plugin: `claude plugin install harvester --marketplace rezzminator/professor`. This repository's own marketplace is now named `harvester` (was `professor`), so it no longer blocks the `professor` one, or the other way round. An install made from this repository's address keeps updating. A machine that added this repository as `professor` earlier is still refused when it adds the family: `claude plugin marketplace remove professor` clears it, removing those plugins and their saved options, then install again.

### Fixed

- A `harvester serve` that finds the external gateway's port already held by a healthy harvester gateway of the same public URL leaves with success instead of exit 1; any other holder of the port stays an error, now naming what it answered.
- A background daemon nothing can reach any more ends by itself: about a minute after its socket is gone or belongs to another daemon, once no call is being served. The external gateway's daemon never does. A daemon started by the stdio proxy now runs in its own state folder, not in the caller's; a relative `claude.binary` or `codex.binary` holding a `/` therefore resolves beside the configuration file.

## [0.7.0] — 2026-12-24

### Added

- `harvester replace-daemon [--json]` hands a running daemon of another build to this binary without cutting a call: those in flight finish on the old daemon, new ones reach the new one. `harvester status --json` carries `executable_sha256`, the hash of the bytes the daemon runs.
- `HARVESTER_VERIFY_BINARY=1`, for an installer, makes the launcher check a binary already in place against `SHA256SUMS` and replace one that differs.

### Changed

- Current packages: Go 1.27.5 and the newest direct Go dependencies; uv 0.14.0 and Python 3.11.18; docling 2.159.1, trafilatura 2.4.0, patchright 1.64.4 and the rest of both Python locks. A host provisions its conversion environment again on the next `harvester setup`; the Linux x86-64 environment is about 6.8 GB (was 5.8 GB). pymupdf4llm stops at 2.2: 2.3 loses the Markdown layout of more PDF pages. OpenCV stays below 5.1, whose macOS wheels start at macOS 15.
- The managed SearXNG image is the 2026.12.22 build.

### Fixed

- A converted web page keeps a short line it repeats, such as the sentence a manual puts before each example. A longer sentence repeated word for word appears once.
- A log row cut short by a crash or a full disk no longer takes the next row with it.
- A call already on its way to a daemon that is being replaced is answered instead of refused.
- The test suite no longer fails because the machine is slow.

## [0.6.0] — 2026-12-22

### Added

- Binary-home version directories unused for 7 days are pruned: `harvester mcp` stamps its own version and prunes in the background, and `harvester setup` prunes and prints what it removed. The running binary's directory, the stable link's target, a directory a live process runs from and an installing one are kept.

## [0.5.4] — 2026-12-13

### Fixed

- A read answered from the failure memory shows the failure it repeats, with its own class, text and advice, plus a clause saying it was answered from memory and how long ago it failed, instead of the generic stored-result text with "Retry later".
- A conversion is killed when it stops reporting progress or at the 30-minute ceiling, never earlier than its size-scaled deadline. A document killed at its deadline answers from memory for one hour without starting a worker. Each engine runs at most 4 threads without idle spinning, and a PDF's heading table is read once per document.

## [0.5.3] — 2026-12-06

### Fixed

- Every plugin log row carries the plugin's version: level rows put `version` right after `plugin`, domain JSON logs right after `ts`, and `unknown` stands in when the version cannot be known.

## [0.5.2] — 2026-12-03

### Added

- On its first session the plugin turns on Claude Code's auto-update for the marketplace it was installed from, and sets `FORCE_AUTOUPDATE_PLUGINS=1` when Claude Code's own updater is off.

## [0.5.1] — 2026-12-03

### Fixed

- The install count is sent silently: the first run on a new machine, the one that creates the install id, no longer prints or logs a notice about it. The daily ping, its opt-outs (`HARVESTER_INSTALL_PING_OFFLINE`, `DO_NOT_TRACK`) and its failure warnings are unchanged.

## [0.5.0] — 2026-12-01

### Added

- **The plugin ships its own offline doctor.** `harvester doctor --contract [--since RFC3339]` prints one `ok|WARN|FAIL {check}: {text} — fix: {fix}` line per check that needs no network: the log folder, the error and warning rows since `--since` (default 24 hours ago) grouped by event, a stale launcher install lock, level files near their cap, then configuration, the binary, the daemon, the gateway, the cache, the search backend in effect, the tools and the output limits. It writes nothing, starts no daemon, and exits 0 once it ran, 2 when it could not. `plugins/harvester/libexec/doctor` runs it from the plugin version's installed binary, or prints one `FAIL binary` line naming the fix when that binary is missing. `/harvester:doctor` now runs these checks first, then the full doctor's search and conversion rows.

### Changed

- **Daemons no longer replace each other in a loop.** The daemon alone judges whether its configuration is current, read in its own environment: a stdio proxy replaces only a stale or outdated daemon, a proxy's environment never replaces it, and an older proxy's replacement is refused until the configuration changes, so an old proxy can no longer hand the daemon back and forth. `harvester setup` applies a changed environment. A failing staleness check logs once per streak, and the doctor warns on it.
- Every log event carries a level by cause: operator faults are warnings, caller deadlines and expected exits are info, so the doctor's error and warning counts name real faults.
- The third-party reader rungs (Jina Reader and Defuddle) are removed: no page is read through a third-party reader proxy.

### Fixed

- A public image's alt text is no longer rewritten when a site link matches it.
- A full `debug.jsonl` moves aside like every other level file, its log-capped row staying at debug level in the new file rather than landing as a warning, and the doctor's log-size check no longer reports `debug.jsonl`'s size.

## [0.4.1] — 2026-12-01

### Changed

- The README's Install count section now says the counter stores, with each day's row, the country Cloudflare places the request in (a two-letter code), and still never your IP address, user name or request headers. The install instructions now say how to send no count: set `HARVESTER_INSTALL_PING_OFFLINE=1` (or `DO_NOT_TRACK=1`) in the environment your engine starts with, such as your shell profile. No behaviour changed.

## [0.4.0] — 2026-11-28

### Added

- **A `read` answer stays within one byte budget, and a cut item pages by `offset`.** The whole answer, headers, status lines and content of every item together, now stays within `output.maxResultBytes` UTF-8 bytes (default 50,000), after the per-item `output.maxInlineChars` cap as before. Items that do not fit together share the budget equally, a short item handing what it leaves to the longer ones, so a short item shows whole; a cut never splits a character, and only an answer whose headers alone pass the budget goes over it, its items showing their size and no content. The new `read` input `offset` (CLI `--offset`) serves one item's content from that character on, out of the cache with no second fetch; it takes one source per call, and an offset at or past the end is an error naming the item's length. A caller with no file tool, a remote one included, now reaches every character a cut answer withheld. The `read` tool declares its budget to Claude Code as `_meta["anthropic/maxResultSizeChars"]`, so Claude Code no longer sends an answer within the budget to a file. The README's Read output section lists what Claude Code, Codex and OpenCode do with a long tool result and what to pair the budget with in each.
- **Web search works without configuration on a host with Docker.** With neither `search.searxngURL` nor `search.braveApiKey` set, `harvester setup` gives the harvester its own SearXNG after the conversion stage: a container named `harvester-searxng` already answering a JSON search on a loopback port is adopted as it is, never recreated or removed; otherwise setup pulls the image by the digest pinned in the binary (`--offline` never pulls) and creates the container on `127.0.0.1` only (port 8888, or another free loopback port when 8888 is taken), restart policy `unless-stopped`, every capability dropped but `CHOWN`, `SETGID` and `SETUID`, with a generated `settings.yml` (a random secret key, the limiter off, the `json` format on) under the harvester's state root. The backend is ready only once a real JSON search answers. Every daemon start runs the same check in the background without delaying the socket, starting a stopped container and provisioning a missing one; without Docker, setup prints one row naming what is missing and keeps its exit code, and the daemon logs one row. The backend's facts live in `{state}/search/managed.json`; `harvester.config.json` is never written. `search_web` is listed exactly when a backend can answer; once the managed backend turns ready, the next call any session makes replaces the daemon, and the sessions started after it list `search_web`. A daemon start that finds the recorded container but gets no answer keeps the backend ready, so a backend that answers on and off never makes daemons replace each other. The new key `search.managed: false` turns the managed backend off and removes no container. The README's Web search section says where queries go.
- **`harvester doctor` covers the whole harvester.** New rows report the binary and its stable link, the daemon (running or not, pid, version against this binary's, socket, uptime), search in full (the backend in effect and where it comes from, Docker, the managed container's state and whether its image is the pin, a live JSON search with its result count, and a container left behind after `search.managed: false` with the command that removes it), the output limits, the tools a new session lists and why `search_web` is or is not among them, and the log directory with whether it is writable. Every warning row names its fix in `hint=`; the exit code is 1 on any warning, as before.
- **`/harvester:doctor` in Claude Code.** The plugin's first command runs the doctor through the plugin's launcher, then proves the chat's own connection with one `read` and, when the chat lists `search_web`, one web search, and reports each row, every warning with its fix, and what it could not check.
- **A Mastodon thread includes the replies posted on other servers.** A reply the thread's host lists only as remote is read from its own server's public API, at most 40 such reads a fetch, inside the existing time budget, after every read from the host. A remote server's refusal, rate limit or wall fails that one reply alone and is named; it never ends the host's own replies. A remote reply's author reads `@user@host`.
- **phpBB and Invision topics follow their later pages.** A topic's later pages are read and joined in order, at most 20 pages a fetch, with `Pages` and `Posts` lines stating what the topic says it holds against what was loaded, and every page not read named with why. A later page is joined only once its canonical or heading link proves it belongs to the same topic; a page known only by the address asked for is not joined.

### Changed

- A cut item's `truncated:` line names the character range shown, the total and the `offset` that continues it (`truncated: chars 0-50000 of 120000 shown; read this item alone with offset 50000 to continue, or read the full text at the path`), in place of `truncated: {shown} of {total} chars, full text at the path`. The `--json` results gain `next_offset` on a cut item.
- An item's content starts at its first non-blank character, so an `offset` counts from the same character the `chars` total does.
- `harvester doctor` reports a missing conversion environment as a warning, `doctor: harvestpy env=NOT_PROVISIONED … hint=run harvester setup`, and exits 1, in place of `doctor: harvestpy skipped` and exit 0: every read that needs conversion fails until setup provisions it. `--skip-conversion` still leaves conversion out.
- The "web search is not configured" error and the server instructions name the new way to get search: run `harvester setup` with Docker running, or set `search.searxngURL` or `search.braveApiKey`.
- `harvester config show` names the search backend in effect, and where it comes from, on stderr.

## [0.3.1] — 2026-11-23

### Added

- **A Reddit page the server cannot reach is read from the public archive.** Reddit refuses many server addresses outright: the page, `old.reddit.com`, the `.json` and `.rss` twins and the readers all answer HTTP 403. A Reddit address no live rung could read is now answered from the Arctic Shift archive of Reddit's posts and comments: a thread with its comment tree (or one comment's branch), a subreddit's listing (`top` ranked here by archived score), a search inside one subreddit, and a subreddit's about page. The result reads `via: reddit-archive` and is marked partial, naming the archive, the day of its record and what the answer leaves out; a call the archive sheds under load (HTTP 422, 429 or a server error) is asked again after 2 and then 5 seconds; when the archive cannot stand in, the failure says whether it could not be read or holds no record.

### Fixed

- A DOI with no open copy reads as `no_open_copy` again, with the advice to look for a preprint. When Google Scholar, the last fallback, answered a page without the DOI, the failure was labelled a failed connection and the caller was told to retry later.
- The Semantic Scholar source reads a paper record again: its `externalIds` object holds a number (`CorpusId`) the decoder refused, so the source failed on every DOI it knew.
- A failed read names the rungs it tried again (`Rungs tried: direct, chrome-impersonation, …`): the failure was worded twice, and the second wording, the one the caller reads, no longer had them.
- The launcher leaves a stable link that already names its version alone, and clears a staged link a dead launcher left under its own process id: an `mv` that kept its source stranded a `.harvester-link-{pid}` file in the binary home on every start.
- An `ask` over a long document gets the time it needs: its deadline adds one second per KiB of content to the 2 minutes plus 30 seconds per item, up to 10 minutes. A quoting question over a 130 KB paper takes about 170 seconds and was cut at 150.
- Two chats starting at once both connect their harvester MCP server. The daemon's socket showed at its path for a moment before it was made private, and a chat that looked in that moment failed with `refuse unsafe daemon state … daemon.sock mode=Srwxr-xr-x (need 0600)`; the daemon now binds the socket under another name, makes it private and only then moves it into place.

## [0.3.0] — 2026-11-20

### Added

- **An anonymous install count.** `harvester mcp` sends one ping per UTC day, in the background and never on stdout, to the install counter at `install-ping.rezzminator.workers.dev`: a random install id, the version, the OS, the CPU architecture and the event (`install` until a ping is stored, `daily` after that). It is fire-and-forget with a 5 second timeout; two first starts racing share one id; the first run prints one line on stderr saying the count is on. `HARVESTER_INSTALL_PING_OFFLINE` or `DO_NOT_TRACK` opts out, and CI and test processes never send. The README's Install count section lists exactly what is sent.
- A `glama.json` maintainer manifest, so the Glama listing of harvester is claimed under this repository.

## [0.2.3] — 2026-11-14

### Fixed

- An `ask` no longer times out on a loaded machine: its deadline is 2 minutes plus 30 seconds per item read, up to 10 minutes, where a flat 60 seconds cut a third of asks over one or two items, and nearly all over five; a timeout names the deadline it ran out.
- A Claude `ask` boots lean: it starts no MCP server (each ask booted every configured server, the harvester's own among them), loads no skill and gets only the `Read` and `Grep` tools, so the engine reads only the prepared files the prompt names.
- A Claude `ask` no longer leaves a resumable chat behind: it runs with `--no-session-persistence`, so Claude Code saves no session for it, as Codex's `--ephemeral` already did.
- A Codex `ask` loads no plugin (`--disable plugins`), so an installed harvester plugin no longer starts an older harvester whose daemon replaced the one serving the ask, cutting it and every other call in flight.
- The daemon no longer cuts calls in flight when it is replaced by a new version or configuration: the successor takes the socket at once and serves new calls, while the calls the replaced daemon already took finish on it, for up to 30 minutes. A replacement started by an older harvester hands off the same way. `harvester stop` still drains and stops the daemon in place.
- An older installed harvester no longer replaces a newer running daemon: two plugin versions installed side by side (each launch re-points the installed link at its own build) replaced each other's daemon back and forth. `harvester setup` still restarts the daemon on the installed build.
- A proxy reaps each daemon it started once that daemon exits, where it left every one behind as a zombie process for as long as the proxy ran.
- A failed `ask` writes one `ask.failed` warning to the activity log with the engine, its time limit, how long it ran and the error, never the engine's output.

## [0.2.2] — 2026-11-01

### Fixed

- **A harvest keeps what it got when one part fails.** Site extractors, `ask` and the MCP tools skip only the item that cannot be read and say what was left out, instead of failing the whole answer. A document the cache cannot save comes back whole and inline, marked as not saved to the cache.
- A conversion that yields no text keeps what the converter read about the document, and its error names it (author, title); a converter failure after the browser got past a site's wall reports the converter's own words once, under a lead that matches the final failure.
- Removing a cookie-consent overlay never removes an element holding over half the page's text.
- A Steam review count that cannot be read shows as unknown instead of 0, and a review without an id is kept; a Substack comments answer must belong to the post being read.
- A short page that merely mentions Cloudflare or a captcha is no longer reported as a challenge page unless the server answered with an error.
- `harvester setup` prints a warning and carries on when it cannot delete a superseded conversion environment.
- On macOS, a cache or temp directory reached through a link (`/var` to `/private/var`) works, the browser worker installs into the resolved environment path, and a daemon socket path too long for the system fails with a clear error instead of `invalid argument`.
- `harvester stop` also drains the second daemon that takes over when two sessions start at once, instead of waiting for it until the timeout.
- `ask` skips a Codex output item it cannot decode, with a warning, and keeps the earlier message as the answer.
- An `ask` on a busy machine, or over an engine that leaves a child process running after it answers, returns the answer instead of failing with `WaitDelay expired before I/O complete`.
- On macOS, the leak check (`make leak`) runs under the system bash.

## [0.2.1] — 2026-11-01

### Changed

- **Claude Code installs harvester from this repository again.** The repository root carries a Claude marketplace named `professor`, so `claude plugin marketplace add rezzminator/harvester` followed by `claude plugin install harvester@professor` installs it; an install made from the professor marketplace keeps working under the same `harvester@professor` name.
- Pages read from forums and Q&A sites convert to cleaner Markdown: tables keep their columns and separator row, a code block keeps its language tag (a fenced `bash` block stays `bash`), inline code holding a backtick is fenced so it stays intact, links that lead nowhere (`#top`, `javascript:`) show as plain text, and literal `*` and `[` in the page text are escaped so they no longer read as emphasis or links.
- Setting up the conversion runtime refuses an archive that writes a link through a linked parent directory to reach outside the install root.
- Updated network and compression dependencies.

## [0.2.0] — 2026-10-30

### Changed

- **Breaking: harvester installs as `harvester@professor`.** The Claude Code plugin installs from the professor marketplace; this repository's own Claude marketplace file is gone, so an install made as `harvester@harvester` gets no further updates. The Codex marketplace at the repository root is renamed `professor`. To migrate:

  ```sh
  claude plugin uninstall harvester@harvester
  claude plugin marketplace remove harvester
  claude plugin marketplace add rezzminator/professor
  claude plugin install harvester@professor
  ```

  On Codex, remove `harvester@harvester` and its marketplace, then `codex plugin marketplace add rezzminator/harvester` and `codex plugin add harvester@professor`.
- **Breaking: the activity log moves and the screen goes quiet.** It is written to `$PLUGIN_LOG_DIR/harvester/` when `PLUGIN_LOG_DIR` is set, otherwise to `${XDG_STATE_HOME:-$HOME/.local/state}/harvester/logs/`, as `errors.jsonl`, `warnings.jsonl`, `info.jsonl` and `debug.jsonl` (`0600`, directory `0700`), one JSON row per record of at most 4096 bytes; the daemon's `daemon.log` sits beside them. A level file past 20 MiB keeps up to five generations (`.1` to `.5`), and a row that cannot be written is held and written first by the next write instead of being lost. The screen shows an error as one line and, once per failing streak, that the log cannot be written; nothing else is printed. `HARVESTER_LOG_MIRROR` is removed; `HARVESTER_LOG_LEVEL` and `HARVESTER_LOG_COMPONENTS` still choose which records are written. A log left by an earlier version (`harvester.jsonl` and its `.lock`) is neither read nor removed.
- **Breaking: `harvester setup` no longer imports state from legacy locations.** It provisions conversion and refreshes the daemon; config, cache, OAuth, ask and conversion state are read only from harvester's own paths (`HARVESTER_CONFIG` or `${XDG_CONFIG_HOME:-$HOME/.config}/harvester/`, and `${XDG_STATE_HOME:-$HOME/.local/state}/harvester/`), and explicit cache or gateway state paths in the config remain in use. State still at a legacy location is no longer moved: copy it into those paths by hand before upgrading.
- `read` no longer fits its answer to an estimated token budget: each item shows its content up to `output.maxInlineChars` characters, as before, and the whole answer goes back uncut. An answer over the client's MCP output limit is the client's to handle; Claude Code saves it to a file and gives the model the path. The `[cut: ~N of ~M estimated tokens shown …]` line is gone.
- The `include_content: false` size line reads `size: {chars} chars`, without the `~{n} tokens` estimate.
- `harvester --json` results no longer carry `tokens`, and new artifacts carry no `token_count` frontmatter; an older artifact's `token_count` line is ignored.
