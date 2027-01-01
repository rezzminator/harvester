import assert from "node:assert/strict";
import { chmodSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, unlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import harvester, { gaps, LEADS, parse, reason, RESEARCH, sort, start, TEXT, withoutDigger } from "./index.ts";

const AGENTS = join(import.meta.dirname, "agents");
const agents = new Map(readdirSync(AGENTS).map(file => [file.replace(/\.md$/, ""), readFileSync(join(AGENTS, file), "utf8")]));

/** What the extension registers, over a harvester that answers `read` with `answer`. */
function load(answer: string, options: { missing?: boolean; exec?: Function } = {}) {
	const home = mkdtempSync(join(tmpdir(), "harvester-omp-"));
	const binary = join(home, "bin/harvester");
	mkdirSync(join(home, "bin"));
	writeFileSync(join(home, "answer"), answer);
	writeFileSync(
		binary,
		`#!${process.execPath}
const lines = require("readline").createInterface({ input: process.stdin });
lines.on("line", line => {
	const { id } = JSON.parse(line);
	const text = require("fs").readFileSync(${JSON.stringify(join(home, "answer"))}, "utf8");
	if (id) console.log(JSON.stringify({ jsonrpc: "2.0", id, result: id === 2 ? { content: [{ type: "text", text }] } : {} }));
});
`,
	);
	chmodSync(binary, 0o755);
	if (options.missing) unlinkSync(binary);
	const handlers = new Map<string, Function>();
	const tools = new Map<string, any>();
	const schema: any = new Proxy(() => schema, { get: () => schema });
	const before = process.env.HARVESTER_HOME;
	process.env.HARVESTER_HOME = home;
	harvester({ zod: schema, exec: options.exec, on: (event: string, handler: Function) => handlers.set(event, handler), registerTool: (tool: { name: string }) => tools.set(tool.name, tool) } as never);
	if (before === undefined) delete process.env.HARVESTER_HOME;
	else process.env.HARVESTER_HOME = before;
	return { home, handlers, tools };
}

const roster = "Agents:\n- `rr`: maps an area\n- `sub-rr`: digs for rr\n- `task`: anything";
const cut = "Agents:\n- `rr`: maps an area\n- `task`: anything";

test("sub-rr is listed to the agents that lead it and to nobody else", () => {
	const { handlers } = load("");
	const seen = (name: string) =>
		(handlers.get("before_provider_request")!({ payload: { tools: [{ name: "task", description: roster }] } }, { agent: { name } }) as any).tools[0].description;
	for (const name of LEADS) assert.equal(seen(name), roster);
	for (const name of ["main", "task", "rr-mini", "sub-rr"]) assert.equal(seen(name), cut);
});

test("the list loses its line in each provider's form of a tool, and other tools keep their text", () => {
	const other = { name: "read", description: roster };
	assert.deepEqual(withoutDigger({ model: "m", tools: [{ name: "_task", description: roster }, other] }), {
		model: "m",
		tools: [{ name: "_task", description: cut }, other],
	});
	assert.deepEqual(withoutDigger({ tools: [{ type: "function", function: { name: "task", description: roster } }] }), {
		tools: [{ type: "function", function: { name: "task", description: cut } }],
	});
	assert.deepEqual(withoutDigger({ messages: [] }), { messages: [] });
});

test("the leads are the agents that may spawn sub-rr, and every agent file is a research agent", () => {
	const leads = [...agents].filter(([, text]) => /^spawns: .*\bsub-rr\b/m.test(text)).map(([name]) => name);
	assert.deepEqual(leads.sort(), [...LEADS].sort());
	assert.deepEqual([...agents.keys()].sort(), [...RESEARCH].sort());
	for (const [name, text] of agents) assert.match(text, new RegExp(`^---\nname: ${name}\n`));
});

test("rr-pro differs from rr only in name, description, model and budget", () => {
	const common = (name: string) => agents.get(name)!.replace(/^(name|description|model): .*$/gm, "$1").replace(/^## Budget\n[^]*?(?=^## )/m, "");
	assert.notEqual(common("rr"), agents.get("rr"));
	assert.equal(common("rr-pro"), common("rr"));
});

test("omp's coding rules leave the prompts of the research agents alone", () => {
	const { handlers } = load("");
	const systemPrompt = ["You are omp's trusted coding assistant.\n# Engineering", "Role"];
	const prompt = (name: string) => handlers.get("before_agent_start")!({ systemPrompt }, { agent: { name } });
	for (const name of RESEARCH) assert.deepEqual(prompt(name), { systemPrompt: [TEXT.rules, "Role"] });
	for (const name of ["main", "task", "scout"]) assert.equal(prompt(name), undefined);
});

test("harvest shows each text's start, and an ask that gets no answer still gives the file", async () => {
	const saved = join(mkdtempSync(join(tmpdir(), "harvester-text-")), "a.md");
	writeFileSync(saved, "---\nurl: x\n---\n\nThe text.\n");
	const { tools } = load(`=== [1/2] https://a.example\n${saved}\n\n=== [2/2] https://b.example\nerror: HTTP 404.`);
	const run = (ask?: string) =>
		tools.get("harvest").execute("1", { sources: ["https://a.example", "https://b.example"], ask }, undefined, undefined, { cwd: tmpdir(), models: { resolve: () => undefined } });
	const failed = "\n\n=== https://b.example\nfailed: HTTP 404.";
	assert.deepEqual(await run(), { content: [{ type: "text", text: `=== https://a.example\n${saved}\n\nThe text.${failed}` }] });
	assert.deepEqual(await run("What?"), {
		content: [{ type: "text", text: `=== https://a.example\n${saved}\n\nfailed: omp has no haiku model to answer with${failed}` }],
	});
});

test("an absent binary warns in the UI without registering tools; one lost later names the repair", async () => {
	const { handlers, tools } = load("", { missing: true });
	assert.equal(tools.size, 0);
	const warnings: string[] = [];
	const ui = { notify: (message: string) => warnings.push(message) };
	handlers.get("session_start")!({}, { hasUI: false, ui });
	assert.equal(warnings.length, 0);
	handlers.get("session_start")!({}, { hasUI: true, ui });
	assert.match(warnings[0]!, /libexec\/harvester version.*restart omp/);
	const loaded = load("");
	unlinkSync(join(loaded.home, "bin/harvester"));
	for (const tool of loaded.tools.values()) {
		const result = await tool.execute("1", {}, undefined, undefined, { cwd: tmpdir() });
		assert.equal(result.isError, true);
		assert.match(result.content[0].text, /libexec\/harvester version/);
	}
});

test("one unreadable cache entry does not hide a successful sibling; an error with a path is not a success", async () => {
	const dir = mkdtempSync(join(tmpdir(), "harvester-text-"));
	const good = join(dir, "a.md");
	writeFileSync(good, "Useful text.");
	const run = (answer: string) => load(answer).tools.get("harvest").execute("1", { sources: ["PMC1", "PMC2"] }, undefined, undefined, { cwd: dir });
	const missing = `=== [1/2] PMC1\n${join(dir, "gone.md")}\n\n=== [2/2] PMC2\n${good}`;
	const mixed = await run(missing);
	assert.equal(mixed.isError, undefined);
	assert.match(mixed.content[0].text, /failed: cannot read saved text[^]*Useful text\./);
	assert.equal((await run(`${missing}\nerror: empty extraction`)).isError, true);
	const refused = await run("error: this is a local path; put it in files.");
	assert.equal(refused.isError, true);
	assert.match(refused.content[0].text, /^failed: .*`read`/);
});

test("find_works distinguishes partial catalogues from empty results and translates failed searches", async () => {
	const find = (stdout: string, stderr = "") => {
		const { tools } = load("", { exec: async () => ({ stdout, stderr, code: stderr ? 1 : 0 }) });
		return tools.get("find_works").execute("1", { query: "title" }, undefined, undefined, { cwd: tmpdir() });
	};
	const result = await find(JSON.stringify({ sources: [
		{ source: "A", status: "partial" }, { source: "B", status: "failed" },
		{ source: "C", status: "timed_out", error: "not waited for: the core sources had answered" },
	] }));
	assert.match(result.content[0].text, /A \(partial\).*B \(failed\)/);
	assert.doesNotMatch(result.content[0].text, /Nothing found|C \(/);
	await assert.rejects(find("", "every source failed; retry later or read an exact identifier with `read` (publications)"), /every source failed.*`harvest`/);
});

test("a text longer than the room ends on a whole line and names where to go on", () => {
	assert.equal(start("one\ntwo\nthree\n", "/t.md", 8), `one\ntwo\n${TEXT.more("/t.md", 3, 3)}`);
	assert.equal(start("a very long line\n", "/t.md", 6), `a very\n${TEXT.more("/t.md", 1, 1)}`);
});

test("harvester's words are turned into the ones omp's model can use", () => {
	assert.deepEqual(sort(["https://a.example/x", "https://doi.org/10.1/x", "PMC1"]), { urls: ["https://a.example/x"], publications: ["https://doi.org/10.1/x", "PMC1"] });
	assert.equal(reason("Blocked. Use search_web to find another copy."), "Blocked. Use web_search to find another copy.");
	assert.match(reason("this is a local path; put it in files."), /Use `read`/);
	assert.match(reason("this looks like a title; find it with `search_literature`, then put its handle in publications."), /find_works.*harvest.*sources/);
	assert.doesNotMatch(gaps(["Latin by default — pass ocr_language to read it in another script"]), /ocr_language/);
	assert.equal(gaps(["no figures", "PDF page 1: layout", "PDF page 1: words", "PDF page 2: layout"]), `no figures; ${TEXT.layout(2)}`);
	assert.deepEqual(parse("=== [1/1] PMC1\n/t.md\npartial: no figures"), { head: "=== PMC1", path: "/t.md", error: undefined, lacks: "no figures" });
});
