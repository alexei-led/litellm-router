// Builds benchmark-derived capability from the committed snapshots under data/<date>/.
//
// Capability is a benchmark-derived policy prior, never measured task adequacy. Only a (model, effort) cell a source
// measured becomes capability; unknown stays unknown and nothing is interpolated across efforts. For each source:
//
//   1. Each metric becomes a percentile (midrank, 0..1) over the measured reference models in that snapshot. The
//      Terminal-Bench marks its reference rows. LMArena contains only router models, so every measured model
//      there is the population.
//   2. An activity composite is the fixed weighted mean below over the metrics the cell measured. A missing metric is
//      left out and the remaining weights are renormalized, so a source never contributes a zero for a metric it does
//      not publish. `review` and `docs` are deliberately weak cells: the sources have no direct suite for them.
//   3. The composite maps to the router's 0..3 half-step scale through anchors taken from the router's policy seeds
//      (Haiku 5.5 high = 1, Opus 5.5 medium = 2, Opus 5.5 xhigh = 3), but only where that source measured the exact
//      cell. With two or more anchors the map is piecewise linear through them. With one anchor, add synthetic
//      endpoints at percentiles 0 and 1, except where the measured anchor already occupies an endpoint. With none,
//      use the linear 0..3 fallback. Both fallback cases carry confidence `low`. Tied or reversed measured anchors
//      invalidate the source calibration for that activity.
//   4. A cell several sources measured takes the mean of their mapped values, rounded to a half-step, and the weakest
//      contributor's confidence, because the merged value depends on every input.
//
// The bundled effort-specific snapshots do not measure two anchor cells, so all bundled ratings are `low` confidence.
//
// LiveBench is model-level, so it supplies raw scores only. Target catalogs require explicit neutral efforts.
// models.dev supplies identity and effort metadata, not a serving deployment guarantee or a score.
import { readFileSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const LIB_DIR = dirname(fileURLToPath(import.meta.url));
const SNAPSHOT_BASE = resolve(LIB_DIR, "..", "data");

export const SNAPSHOT = "2026-11-22";
const REFRESH = "2026-12-13";
export const EFFORTS = ["none", "low", "medium", "high", "xhigh", "max"];
export const ACTIVITIES = [
	"default",
	"code",
	"debug",
	"explore",
	"plan",
	"review",
	"ops",
	"docs",
];
const SOURCE_ORDER = ["livebench", "lmarena", "terminal_bench"];
const CONFIDENCE = { low: 0, medium: 1, high: 2 };

// One table, reviewed with the data. Weights compare evidence inside one activity; they are not percentages of task
// adequacy. A source that publishes a metric not listed here still keeps it in `scores`, but it does not move a
// capability. Learn more than one source's metrics only after normalizing each metric to its own percentile.
export const ACTIVITY_WEIGHTS = {
	default: {
		"lmarena.text.overall": 3,
		"lmarena.agent_capability.overall": 2,
		"lmarena.agent.overall": 1,
		"lmarena.webdev.overall": 1,
		"terminal_bench.accuracy": 2,
	},
	code: {
		"terminal_bench.accuracy": 3,
		"lmarena.agent_task_outcome.code": 3,
		"lmarena.agent_capability.code": 2,
		"lmarena.text.coding": 2,
		"lmarena.webdev.overall": 1,
	},
	debug: {
		"terminal_bench.accuracy": 3,
		"lmarena.agent.overall": 2,
		"lmarena.text.hard_prompts": 2,
		"lmarena.agent_capability.code": 1,
	},
	explore: {
		"lmarena.text.hard_prompts": 2,
		"lmarena.text.math": 2,
		"lmarena.text.overall": 2,
		"lmarena.agent_capability.overall": 1,
	},
	plan: {
		"lmarena.text.hard_prompts": 2,
		"lmarena.text.instruction_following": 2,
		"lmarena.agent_capability.overall": 2,
		"lmarena.text.multi_turn": 1,
	},
	// Weak evidence: no source measures review directly, so it borrows the code and instruction-following cells.
	review: {
		"lmarena.agent_task_outcome.code": 2,
		"lmarena.text.coding": 2,
		"lmarena.text.instruction_following": 2,
		"lmarena.agent.overall": 1,
	},
	ops: {
		"terminal_bench.accuracy": 3,
		"lmarena.agent.overall": 2,
		"lmarena.agent_tool_efficiency.overall": 2,
		"lmarena.agent_task_outcome.overall": 1,
	},
	// Weak evidence: no source measures documentation quality, so it uses instruction following and text ratings.
	docs: {
		"lmarena.text.instruction_following": 3,
		"lmarena.text.overall": 2,
		"lmarena.text.multi_turn": 1,
	},
};

// The router's lead-approved policy seeds (claude-model-router lib/config.mjs, docs/providers.md). Only a source that
// measured these exact cells can calibrate its own scale; a source that measured one or none uses the documented
// fallback above.
export const POLICY_ANCHORS = [
	{ key: "claude-haiku-5-5", effort: "high", value: 1 },
	{ key: "claude-opus-5-5", effort: "medium", value: 2 },
	{ key: "claude-opus-5-5", effort: "xhigh", value: 3 },
];

// Bundled Terminal-Bench coverage is narrower than the private Artificial Analysis overlay.
export const BUNDLED_CODEX_IDS = [
	"gpt-6.2-sol",
	"gpt-6.2-astra",
	"gpt-6.1-terra",
];

const LICENSES = {
	terminal_bench: {
		url: "https://www.tbench.ai/leaderboard",
		license: "Apache-2.0",
	},
};

const canonicalModel = (id) => id.replace(/\[1m\]$/, "");
/**
 * Explicit effort labels in models.dev. An empty list gives no effort-specific evidence eligibility.
 * @param {{ reasoning_options?: Array<{ type?: string, values?: unknown[] }> }} record
 * @returns {string[]}
 */
function supportedEfforts(record) {
	const values = new Set();
	for (const option of record.reasoning_options ?? []) {
		if (option?.type !== "effort" || !Array.isArray(option.values)) continue;
		for (const value of option.values)
			if (EFFORTS.includes(value)) values.add(value);
	}
	return EFFORTS.filter((effort) => values.has(effort));
}

/**
 * @param {Array<{ key: string, aliases: string[] }>} models
 * @returns {(id: string) => string | null}
 */
export function buildResolver(models) {
	const index = new Map();
	for (const { key, aliases } of models) {
		for (const id of [key, ...aliases]) {
			const alias = canonicalModel(id);
			if (index.has(alias) && index.get(alias) !== key)
				throw new Error(`Ambiguous model ID: ${alias}`);
			index.set(alias, key);
		}
	}
	return (id) =>
		typeof id === "string" ? (index.get(canonicalModel(id)) ?? null) : null;
}

/**
 * The canonical catalog: keys are models.dev provider-local ids, which are the router's configured ids without `[1m]`.
 * Aliases add the exact router ids from the snapshot, their `[1m]`-stripped forms and the source canonical id.
 * @param {any} modelsDev
 */
export function buildCatalog(modelsDev) {
	if (
		!modelsDev?.source ||
		!Array.isArray(modelsDev.router_models) ||
		!Array.isArray(modelsDev.router_coverage) ||
		!Array.isArray(modelsDev.reference_models)
	)
		throw new Error(
			"models.dev snapshot: missing source, router_models, router_coverage or reference_models",
		);
	const coverage = modelsDev.router_coverage;
	const codex = modelsDev.reference_models.filter(
		(record) =>
			record.provider === "openai" && BUNDLED_CODEX_IDS.includes(record.id),
	);
	const models = [...modelsDev.router_models, ...codex].map((record) => {
		if (typeof record?.id !== "string" || record.id.length === 0)
			throw new Error("models.dev snapshot: a router model has no id");
		const aliases = new Set([record.id, `${record.id}[1m]`]);
		if (typeof record.canonical_model_id === "string")
			aliases.add(record.canonical_model_id);
		for (const entry of coverage) {
			if (
				entry?.source_model_id === record.id &&
				entry.provider === record.provider &&
				typeof entry.router_id === "string"
			) {
				aliases.add(entry.router_id);
				aliases.add(canonicalModel(entry.router_id));
			}
		}
		return {
			key: record.id,
			canonicalId: record.canonical_model_id,
			aliases: [...aliases].filter((alias) => alias.length > 0).sort(),
			efforts: supportedEfforts(record),
		};
	});
	const byKey = new Map();
	for (const model of models) {
		if (byKey.has(model.key))
			throw new Error(
				`models.dev snapshot: conflicting model records for ${model.key}`,
			);
		byKey.set(model.key, model);
	}
	return byKey;
}

/** RFC-4180-ish CSV: enough for the plain LiveBench table and for a quoted cell a future snapshot may add. */
export function parseCsv(text) {
	const rows = [];
	let row = [];
	let field = "";
	let quoted = false;
	for (let i = 0; i < text.length; i += 1) {
		const char = text[i];
		if (quoted) {
			if (char === '"' && text[i + 1] === '"') {
				field += '"';
				i += 1;
			} else if (char === '"') quoted = false;
			else field += char;
		} else if (char === '"') quoted = true;
		else if (char === ",") {
			row.push(field);
			field = "";
		} else if (char === "\n") {
			row.push(field);
			rows.push(row);
			row = [];
			field = "";
		} else if (char !== "\r") field += char;
	}
	if (field.length > 0 || row.length > 0) {
		row.push(field);
		rows.push(row);
	}
	return rows;
}

// Strip only an explicit effort and known non-revision metadata. Unknown qualifiers
// stay in the revision label and cannot be mistaken for the unqualified model.
function benchmarkLabel(name) {
	const label = name.trim().toLowerCase();
	const suffix = /\s*\(([^()]*)\)$/.exec(label);
	if (suffix) {
		const qualifiers = suffix[1].split(",").map((part) => part.trim());
		const efforts = qualifiers.filter((part) => EFFORTS.includes(part));
		if (
			efforts.length === 1 &&
			qualifiers.every(
				(part) => part === efforts[0] || part === "default fallback",
			)
		) {
			return { revision: label.slice(0, suffix.index), effort: efforts[0] };
		}
	}
	return { revision: label, effort: null };
}

export function effortFromName(name) {
	return typeof name === "string" ? benchmarkLabel(name).effort : null;
}

/**
 * @param {any} snapshot terminal-bench/rows.json
 * @returns {{
 *   rows: Array<{ id: string, effort: string, accuracy: number, role: string, date: string }>,
 *   warnings: string[],
 * }}
 */
export function parseTerminalBench(snapshot) {
	if (!Array.isArray(snapshot?.fields) || !Array.isArray(snapshot?.rows))
		throw new Error("terminal-bench snapshot: missing fields or rows");
	if (
		!snapshot.fields.includes("model_id") ||
		!snapshot.fields.includes("m_accuracy")
	)
		throw new Error(
			"terminal-bench snapshot: missing model_id or m_accuracy column",
		);
	const rows = [];
	const warnings = [];
	for (const [index, row] of snapshot.rows.entries()) {
		const id =
			typeof row?.model_id === "string" && row.model_id.length > 0
				? row.model_id
				: null;
		const accuracy = row?.m_accuracy;
		if (
			id === null ||
			typeof accuracy !== "number" ||
			!Number.isFinite(accuracy)
		) {
			warnings.push(
				`terminal-bench row ${index}: skipped (missing model_id or numeric accuracy)`,
			);
			continue;
		}
		if (row.role !== "router" && row.role !== "reference") {
			warnings.push(
				`terminal-bench row ${index}: skipped (role is not router or reference)`,
			);
			continue;
		}
		const stated =
			typeof row.reasoning_effort === "string"
				? row.reasoning_effort.toLowerCase()
				: null;
		const effort =
			stated !== null && EFFORTS.includes(stated) ? stated : "default";
		rows.push({
			id,
			effort,
			accuracy,
			role: row.role,
			date: typeof row.submission_date === "string" ? row.submission_date : "",
		});
	}
	return { rows, warnings };
}

// Arena display labels attest the measured revision; router IDs alone only name deployments.
const ARENA_REVISIONS = new Map([
	["claude fable 5.2", "claude-fable-5-2"],
	["claude haiku 5.5", "claude-haiku-5-5"],
	["claude opus 5.5", "claude-opus-5-5"],
	["claude sonnet 5.5", "claude-sonnet-5-5"],
	["deepseek-v4.1-flash-20261017", "deepseek-flash"],
	["deepseek-v4.1-flash-1017", "deepseek-flash"],
	["glm-5.3", "glm-5.3"],
	["glm-5.3-flash", "glm-5.3-flash"],
	["kimi k3.1 pro", "kimi-k3.1-pro"],
	["minimax-m3.1-flash", "MiniMax-M3.1-Flash"],
	["mimo-v2.6-flash", "mimo-v2.6-flash"],
	["mimo-v2.6-pro", "mimo-v2.6-pro"],
]);

function parseLmarena(snapshot, resolveId) {
	if (!Array.isArray(snapshot?.models))
		throw new Error("lmarena snapshot: missing models");
	const observations = [];
	const warnings = [];
	for (const [index, model] of snapshot.models.entries()) {
		const ids = Array.isArray(model?.router_ids)
			? model.router_ids.filter((id) => typeof id === "string" && id.length > 0)
			: [];
		if (!Array.isArray(model?.benchmarks) || ids.length === 0) {
			warnings.push(
				`lmarena model ${index}: skipped (no benchmarks or router_ids)`,
			);
			continue;
		}
		const keys = [...new Set(ids.map(resolveId).filter((key) => key !== null))];
		if (keys.length > 1) {
			warnings.push(
				`lmarena model ${index}: router ids resolve to multiple model identities; skipped`,
			);
			continue;
		}
		for (const row of model.benchmarks) {
			if (
				!Number.isFinite(row?.score) ||
				typeof row.config !== "string" ||
				typeof row.category !== "string" ||
				typeof row.model_name !== "string"
			) {
				warnings.push(
					`lmarena model ${index}: skipped a benchmark without a name, numeric score, config or category`,
				);
				continue;
			}
			const { revision, effort } = benchmarkLabel(row.model_name);
			const measuredKey = ARENA_REVISIONS.get(revision);
			observations.push({
				key: measuredKey === keys[0] ? (measuredKey ?? null) : null,
				revision: measuredKey ? `model:${measuredKey}` : `label:${revision}`,
				effort: effort ?? "default",
				metric: `lmarena.${row.config}.${row.category}`,
				score: row.score,
			});
		}
	}
	return { observations, warnings };
}

/**
 * @param {string} text livebench/table.csv
 * @returns {{ rows: Array<{ id: string, scores: Record<string, number> }>, warnings: string[] }}
 */
export function parseLiveBenchTable(text) {
	const table = parseCsv(text.replace(/^﻿/, ""));
	if (table.length === 0) throw new Error("livebench table: empty");
	const header = table[0].map((cell) => cell.trim());
	if (header[0] !== "model")
		throw new Error("livebench table: no model column");
	const metrics = header.filter(
		(column) => column !== "model" && column.length > 0,
	);
	if (metrics.length === 0)
		throw new Error("livebench table: no metric columns");
	const rows = [];
	const warnings = [];
	for (let index = 1; index < table.length; index += 1) {
		const row = table[index];
		if (row.length === 1 && row[0] === "") continue;
		if (row.length !== header.length) {
			warnings.push(
				`livebench row ${index + 1}: skipped (${row.length} cells, expected ${header.length})`,
			);
			continue;
		}
		const id = row[0].trim();
		if (id.length === 0) {
			warnings.push(`livebench row ${index + 1}: skipped (empty model id)`);
			continue;
		}
		const scores = {};
		for (let column = 1; column < header.length; column += 1) {
			const raw = row[column].trim();
			const value = raw.length === 0 ? Number.NaN : Number(raw);
			if (!Number.isFinite(value)) {
				warnings.push(
					`livebench row ${index + 1}: ${header[column]} is not a number; skipped`,
				);
				continue;
			}
			scores[`livebench.${header[column]}`] = value;
		}
		if (Object.keys(scores).length > 0) rows.push({ id, scores });
	}
	return { rows, warnings };
}

/** Midrank percentile in 0..1; a value equal to every reference lands at 0.5. Null without a population. */
export function percentile(values, value) {
	if (!Array.isArray(values) || values.length === 0 || !Number.isFinite(value))
		return null;
	let below = 0;
	let equal = 0;
	for (const candidate of values) {
		if (candidate < value) below += 1;
		else if (candidate === value) equal += 1;
	}
	return (below + 0.5 * equal) / values.length;
}

// Resolve arithmetic noise just below a half-step boundary toward the exact tie.
const roundHalf = (value) => Math.round(value * 2 + 16 * Number.EPSILON) / 2;
const clamp = (value) => Math.max(0, Math.min(3, value));

// Policy anchors arrive in ascending capability order. Sorting by percentile would
// hide a reversal; replacing tied anchors would discard a measured policy level.
function orderedAnchors(points) {
	// Weighted means on [0, 1] can differ by a few ulps for the same rank.
	return points.every(
		([percentile], i) =>
			i === 0 || percentile - points[i - 1][0] > 16 * Number.EPSILON,
	);
}

function interpolate(points, value) {
	if (points.length === 1) return points[0][1];
	const between = (x0, y0, x1, y1) =>
		x1 === x0 ? y1 : y0 + ((value - x0) * (y1 - y0)) / (x1 - x0);
	const first = points[0];
	const last = points[points.length - 1];
	if (value <= first[0])
		return between(first[0], first[1], points[1][0], points[1][1]);
	for (let index = 1; index < points.length; index += 1) {
		if (value <= points[index][0])
			return between(
				points[index - 1][0],
				points[index - 1][1],
				points[index][0],
				points[index][1],
			);
	}
	return between(
		last[0],
		last[1],
		points[points.length - 2][0],
		points[points.length - 2][1],
	);
}

/**
 * The capability a composite percentile implies. Zero or one measured anchor cannot fit the policy curve; the
 * documented fallback still returns a half-step so the cell is visible, and the caller marks it `low`.
 * @param {Array<[number, number]>} anchors
 * @param {number} composite
 * @returns {number | null} Null if measured anchors tie or reverse policy order.
 */
export function capabilityFromComposite(anchors, composite) {
	if (!orderedAnchors(anchors)) return null;
	if (anchors.length === 0) return clamp(roundHalf(composite * 3));
	const table = [...anchors];
	if (table.length === 1) {
		const [x] = table[0];
		if (x > 0) table.unshift([0, 0]);
		if (x < 1) table.push([1, 3]);
	}
	return clamp(roundHalf(interpolate(table, composite)));
}

function pushValue(reference, metric, effort, value) {
	if (!Number.isFinite(value)) return;
	let byEffort = reference.get(metric);
	if (!byEffort) {
		byEffort = new Map();
		reference.set(metric, byEffort);
	}
	let values = byEffort.get(effort);
	if (!values) {
		values = [];
		byEffort.set(effort, values);
	}
	values.push(value);
}

function weightedMean(weights, percentiles) {
	let sum = 0;
	let total = 0;
	for (const [metric, weight] of Object.entries(weights)) {
		const value = percentiles.get(metric);
		if (typeof value === "number") {
			sum += value * weight;
			total += weight;
		}
	}
	return total > 0 ? sum / total : null;
}

function percentilesFor(reference, metrics, effort) {
	const percentiles = new Map();
	for (const [metric, value] of Object.entries(metrics)) {
		const values = reference.get(metric)?.get(effort);
		const parsed = values ? percentile(values, value) : null;
		if (parsed !== null) percentiles.set(metric, parsed);
	}
	return percentiles;
}

function buildAnchors(cellsByKey, reference) {
	const anchors = Object.fromEntries(
		ACTIVITIES.map((activity) => [activity, []]),
	);
	for (const anchor of POLICY_ANCHORS) {
		const metrics = cellsByKey.get(anchor.key)?.[anchor.effort];
		if (!metrics) continue;
		const percentiles = percentilesFor(reference, metrics, anchor.effort);
		for (const activity of ACTIVITIES) {
			const composite = weightedMean(ACTIVITY_WEIGHTS[activity], percentiles);
			if (composite !== null) anchors[activity].push([composite, anchor.value]);
		}
	}
	return anchors;
}

function capabilityCell(reference, metrics, effort, anchors) {
	const percentiles = percentilesFor(reference, metrics, effort);
	const out = {};
	for (const activity of ACTIVITIES) {
		const composite = weightedMean(ACTIVITY_WEIGHTS[activity], percentiles);
		if (composite === null) continue;
		const capability = capabilityFromComposite(anchors[activity], composite);
		if (capability !== null) out[activity] = capability;
	}
	return Object.keys(out).length > 0 ? out : null;
}

function weakest(left, right) {
	return CONFIDENCE[left] <= CONFIDENCE[right] ? left : right;
}

function recordScore(scores, key, source, effort, metrics) {
	let bySource = scores.get(key);
	if (!bySource) {
		bySource = {};
		scores.set(key, bySource);
	}
	let byEffort = bySource[source];
	if (!byEffort) {
		byEffort = {};
		bySource[source] = byEffort;
	}
	let cell = byEffort[effort];
	if (!cell) {
		cell = {};
		byEffort[effort] = cell;
	}
	for (const [metric, value] of Object.entries(metrics))
		if (!(metric in cell)) cell[metric] = value;
}

function loadSnapshots(root) {
	const readJson = (relative) => {
		const path = join(root, relative);
		try {
			return JSON.parse(readFileSync(path, "utf8"));
		} catch (error) {
			const message = error instanceof Error ? error.message : String(error);
			throw new Error(`snapshot ${relative}: ${message}`);
		}
	};
	return {
		modelsDev: readJson("models-dev.json"),
		litellm: readJson("litellm.json"),
		terminalBench: readJson("terminal-bench/rows.json"),
		lmarena: readJson("lmarena/router-models.json"),
	};
}

function buildSources(snapshots, root, date) {
	const modelsDev = snapshots.modelsDev.source;
	const litellm = snapshots.litellm._meta;
	const lmarena = snapshots.lmarena;
	for (const [name, value] of [
		["models.dev url", modelsDev?.url],
		["models.dev license", modelsDev?.license],
		["litellm source_url", litellm?.source_url],
		["litellm license", litellm?.license],
		["lmarena license", lmarena?.license],
	]) {
		if (typeof value !== "string" || value.length === 0)
			throw new Error(`evidence sources: snapshot is missing the ${name}`);
	}
	return {
		models_dev: {
			url: modelsDev.url,
			checked: modelsDev.fetched_at_utc ?? date,
			snapshot: `${relative(SNAPSHOT_BASE, root)}/models-dev.json`,
			license: modelsDev.license,
		},
		litellm: {
			url: litellm.source_url,
			checked: litellm.fetched_at_utc ?? date,
			snapshot: `${relative(SNAPSHOT_BASE, root)}/litellm.json`,
			license: litellm.license,
		},
		terminal_bench: {
			url: LICENSES.terminal_bench.url,
			checked: date,
			snapshot: `${relative(SNAPSHOT_BASE, root)}/terminal-bench/rows.json`,
			license: LICENSES.terminal_bench.license,
		},
		lmarena: {
			url: "https://lmarena.ai/leaderboard",
			checked: lmarena.fetched_at_utc ?? date,
			snapshot: `${relative(SNAPSHOT_BASE, root)}/lmarena/router-models.json`,
			license: lmarena.license,
		},
	};
}

function dedupeTerminalBench(rows, resolveId) {
	const best = new Map();
	for (const row of rows) {
		const id = JSON.stringify([resolveId(row.id) ?? row.id, row.effort]);
		const previous = best.get(id);
		if (
			!previous ||
			row.date > previous.date ||
			(row.date === previous.date && row.accuracy > previous.accuracy)
		)
			best.set(id, row);
	}
	return [...best.values()];
}

function terminalBenchData(snapshot, resolveId) {
	const parsed = parseTerminalBench(snapshot);
	const reference = new Map();
	const router = new Map();
	for (const row of dedupeTerminalBench(
		parsed.rows.filter((row) => row.role === "reference"),
		resolveId,
	)) {
		pushValue(reference, "terminal_bench.accuracy", row.effort, row.accuracy);
	}
	const eligible = parsed.rows.filter(
		(row) =>
			row.role === "router" || BUNDLED_CODEX_IDS.includes(resolveId(row.id)),
	);
	for (const row of dedupeTerminalBench(eligible, resolveId)) {
		const key = resolveId(row.id);
		if (key)
			router.set(key, {
				...router.get(key),
				[row.effort]: { "terminal_bench.accuracy": row.accuracy },
			});
	}
	return { reference, cells: router, warnings: parsed.warnings };
}

function lmarenaData(snapshot, resolveId) {
	const { observations, warnings } = parseLmarena(snapshot, resolveId);
	const unique = new Map();
	for (const observation of observations) {
		const { key, revision, effort, metric, score } = observation;
		const id = JSON.stringify([revision, effort, metric]);
		const previous = unique.get(id);
		if (previous && previous.score !== score)
			throw new Error(`lmarena snapshot: conflicting scores for ${id}`);
		if (!previous || key !== null) unique.set(id, observation);
	}
	const reference = new Map();
	const cells = new Map();
	for (const { key, effort, metric, score } of unique.values()) {
		pushValue(reference, metric, effort, score);
		if (key === null) continue;
		if (!cells.has(key)) cells.set(key, {});
		(cells.get(key)[effort] ??= {})[metric] = score;
	}
	return { reference, cells, warnings };
}

function liveBenchData(text, resolveId) {
	const { rows, warnings } = parseLiveBenchTable(text);
	const scores = new Map();
	for (const row of rows) {
		const key = resolveId(row.id);
		if (!key) continue;
		if (!scores.has(key)) scores.set(key, {});
		const metrics = scores.get(key);
		for (const [metric, score] of Object.entries(row.scores)) {
			if (Object.hasOwn(metrics, metric) && metrics[metric] !== score)
				throw new Error(
					`livebench table: conflicting scores for ${key} / ${metric}`,
				);
			metrics[metric] = score;
		}
	}
	return { scores, warnings };
}

function effortRank(effort) {
	if (effort === "default") return -1;
	const index = EFFORTS.indexOf(effort);
	return index < 0 ? EFFORTS.length : index;
}

function normalizeScores(scores) {
	const out = {};
	for (const source of SOURCE_ORDER) {
		const byEffort = scores?.[source];
		if (!byEffort) continue;
		out[source] = {};
		for (const effort of Object.keys(byEffort).sort(
			(left, right) => effortRank(left) - effortRank(right),
		)) {
			const metrics = byEffort[effort];
			out[source][effort] = Object.fromEntries(
				Object.keys(metrics)
					.sort()
					.map((metric) => [metric, metrics[metric]]),
			);
		}
	}
	return out;
}

function assembleEvidence({ models, scores, capabilities }) {
	const evidence = {};
	for (const model of [...models].sort((left, right) =>
		left.key < right.key ? -1 : left.key > right.key ? 1 : 0,
	)) {
		const bySource = capabilities.get(model.key) ?? {};
		const efforts = new Set();
		for (const byEffort of Object.values(bySource))
			for (const effort of Object.keys(byEffort)) efforts.add(effort);
		const capability = {};
		const provenance = {};
		const modelScores = scores.get(model.key);
		for (const effort of [...efforts].sort(
			(left, right) => effortRank(left) - effortRank(right),
		)) {
			const sums = {};
			for (const source of SOURCE_ORDER) {
				const cell = bySource[source]?.[effort];
				if (!cell) continue;
				for (const [activity, value] of Object.entries(cell.capability)) {
					const sum = (sums[activity] ??= {
						total: 0,
						sources: [],
						confidence: "high",
					});
					sum.total += value;
					sum.sources.push(source);
					sum.confidence = weakest(sum.confidence, cell.confidence[activity]);
				}
			}
			const activities = ACTIVITIES.filter((activity) => sums[activity]);
			if (!activities.length) continue;
			capability[effort] = Object.fromEntries(
				activities.map((activity) => {
					const { total, sources } = sums[activity];
					return [activity, roundHalf(clamp(total / sources.length))];
				}),
			);
			provenance[effort] = Object.fromEntries(
				activities.map((activity) => {
					const { sources, confidence } = sums[activity];
					return [activity, { sources, confidence }];
				}),
			);
		}
		evidence[model.key] = {
			aliases: model.aliases,
			scores: normalizeScores(modelScores),
			capability,
			provenance,
		};
	}
	return evidence;
}

// DeepSeek serves each new build as `deepseek-flash`, so no stored rating applies to that name. The snapshots
// measured the 1017 build under it; publish that record under the build's own names only.
function pinDeepseekBuild(models) {
	const { "deepseek-flash": record, ...rest } = models;
	if (!record) return models;
	const build = "deepseek-v4.1-flash-1017";
	const aliases = record.aliases.filter(
		(alias) => !/^(deepseek\/)?deepseek-flash(\[1m\])?$/.test(alias),
	);
	const pinned = {
		...record,
		aliases: [...aliases, build, `${build}[1m]`].sort(),
	};
	return Object.fromEntries(
		Object.entries({ ...rest, [build]: pinned }).sort(([left], [right]) =>
			left < right ? -1 : 1,
		),
	);
}

/**
 * Build the checked-in evidence from the snapshots on disk. Pure apart from reading the snapshot directory, so the
 * check and the tests call the same function.
 * @param {{ root?: string, date?: string, refreshRoot?: string }} [options]
 */
export function buildEvidence({
	root = join(SNAPSHOT_BASE, SNAPSHOT),
	date,
	refreshRoot = join(SNAPSHOT_BASE, REFRESH),
} = {}) {
	if (date === undefined && root !== join(SNAPSHOT_BASE, SNAPSHOT))
		throw new Error("A custom snapshot root requires a date");
	date ??= SNAPSHOT;
	const snapshots = loadSnapshots(root);
	const catalog = buildCatalog(snapshots.modelsDev);
	const refresh = JSON.parse(
		readFileSync(join(refreshRoot, "models-dev.json"), "utf8"),
	);
	const registry = JSON.parse(
		readFileSync(join(refreshRoot, "identities.json"), "utf8"),
	);
	const keys = new Set([...catalog.keys(), ...Object.keys(registry)]);
	const models = [...keys].map((key) => {
		const existing = catalog.get(key);
		const metadata = Object.hasOwn(refresh.models, key)
			? refresh.models[key]
			: undefined;
		const newCanonical = metadata?.canonical_model_id;
		if (
			existing?.canonicalId &&
			newCanonical &&
			canonicalModel(existing.canonicalId) !== canonicalModel(newCanonical)
		) {
			throw new Error(
				`Refreshed canonical model ID changed for ${key}; separate the revisions before assigning evidence`,
			);
		}
		const aliases = [
			key,
			...(existing?.aliases ?? []),
			...(Object.hasOwn(registry, key) ? registry[key] : []),
		];
		// Refresh metadata can update effort eligibility, but it cannot establish a new alias.
		const attested =
			!newCanonical ||
			aliases.some(
				(alias) => canonicalModel(alias) === canonicalModel(newCanonical),
			);
		return {
			key,
			aliases: [...new Set(aliases)].sort(),
			efforts:
				metadata !== undefined && attested
					? supportedEfforts(metadata)
					: (existing?.efforts ?? []),
		};
	});
	const byKey = new Map(models.map((model) => [model.key, model]));
	const benchmarkAliases = JSON.parse(
		readFileSync(join(refreshRoot, "benchmark-aliases.json"), "utf8"),
	);
	const resolveId = buildResolver(
		models.map((model) => ({
			...model,
			aliases: [
				...model.aliases,
				...(Object.hasOwn(benchmarkAliases, model.key)
					? benchmarkAliases[model.key]
					: []),
			],
		})),
	);
	const scores = new Map();
	const capabilities = new Map();
	const warnings = [];

	const terminal = terminalBenchData(snapshots.terminalBench, resolveId);
	for (const [key, byEffort] of terminal.cells) {
		for (const [effort, metrics] of Object.entries(byEffort))
			recordScore(scores, key, "terminal_bench", effort, metrics);
	}
	const lmarena = lmarenaData(snapshots.lmarena, resolveId);
	for (const [key, byEffort] of lmarena.cells) {
		for (const [effort, metrics] of Object.entries(byEffort))
			recordScore(scores, key, "lmarena", effort, metrics);
	}
	const livebench = liveBenchData(
		readFileSync(join(refreshRoot, "livebench.csv"), "utf8"),
		resolveId,
	);
	const livebenchMeta = JSON.parse(
		readFileSync(join(refreshRoot, "livebench.json"), "utf8"),
	);
	for (const [key, metrics] of livebench.scores)
		recordScore(scores, key, "livebench", "model", metrics);

	warnings.push(
		...terminal.warnings,
		...lmarena.warnings,
		...livebench.warnings,
	);

	const emit = (source, cells, reference) => {
		const anchors = buildAnchors(cells, reference);
		for (const activity of ACTIVITIES) {
			if (!orderedAnchors(anchors[activity]))
				warnings.push(
					`${source}: ${activity} anchors tie or reverse; no rating from this source`,
				);
		}
		for (const [key, byEffort] of cells) {
			const model = byKey.get(key);
			if (!model) continue;
			for (const [effort, metrics] of Object.entries(byEffort)) {
				if (!model.efforts.includes(effort)) continue;
				const capability = capabilityCell(reference, metrics, effort, anchors);
				if (!capability) continue;
				let bySource = capabilities.get(key);
				if (!bySource) {
					bySource = {};
					capabilities.set(key, bySource);
				}
				let byEffortOut = bySource[source];
				if (!byEffortOut) {
					byEffortOut = {};
					bySource[source] = byEffortOut;
				}
				const confidence = Object.fromEntries(
					Object.keys(capability).map((activity) => [
						activity,
						anchors[activity].length >= 2 ? "high" : "low",
					]),
				);
				byEffortOut[effort] = { capability, confidence };
			}
		}
	};
	emit("terminal_bench", terminal.cells, terminal.reference);
	emit("lmarena", lmarena.cells, lmarena.reference);

	return {
		sources: {
			...buildSources(snapshots, root, date),
			livebench: {
				...livebenchMeta,
				snapshot: `${relative(SNAPSHOT_BASE, refreshRoot)}/livebench.csv`,
			},
			models_dev_refresh: {
				url: refresh.url,
				checked: refresh.checked,
				license: refresh.license,
				snapshot: `${relative(SNAPSHOT_BASE, refreshRoot)}/models-dev.json`,
			},
		},
		// Historical rows still participate in benchmark references but are not catalog proposals.
		models: pinDeepseekBuild(
			assembleEvidence({
				models: models.filter(({ key }) => Object.hasOwn(registry, key)),
				scores,
				capabilities,
			}),
		),
		warnings,
		date,
	};
}
