import assert from "node:assert/strict";
import {
	cpSync,
	mkdtempSync,
	readFileSync,
	rmSync,
	writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import {
	modelResolver,
	parseCatalog,
	proposals,
	report,
} from "../check-evidence.mjs";
import {
	buildEvidence,
	buildResolver,
	capabilityFromComposite,
	effortFromName,
	parseLiveBenchTable,
	parseTerminalBench,
	percentile,
} from "../lib/evidence.mjs";
import { aaEvidence } from "../lib/evidence-aa.mjs";
import { probeEvidence } from "../lib/evidence-probe.mjs";

const { models, sources, warnings } = buildEvidence();
const refreshFixture = fileURLToPath(
	new URL("./fixtures/refresh/", import.meta.url),
);
const fixtureDate = "2026-12-13";
const readJSON = (path) => JSON.parse(readFileSync(path, "utf8"));
const writeJSON = (path, value) => writeFileSync(path, JSON.stringify(value));
const copyFixture = (t, source) => {
	const path = mkdtempSync(join(tmpdir(), "router-capability-"));
	t.after(() => rmSync(path, { recursive: true }));
	cpSync(source, path, { recursive: true });
	return path;
};

test("only current inventory models reach catalog proposals and the guide report", () => {
	const efforts = readJSON(new URL("../report-efforts.json", import.meta.url));
	assert.deepEqual(Object.keys(models).sort(), Object.keys(efforts).sort());
	const resolve = modelResolver(models);
	for (const id of [
		"gpt-5.6",
		"gpt-6.2-astra",
		"claude-sonnet-5",
		"deepseek-chat",
		"MiniMax-M3.1-Flash",
	])
		assert.equal(resolve(id), null, id);
	for (const id of [
		"glm-5.4",
		"kimi-k3",
		"MiniMax-M4",
		"gemini-4-neon",
		"grok-4.7",
	])
		assert.deepEqual(models[id].capability, {}, id);
});

test("the copied benchmark rows retain their measured efforts and exact source provenance", () => {
	assert.deepEqual(warnings, []);
	const sol = models["gpt-6.2-sol"];
	assert.deepEqual(sol.capability, {
		max: { default: 2, code: 2, debug: 2, ops: 2 },
	});
	assert.equal(sol.scores.terminal_bench.max["terminal_bench.accuracy"], 61.52);
	assert.deepEqual(sol.provenance.max.ops, {
		sources: ["terminal_bench"],
		confidence: "low",
	});
	assert.ok(sol.scores.livebench.model);
	assert.deepEqual(models["gpt-6.3-astra"].capability, {});
	assert.ok(models["gpt-6.3-astra"].scores.livebench.model);
	assert.equal(sources.livebench.license, "CC-BY-4.0");
	assert.deepEqual(models["gpt-6-luna"].capability, {});
	assert.equal(
		models["deepseek-v4.1-flash-1017"].capability.high,
		undefined,
		"older V4 Flash is not V4.1-1017",
	);
	assert.equal(
		buildResolver(
			Object.entries(models).map(([key, row]) => ({ key, ...row })),
		)("other/gpt-6.2-sol"),
		null,
	);
	const snapshots = new Set();
	for (const row of Object.values(models)) {
		for (const [effort, values] of Object.entries(row.capability)) {
			for (const [activity, value] of Object.entries(values)) {
				assert.ok(Number.isInteger(value * 2) && value >= 0 && value <= 3);
				const origin = row.provenance[effort][activity];
				assert.ok(origin.sources.length && origin.confidence);
				for (const source of origin.sources) {
					assert.ok(row.scores[source][effort]);
					snapshots.add(sources[source].snapshot);
				}
			}
		}
	}
	for (const snapshot of snapshots) {
		assert.ok(readFileSync(new URL(`../data/${snapshot}`, import.meta.url)).length);
	}
});

test("refresh measures only eligible effort and revision, deduplicating aliases by newest submission", () => {
	const { models: refreshed, warnings } = buildEvidence({
		root: refreshFixture,
		date: fixtureDate,
	});
	assert.deepEqual(warnings, []);
	const astra = refreshed["gpt-6.3-astra"];
	assert.equal(astra.capability.max.code, 3);
	assert.equal(astra.scores.terminal_bench.none["terminal_bench.accuracy"], 99);
	assert.equal(astra.capability.none, undefined);
	assert.equal(
		refreshed["glm-5.3"].scores.terminal_bench.max["terminal_bench.accuracy"],
		61,
	);
	const flash = refreshed["deepseek-v4.1-flash-1017"];
	assert.equal(flash.scores.lmarena.high, undefined);
	assert.equal(flash.capability.high, undefined);
	assert.equal(flash.scores.lmarena.max["lmarena.text.overall"], 1500);
	assert.ok(flash.capability.max);
});

test("Arena keeps different revisions, merges exact aliases, and rejects conflicting duplicates", (t) => {
	const root = copyFixture(t, refreshFixture);
	const path = join(root, "lmarena/router-models.json");
	const snapshot = readJSON(path);
	snapshot.models[0].benchmarks[0].model_name = "DeepSeek-V4-Flash (Max)";
	snapshot.models[0].benchmarks.push({
		...snapshot.models[0].benchmarks[0],
		model_name: "DeepSeek-V4.1-Flash-20261017 (Preview, High)",
		score: 1800,
	});
	const glm = (routerId, config, category, score) => ({
		router_ids: [routerId],
		benchmarks: [{ model_name: "GLM-5.3 (Max)", config, category, score }],
	});
	snapshot.models.push({
		router_ids: ["deepseek-ai/DeepSeek-V4.1-Flash-1017[1m]"],
		benchmarks: [snapshot.models[0].benchmarks[1]],
	});
	writeJSON(path, snapshot);
	assert.equal(
		buildEvidence({ root, date: fixtureDate }).models["deepseek-v4.1-flash-1017"]
			.capability.max.default,
		2.5,
	);
	snapshot.models.push(
		{
			router_ids: ["glm-5.3[1m]"],
			benchmarks: [
				{
					model_name: "GLM-5.3 (Preview) (High)",
					config: "text",
					category: "overall",
					score: 1750,
				},
			],
		},
		glm("glm-5.3[1m]", "text", "overall", 1400),
		glm("zai/glm-5.3", "agent_capability", "code", 1450),
		glm("zai/glm-5.3", "text", "overall", 1400),
	);
	writeJSON(path, snapshot);
	const first = buildEvidence({ root, date: fixtureDate });
	assert.match(first.sources.lmarena.snapshot, /lmarena\/router-models.json$/);
	assert.ok(first.sources.lmarena.snapshot.includes(root.split("/").at(-1)));
	assert.equal(first.models["deepseek-v4.1-flash-1017"].capability.max.default, 2.5);
	assert.equal(first.models["glm-5.3"].scores.lmarena.high, undefined);
	assert.equal(first.models["glm-5.3"].capability.high, undefined);
	assert.deepEqual(first.models["glm-5.3"].scores.lmarena.max, {
		"lmarena.agent_capability.code": 1450,
		"lmarena.text.overall": 1400,
	});
	snapshot.models.reverse();
	for (const model of snapshot.models) model.benchmarks.reverse();
	writeJSON(path, snapshot);
	assert.deepEqual(
		buildEvidence({ root, date: fixtureDate }).models,
		first.models,
	);
	snapshot.models.push(glm("zai/glm-5.3", "text", "overall", 1300));
	writeJSON(path, snapshot);
	assert.throws(
		() => buildEvidence({ root, date: fixtureDate }),
		/conflicting scores/,
	);
});

test("calibration rounds an interpolated half-step boundary consistently", () => {
	assert.equal(
		capabilityFromComposite(
			[
				[0.4, 1],
				[0.8, 2],
			],
			0.5,
		),
		1.5,
	);
	assert.equal(
		capabilityFromComposite(
			[
				[0.4000000000000001, 1],
				[0.8000000000000002, 2],
			],
			0.5,
		),
		1.5,
	);
	assert.equal(
		capabilityFromComposite(
			[
				[0.4, 1],
				[0.8, 2],
			],
			0.49999,
		),
		1,
	);
});

test("conflicting provider-local IDs cannot replace an earlier identity", (t) => {
	const root = copyFixture(t, refreshFixture);
	const path = join(root, "models-dev.json");
	const snapshot = readJSON(path);
	snapshot.router_models.push({
		...snapshot.router_models[0],
		provider: "other",
		canonical_model_id: "other/different-revision",
	});
	for (const rows of [
		snapshot.router_models,
		[...snapshot.router_models].reverse(),
	]) {
		writeJSON(path, { ...snapshot, router_models: rows });
		assert.throws(
			() => buildEvidence({ root, date: fixtureDate }),
			/conflicting model records for deepseek-flash/,
		);
	}
});

test("refresh cannot add a canonical alias without an attested identity", (t) => {
	const root = copyFixture(t, refreshFixture);
	const refreshRoot = copyFixture(
		t,
		fileURLToPath(new URL("../data/2026-12-13/", import.meta.url)),
	);
	const path = join(refreshRoot, "models-dev.json");
	const refresh = readJSON(path);
	const successor = "deepseek/deepseek-v4.2-flash";
	refresh.models["deepseek-flash"].canonical_model_id = successor;
	writeJSON(path, refresh);
	const revised = buildEvidence({ root, date: fixtureDate, refreshRoot });
	assert.equal(modelResolver(revised.models)(successor), null);
	assert.ok(revised.models["deepseek-v4.1-flash-1017"].capability.max);
	assert.equal(
		modelResolver(revised.models)("openai/gpt-6.3-astra"),
		"gpt-6.3-astra",
	);
	assert.equal(modelResolver(revised.models)("openai/gpt-5.6-sol"), null);
});

test("calibration treats anchor gaps caused by rounding as ties", () => {
	const percentile = 0.1;
	assert.equal(
		capabilityFromComposite(
			[
				[percentile, 1],
				[(percentile * 3) / 3, 2],
			],
			0.5,
		),
		null,
	);
});

test("LiveBench merges alias metrics without depending on CSV order", (t) => {
	const refreshRoot = copyFixture(
		t,
		fileURLToPath(new URL("../data/2026-12-13/", import.meta.url)),
	);
	const path = join(refreshRoot, "livebench.csv");
	const rows = [
		"claude-haiku-5.5,60,",
		"claude-haiku-5-5,,70",
		"claude-haiku-5-5,60,",
	];
	for (const order of [rows, [...rows].reverse()]) {
		writeFileSync(path, ["model,coding,reasoning", ...order].join("\n"));
		const { models } = buildEvidence({ refreshRoot });
		assert.deepEqual(models["claude-haiku-5-5"].scores.livebench.model, {
			"livebench.coding": 60,
			"livebench.reasoning": 70,
		});
	}
	writeFileSync(
		path,
		["model,coding,reasoning", ...rows, "claude-haiku-5-5,61,"].join("\n"),
	);
	assert.throws(
		() => buildEvidence({ refreshRoot }),
		/livebench table: conflicting scores/,
	);
});

test("refreshed metadata applies without an alias addition and cannot change a canonical revision", (t) => {
	const refreshRoot = copyFixture(
		t,
		fileURLToPath(new URL("../data/2026-12-13/", import.meta.url)),
	);
	const path = join(refreshRoot, "models-dev.json");
	const refresh = readJSON(path);
	refresh.models["claude-haiku-5-5"] = {
		canonical_model_id: "anthropic/claude-haiku-5-5",
	};
	writeJSON(path, refresh);
	assert.deepEqual(
		buildEvidence({ refreshRoot }).models["claude-haiku-5-5"].capability,
		{},
	);
	refresh.models["deepseek-flash"].canonical_model_id = "deepseek/next-flash";
	writeJSON(path, refresh);
	assert.throws(
		() => buildEvidence({ refreshRoot }),
		/canonical model ID changed for deepseek-flash/,
	);
});

test("calibration confidence is calculated only for the activities a source rates", (t) => {
	const root = copyFixture(t, refreshFixture);
	const path = join(root, "models-dev.json");
	const baseline = readJSON(path);
	for (const [id, effort] of [
		["claude-haiku-5-5", "high"],
		["claude-opus-5-5", "xhigh"],
	]) {
		baseline.router_models.push({
			id,
			reasoning_options: [{ type: "effort", values: [effort] }],
		});
	}
	writeJSON(path, baseline);
	const terminalPath = join(root, "terminal-bench/rows.json");
	const tb = readJSON(terminalPath);
	for (const [model_id, reasoning_effort, m_accuracy, role] of [
		["ref", "high", 50, "reference"],
		["ref", "xhigh", 50, "reference"],
		["claude-haiku-5-5", "high", 30, "router"],
		["claude-opus-5-5", "xhigh", 80, "router"],
	])
		tb.rows.push({ model_id, reasoning_effort, m_accuracy, role });
	writeJSON(terminalPath, tb);
	const { models: calibrated } = buildEvidence({ root, date: fixtureDate });
	const cell = calibrated["claude-haiku-5-5"].provenance.high;
	assert.deepEqual(cell.code, {
		confidence: "high",
		sources: ["terminal_bench"],
	});
	assert.equal(cell.plan, undefined);
	assert.equal(calibrated["claude-haiku-5-5"].capability.high.code, 1);
	assert.equal(calibrated["claude-opus-5-5"].capability.xhigh.code, 3);
	const highRef = tb.rows.find(
		(row) => row.model_id === "ref" && row.reasoning_effort === "high",
	);
	const xhighRef = tb.rows.find(
		(row) => row.model_id === "ref" && row.reasoning_effort === "xhigh",
	);
	for (const [high, xhigh] of [
		[50, 90],
		[20, 50],
		[20, 90],
	]) {
		highRef.m_accuracy = high;
		xhighRef.m_accuracy = xhigh;
		writeJSON(terminalPath, tb);
		const revised = buildEvidence({ root, date: fixtureDate });
		assert.deepEqual(revised.models["claude-haiku-5-5"].capability, {});
		assert.equal(revised.models["claude-opus-5-5"].capability.xhigh, undefined);
		assert.ok(
			revised.warnings.includes(
				"terminal_bench: code anchors tie or reverse; no rating from this source",
			),
		);
	}
});

test("catalog proposals reuse one model across deployments and filter unsupported efforts", () => {
	const spec = (id, efforts, extra = {}) => ({ id, efforts, ...extra });
	const result = proposals(
		{
			models: {
				direct: spec("zai/glm-5.3", { max: {}, low: {} }),
				work: spec("zai-org/GLM-5.3[1m]", { max: {} }),
				fast: spec("zai-org/GLM-5.3-fast", { max: {} }),
				unknownFast: spec("zai-org/GLM-5.3-fast-preview", { max: {} }),
				codexWork: spec("codex-work/gpt-6.2-sol", { max: {} }),
				unknown: spec("new-model", { max: {} }),
				declared: spec("glm-5.3", { max: {} }, { capability: {} }),
				sonnet: spec("claude-sonnet-5-5", { high: {} }),
				unsupported: spec("glm-5.3", { low: {} }),
			},
		},
		models,
	);
	assert.deepEqual(result, {
		direct: models["glm-5.3"].capability,
		work: models["glm-5.3"].capability,
		fast: models["glm-5.3"].capability,
		codexWork: models["gpt-6.2-sol"].capability,
		sonnet: { high: models["claude-sonnet-5-5"].capability.high },
	});
	assert.equal(result.work.max.plan, 2);
	assert.equal(result.work.max.code, 1.5);
	assert.throws(
		() =>
			modelResolver({ a: { aliases: ["same"] }, b: { aliases: ["same[1m]"] } }),
		/Ambiguous model ID/,
	);
});

test("catalog proposal parsing rejects duplicate decoded keys in each object", () => {
	const valid = { m: [{ id: 1 }, { id: 2 }], text: '\\"{[' };
	assert.deepEqual(parseCatalog(JSON.stringify(valid)), valid);
	for (const catalog of [
		'{"models":{"a":{},"a":{}}}',
		'{"models":{"a":{"id":"a","\\u0069d":"b"}}}',
		'{"models":{"a":{"efforts":{"high":{},"high":{}}}}}',
	])
		assert.throws(() => parseCatalog(catalog), /Duplicate catalog key/);
});

test("table distinguishes an explicit zero from missing measured activity cells", () => {
	const table = report(
		{
			m: {
				aliases: [],
				capability: { low: { default: 0 } },
				provenance: { low: {} },
			},
		},
		{ m: "low" },
	);
	assert.match(table, /\| `m` \| low \| 0 \| — \|/);
});

test("benchmark parsers fail on a missing column and skip malformed cells", () => {
	assert.throws(
		() => parseTerminalBench({ fields: ["model_id"], rows: [] }),
		/m_accuracy/,
	);
	assert.throws(
		() => parseLiveBenchTable("coding,model\n1,x"),
		/no model column/,
	);
	assert.deepEqual(
		parseLiveBenchTable("model,coding,reasoning\nx,,80\n").rows,
		[{ id: "x", scores: { "livebench.reasoning": 80 } }],
	);
	assert.equal(percentile([1, 2, 2, 3], 2), 0.5);
	assert.equal(capabilityFromComposite([[0.5, 2]], 0.5), 2);
	assert.equal(capabilityFromComposite([[0, 1]], 0), 1);
	assert.equal(capabilityFromComposite([[1, 1]], 1), 1);
	assert.equal(effortFromName("Model (Max, High)"), null);
	assert.equal(effortFromName("Model (High, Max)"), null);
	assert.equal(effortFromName("Model (Preview, High)"), null);
	assert.equal(effortFromName("Model (High, Default Fallback)"), "high");
});

const aaRow = (name, value, creator = "Anthropic") => ({
	name,
	model_creator: { name: creator },
	evaluations: { artificial_analysis_intelligence_index: value },
});

test("private AA import requires calibration and explicit, unambiguous model and effort", () => {
	const anchors = [
		aaRow("Claude Haiku 5.5 (High)", 20),
		aaRow("Claude Opus 5.5 (Medium, Default Fallback)", 40),
		aaRow("Claude Opus 5.5 (Xhigh)", 60),
	];
	assert.throws(
		() => aaEvidence(anchors.slice(1), models),
		/no usable policy calibration/,
	);
	const sol = aaRow("GPT-6.2 Sol (High)", 50, "OpenAI");
	const entries = aaEvidence(
		[
			...anchors,
			sol,
			aaRow("GPT-6.2 Sol", 60, "OpenAI"),
			aaRow("GPT-6.2 Sol (Preview, Max)", 60, "OpenAI"),
			aaRow("GPT-6.2 Sol+ (High)", 60, "OpenAI"),
		],
		models,
	);
	assert.deepEqual(Object.keys(entries["gpt-6.2-sol"]), ["high"]);
	assert.equal(entries["gpt-6.2-sol"].high.capability.plan, 2.5);
	assert.equal(entries["gpt-6.2-sol"].high.capability.code, undefined);
	assert.equal(
		aaEvidence([...anchors, sol, sol], models)["gpt-6.2-sol"],
		undefined,
	);
});

test("saved probes ignore absent efforts and launch errors; insufficient measurements stay unknown", () => {
	const row = {
		model: "zai-org/GLM-5.3",
		effort: "max",
		activity: "code",
		tier: "low",
		passed: true,
	};
	const index = modelResolver(models);
	assert.throws(
		() => probeEvidence([{ ...row, effort: "bogus" }], index),
		/Invalid probe row/,
	);
	assert.equal(
		probeEvidence([row], index)["glm-5.3"].max.code.capability,
		null,
	);
	const result = probeEvidence(
		[row, row, row, { ...row, passed: null }, { ...row, effort: null }],
		index,
	)["glm-5.3"];
	assert.deepEqual(Object.keys(result), ["max"]);
	const cell = result.max.code;
	assert.equal(cell.attempts, 3);
	assert.equal(cell.capability, 1);
});

test("no bundled rating follows the moving deepseek-flash name", () => {
	const resolve = modelResolver(models);
	for (const id of [
		"deepseek-flash",
		"deepseek-flash[1m]",
		"deepseek/deepseek-flash",
	])
		assert.equal(resolve(id), null, id);
	for (const id of [
		"deepseek-ai/DeepSeek-V4.1-Flash-1017[1m]",
		"deepseek/deepseek-v4.1-flash-1017",
		"deepseek-v4.1-flash-1017",
	])
		assert.equal(resolve(id), "deepseek-v4.1-flash-1017", id);
	assert.ok(models["deepseek-v4.1-flash-1017"].capability.max);
	const declared = { max: { default: 2 } };
	const catalog = {
		models: {
			moving: { id: "deepseek-flash", efforts: { max: {} } },
			declared: {
				id: "deepseek-flash",
				efforts: { max: {} },
				capability: declared,
			},
			pinned: {
				id: "deepseek-ai/DeepSeek-V4.1-Flash-1017",
				efforts: { max: {} },
			},
		},
	};
	assert.deepEqual(Object.keys(proposals(catalog, models)), ["pinned"]);
});

test("Claude 5.6 is inventoried without a rating and accepted by private AA import", () => {
	for (const id of ["claude-opus-5-6", "claude-sonnet-5-6"])
		assert.deepEqual(models[id]?.capability, {}, id);
	const entries = aaEvidence(
		[
			aaRow("Claude Haiku 5.5 (High)", 20),
			aaRow("Claude Opus 5.5 (Medium, Default Fallback)", 40),
			aaRow("Claude Opus 5.5 (Xhigh)", 60),
			aaRow("Claude Opus 5.6 (High)", 50),
			aaRow("Claude Sonnet 5.6 (High)", 40),
		],
		models,
	);
	assert.ok(entries["claude-opus-5-6"].high);
	assert.ok(entries["claude-sonnet-5-6"].high);
});
