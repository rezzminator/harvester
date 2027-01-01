// Harvester for omp: the sources omp's own `read` cannot get, and the research agents beside this file in agents/.
// `harvest` reads the sources, or with `ask` has a small model answer from them; `find_works` finds papers and books.
// omp's `read` and `web_search` cover ordinary pages, local files, scans and web search, so harvester's own tools for those stay out.
//
// The agents are written for omp and are the source of every other engine's. Two things a definition cannot say are done
// here: `sub-rr` is listed only to the agents that lead it, and omp's rules for writing code leave the prompts of the
// research agents, which write none.
//
// TEXT is every word this file puts before a model beside harvester's results. Harvester's errors name its Claude Code
// tools; `reason` translates that guidance for omp.
//
// Without harvester on this machine the two tools are missing.

import { spawn } from "node:child_process";
import { existsSync } from "node:fs";
import { readFile } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";

/** Characters of text one answer shows, shared by its sources. The rest is read from the file. */
const SHOWN = 24_000;
const MOST = 10;

export const TEXT = {
	harvest:
		"Get the full text of a source `read` cannot: a paper or book, where `read` finds only the abstract; a page that blocks `read` or whose comment thread `read` cuts short. It can take minutes, so take `read` first for an ordinary page, and for an arXiv paper `read` arxiv.org/pdf/{id}. Each text is saved to a file; you get its path and its start.",
	asks: " With `ask`, answers it against each source using a small fast model, instead of returning the text.",
	sources: "Each a DOI, PMID, PMCID, ISBN or URL. For a paper, its id gets more than its publisher's page.",
	ask: "The prompt to run on the fetched content",
	/** What the small model gets. */
	page: (text: string, ask: string) =>
		`\nWeb page content:\n---\n${text}\n---\n\n${ask}\n\nProvide a concise response based on the content above. Include relevant details, code examples, and documentation excerpts as needed.\n`,
	find: "Find papers and books by title or topic. Gives the id `harvest` takes.",
	query: "A title, or words from it, an author, a topic.",
	more: (path: string, line: number, last: number) => `[Lines ${line}-${last} are not shown. Go on with read ${path}:${line}-:raw]`,
	gaps: "missing or uncertain: ",
	layout: (pages: number) => `text or layout may be missing on ${pages} PDF ${pages === 1 ? "page" : "pages"}; see the saved file's converter notes`,
	failed: "failed: ",
	none: "Nothing found.",
	incomplete: (names: string) => `Results may be incomplete: ${names}. Retry later for missing works.`,
	missing: (binary: string) => `harvest and find_works unavailable: ${binary} is missing. Run libexec/harvester version from the installed harvester plugin directory, then restart omp.`,
	local: "This is a local path. Use `read` on the file.",
	title: "Find the title with `find_works`, then pass its handle in `harvest` sources.",
	invalid: "Give `harvest` a URL, publication identifier or `find_works` handle.",
	unreadable: (message: string) => `cannot read saved text: ${message}. Try \`read\` on the original URL or find another copy.`,
	/** Stands in the research agents' prompts for omp's rules for writing code. */
	rules: "A page or output longer than the tool shows is saved in full: its result names a `local://{n}.log`, which `read` pages with `:N-M`.\nSend independent calls together in one message.\n<system-reminder> and other XML tags in a user message come from the harness.",
};

/** The model that answers an `ask`: omp resolves the name to the newest Haiku it can use. */
const READER = "haiku";
const EFFORT = "medium";

/** The agents that lead `sub-rr`, the only ones that see it in their list of agents. */
export const LEADS: readonly string[] = ["rr", "rr-pro"];
export const RESEARCH: readonly string[] = [...LEADS, "rr-mini", "sub-rr"];
/** How the block of omp's prompt with its rules for writing code begins. */
const CODING = "You are omp's trusted coding assistant";

// The parts of omp's extension API this file uses. omp ships no types an installed file can import.
type Schema = { describe(text: string): Schema; min(n: number): Schema; max(n: number): Schema; optional(): Schema };
type Result = { content: { type: "text"; text: string }[]; isError?: boolean };
type Ran = { stdout: string; stderr: string; code: number };
type Reply = { content: { type: string; text?: string }[]; stopReason: string; errorMessage?: string };
type Ctx = {
	cwd: string;
	models: { resolve(name: string): object | undefined };
	modelRegistry: { resolver(model: object): unknown };
};
type Tool = { name?: string; description?: string; function?: Tool };
type Agent = { agent: { name: string } };
type Api = {
	zod: { object(shape: Record<string, Schema>): unknown; array(item: Schema): Schema; string(): Schema };
	exec(command: string, args: string[], options: { signal?: AbortSignal; cwd: string }): Promise<Ran>;
	on(event: "session_start", handler: (event: unknown, ctx: { hasUI: boolean; ui: { notify(text: string, type: "warning"): void } }) => void): void;
	on(event: "before_agent_start", handler: (event: { systemPrompt: string[] }, ctx: Agent) => { systemPrompt: string[] } | undefined): void;
	on(event: "before_provider_request", handler: (event: { payload: unknown }, ctx: Agent) => unknown): void;
	registerTool(tool: {
		name: string; label: string; description: string; parameters: unknown; loadMode: "essential"; approval: "read";
		execute(id: string, params: never, signal: AbortSignal | undefined, update: unknown, ctx: Ctx): Promise<Result>;
	}): void;
};
type Sources = { urls: string[]; publications: string[] };
type Found = {
	candidates?: { handle: string; title: string; authors?: string; year?: number; type?: string; open_access?: boolean }[];
	sources?: { source: string; status: string; error?: string }[];
};

const say = (text: string, isError = false): Result => ({ content: [{ type: "text", text }], ...(isError && { isError }) });

/** Only rewrite harvester's diagnostics, never the source text. */
export function reason(error: string): string {
	if (error.includes("put it in files")) return TEXT.local;
	if (error.includes("this looks like a title")) return TEXT.title;
	if (error.includes("Give read a web URL in urls") || error.includes("put it in publications") || error.includes("urls takes http(s)")) return TEXT.invalid;
	return error
		.replaceAll(/`?read`? \(files\)/g, "`read`")
		.replaceAll(/`?read`? (?:\((?:urls|publications)\)|in publications)/g, "`harvest`")
		.replaceAll("read an exact identifier with `harvester`", "read an exact identifier with `harvest`")
		.replaceAll("search_literature", "find_works")
		.replaceAll("search_web", "web_search")
		.replaceAll(/ (?:Save the file|Download it) with `?download_file`?[^.]*\./g, " Try another copy.")
		.replaceAll(/`?download_file`?/g, "the harvester CLI's `download-file` command");
}

const ocrHint = " — pass ocr_language to read it in another script";

/** What a text lacks. The converter reports each PDF page by itself; those become one count. */
export function gaps(all: readonly string[]): string {
	const pages = new Set<string>();
	const rest = all.filter(gap => {
		const page = /^PDF page (\d+): /.exec(gap)?.[1];
		if (page) pages.add(page);
		return !page;
	});
	if (pages.size) rest.push(TEXT.layout(pages.size));
	return rest.join("; ").replaceAll(ocrHint, "");
}

/** The lines of a saved text and the first one past harvester's own header. */
function text(saved: string): { lines: string[]; from: number } {
	const lines = saved.trimEnd().split("\n");
	let from = 0;
	if (lines[0] === "---") from = lines.indexOf("---", 1) + 1;
	while (from < lines.length && (!lines[from]!.trim() || lines[from]!.startsWith("_Converter gap: "))) from++;
	return { lines, from };
}

/** The start of a saved text, whole lines within `room`, past harvester's own header, and how to go on. */
export function start(saved: string, path: string, room: number): string {
	const { lines, from } = text(saved);
	if (lines[from]?.startsWith("_Converter note: OCR read page(s) ")) lines[from] = lines[from]!.replace(ocrHint, "");
	let to = from;
	for (let used = 0; to < lines.length; to++) {
		used += lines[to]!.length + 1;
		if (used > room) break;
	}
	if (to === lines.length) return lines.slice(from).join("\n");
	// A first line longer than the room is shown cut, and read again whole from the file.
	const shown = to > from ? lines.slice(from, to).join("\n") : lines[from]!.slice(0, room);
	return `${shown}\n${TEXT.more(path, to + 1, lines.length)}`;
}

/** Sorts sources into the inputs of harvester's `read`: a link to a DOI is the work, not a page. */
export function sort(sources: readonly string[]): Sources {
	const page = (source: string) => /^https?:/i.test(source) && !/^https?:\/\/(dx\.)?doi\.org\//i.test(source);
	return { urls: sources.filter(page), publications: sources.filter(source => !page(source)) };
}

/** One call of harvester's MCP server, as Claude Code makes it: its daemon works on all sources at once and keeps its converters warm. */
function call(binary: string, args: object, signal: AbortSignal | undefined, cwd: string): Promise<string> {
	return new Promise((done, fail) => {
		const server = spawn(binary, ["mcp"], { cwd, signal, stdio: ["pipe", "pipe", "pipe"] });
		let diagnostic = "";
		createInterface({ input: server.stderr }).on("line", line => {
			if (line.startsWith("harvester:") || line.startsWith("harvester mcp:")) diagnostic = line;
		});
		const send = (message: object) => server.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", ...message })}\n`);
		server.on("error", fail);
		server.stdin.on("error", fail);
		server.on("close", (code, killed) => fail(new Error(reason(diagnostic || `harvester mcp: exit ${killed ?? code}`))));
		createInterface({ input: server.stdout }).on("line", line => {
			const { id, result, error } = JSON.parse(line) as {
				id?: number; result?: { content?: { text?: string }[] }; error?: { message: string };
			};
			if (error) fail(new Error(reason(error.message)));
			else if (id === 1) {
				send({ method: "notifications/initialized" });
				send({ id: 2, method: "tools/call", params: { name: "read", arguments: args } });
				return;
			} else if (id === 2) done((result?.content ?? []).map(block => block.text ?? "").join("\n\n"));
			else return;
			server.stdin.end();
			server.kill();
		});
		send({ id: 1, method: "initialize", params: { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "omp", version: "1" } } });
	});
}

/** A block of harvester's answer: `=== [n/N] {source}`, then its file and what it lacks, or its error. */
export function parse(block: string): { head: string; path?: string; error?: string; lacks?: string } {
	if (!block.startsWith("=== ")) return { head: "", error: block.replace(/^error: /, "") || "no text" };
	const [head = "", ...lines] = block.split("\n");
	const after = (label: string) => lines.find(line => line.startsWith(label))?.slice(label.length);
	return {
		head: head.replace(/\[\d+\/\d+\] /, ""), path: lines.find(line => line.startsWith("/")),
		error: after("error: "), lacks: after("partial: "),
	};
}

/** The small model's answer to `ask` from one whole saved text. The call stands alone, so its prompt is not cached. */
async function answer(saved: string, ask: string, signal: AbortSignal | undefined, ctx: Ctx): Promise<string> {
	const model = ctx.models.resolve(READER);
	if (!model) throw new Error(`omp has no ${READER} model to answer with`);
	// Only omp has this module: a static import would keep the file's own tests from loading it.
	const { completeSimple } = (await import("@oh-my-pi/pi-ai" as string)) as {
		completeSimple(model: object, context: object, options: object): Promise<Reply>;
	};
	const { lines, from } = text(saved);
	const reply = await completeSimple(
		model,
		{ messages: [{ role: "user", content: TEXT.page(lines.slice(from).join("\n"), ask), timestamp: Date.now() }] },
		{ apiKey: ctx.modelRegistry.resolver(model), reasoning: EFFORT, oneOff: true, cacheRetention: "none", signal },
	);
	signal?.throwIfAborted();
	const said = reply.content.map(block => (block.type === "text" ? (block.text ?? "") : "")).join("").trim();
	if (reply.stopReason === "error" || !said) throw new Error(reply.errorMessage ?? "the model gave no answer");
	return said;
}

/** `payload` without the `sub-rr` line in the list of agents its `task` tool carries. */
export function withoutDigger(payload: unknown): unknown {
	const { tools } = (payload ?? {}) as { tools?: Tool[] };
	if (!Array.isArray(tools)) return payload;
	const cut = (tool: Tool): Tool => {
		if (tool.function) return { ...tool, function: cut(tool.function) };
		if (!/^_?task$/.test(tool.name ?? "") || !tool.description) return tool;
		return { ...tool, description: tool.description.replace(/^- `sub-rr`.*\n?/m, "") };
	};
	return { ...(payload as object), tools: tools.map(cut) };
}

export default function (pi: Api) {
	pi.on("before_provider_request", ({ payload }, { agent }) => (LEADS.includes(agent.name) ? payload : withoutDigger(payload)));
	pi.on("before_agent_start", ({ systemPrompt }, { agent }) =>
		RESEARCH.includes(agent.name)
			? { systemPrompt: systemPrompt.map(block => (block.startsWith(CODING) ? TEXT.rules : block)) }
			: undefined,
	);
	const binary = join(process.env.HARVESTER_HOME || join(homedir(), ".local/share/harvester"), "bin/harvester");
	if (!existsSync(binary)) {
		pi.on("session_start", (_event, ctx) => {
			if (ctx.hasUI) ctx.ui.notify(TEXT.missing(binary), "warning");
		});
		return;
	}

	pi.registerTool({
		name: "harvest", label: "Harvest", description: TEXT.harvest + TEXT.asks, loadMode: "essential", approval: "read",
		parameters: pi.zod.object({
			sources: pi.zod.array(pi.zod.string()).min(1).max(MOST).describe(TEXT.sources),
			ask: pi.zod.string().optional().describe(TEXT.ask),
		}),
		async execute(_id, { sources, ask }: { sources: string[]; ask?: string }, signal, _update, ctx) {
			if (!existsSync(binary)) return say(TEXT.missing(binary), true);
			const read = await call(binary, { ...sort(sources), include_content: false }, signal, ctx.cwd);
			const items = read.split(/\n\n(?==== \[\d+\/\d+\] )/).map(parse);
			const got = items.filter(item => item.path && !item.error).length;
			let readable = 0;
			const room = Math.floor(SHOWN / Math.max(got, 1));
			const blocks = await Promise.all(
				items.map(async ({ head, path, error, lacks }) => {
					if (error || !path) return `${head ? head + "\n" : ""}${TEXT.failed}${reason(error ?? "no text")}`;
					const missing = lacks ? `${TEXT.gaps}${gaps(lacks.split("; "))}\n` : "";
					let saved: string;
					try {
						saved = await readFile(path, { encoding: "utf8", signal });
					} catch (failure) {
						signal?.throwIfAborted();
						return `${head}\n${TEXT.failed}${TEXT.unreadable((failure as Error).message)}`;
					}
					readable++;
					if (!ask) return `${head}\n${path}\n${missing}\n${start(saved, path, room)}`;
					// The text is saved all the same, so a failed answer costs neither it nor the other sources' answers.
					const said = await answer(saved, ask, signal, ctx).catch((failure: Error) => {
						signal?.throwIfAborted();
						return TEXT.failed + failure.message;
					});
					return `${head}\n${path}\n${missing}\n${said}`;
				}),
			);
			return say(blocks.join("\n\n"), !readable);
		},
	});

	pi.registerTool({
		name: "find_works", label: "Find works", description: TEXT.find, loadMode: "essential", approval: "read",
		parameters: pi.zod.object({ query: pi.zod.string().describe(TEXT.query) }),
		async execute(_id, { query }: { query: string }, signal, _update, { cwd }) {
			if (!existsSync(binary)) return say(TEXT.missing(binary), true);
			// `--` keeps a query that starts with a dash from being read as a flag.
			const ran = await pi.exec(binary, ["search", "--json", "--", query], { signal, cwd });
			signal?.throwIfAborted();
			if (ran.code !== 0 || !ran.stdout.trim()) throw new Error(reason(ran.stderr.trim().split("\n").at(-1) || `harvester: exit ${ran.code}`));
			const { candidates, sources } = JSON.parse(ran.stdout) as Found;
			// harvester stops waiting for side catalogues once the main ones answered; that is no failure.
			const incomplete = (sources ?? [])
				.filter(({ status, error }) => status !== "answered" && !error?.startsWith("not waited for"))
				.map(({ source, status }) => `${source} (${status})`);
			const lines = (candidates ?? []).map(work =>
				[work.handle, work.title, work.authors, work.year, work.type, work.open_access && "open access"].filter(Boolean).join(" · "),
			);
			if (incomplete.length) lines.push(TEXT.incomplete(incomplete.join(", ")));
			if (!lines.length) lines.push(TEXT.none);
			return say(lines.join("\n"));
		},
	});
}
