// Local-only import of Artificial Analysis rows already obtained by the operator.
import { EFFORTS, POLICY_ANCHORS } from "./evidence.mjs";

const QUALIFIERS = /\((.*)\)\s*$/;
const ACTIVITY_INDEX = {
	default: "intelligence",
	code: "engineering",
	debug: "engineering",
	ops: "engineering",
	explore: "intelligence",
	plan: "intelligence",
	review: "intelligence",
	docs: "intelligence",
};

const aaIndexKey = (index) => `artificial_analysis_${index}_index`;

/** @typedef {{ base: string, effort: string }} AaName */

/**
 * The base model and the effort a display name states, or null for a row the overlay cannot use (non-reasoning).
 * @param {string} name
 * @returns {AaName | null}
 */
export function parseAaName(name) {
	if (typeof name !== "string" || !name.trim()) return null;
	const match = QUALIFIERS.exec(name);
	const base = name.replace(QUALIFIERS, "").trim();
	const group = match?.[1];
	const qualifiers = group
		? group.split(",").map((part) => part.trim().toLowerCase())
		: [];
	if (
		qualifiers.length !== 1 ||
		!EFFORTS.includes(qualifiers[0]) ||
		qualifiers[0] === "none"
	)
		return null;
	return { base: base.toLowerCase(), effort: qualifiers[0] };
}

const roundHalf = (value) => Math.round(value * 2) / 2;
const clamp = (value) => Math.max(0, Math.min(3, value));

/**
 * The capability a benchmark index implies, on the router's 0..3 half-step scale, interpolated through the policy
 * anchors and extrapolated along the end segments. Null when the index is not a finite number.
 * @param {Array<[number, number]>} anchors
 * @param {unknown} index
 * @returns {number | null}
 */
export function capabilityFromIndex(anchors, index) {
	if (
		typeof index !== "number" ||
		!Number.isFinite(index) ||
		anchors.length < 2
	)
		return null;
	const first = anchors[0];
	const last = anchors[anchors.length - 1];
	const next = anchors[1];
	if (!first || !last || !next) return null;
	const between = (x0, y0, x1, y1) =>
		y0 + ((index - x0) * (y1 - y0)) / (x1 - x0);
	if (index <= first[0])
		return clamp(roundHalf(between(first[0], first[1], next[0], next[1])));
	for (let i = 1; i < anchors.length; i += 1) {
		const previous = anchors[i - 1];
		const point = anchors[i];
		if (!previous || !point) continue;
		if (index <= point[0])
			return clamp(
				roundHalf(between(previous[0], previous[1], point[0], point[1])),
			);
	}
	const previous = anchors[anchors.length - 2];
	if (!previous) return null;
	return clamp(roundHalf(between(last[0], last[1], previous[0], previous[1])));
}

/** The activity capabilities one row's evaluations support, as `{ default, code, … }`, or null when none do. */
/** @param {Record<string, Array<[number, number]>>} anchors */
export function aaCapability(evaluations, anchors) {
	/** @type {Record<string, number>} */
	const out = {};
	for (const [activity, key] of Object.entries(ACTIVITY_INDEX)) {
		const capability = capabilityFromIndex(
			anchors[key] ?? [],
			evaluations?.[aaIndexKey(key)],
		);
		if (capability !== null) out[activity] = capability;
	}
	return Object.keys(out).length ? out : null;
}

// As in the source importer, require all three exact Anthropic anchors for each index.
// Exact names only. A character such as '+' can distinguish a different model.
const DISPLAY_NAMES = {
	"claude-haiku-5-5": "Claude Haiku 5.5",
	"claude-sonnet-5-5": "Claude Sonnet 5.5",
	"claude-sonnet-5-6": "Claude Sonnet 5.6",
	"claude-sonnet-5": "Claude Sonnet 5",
	"claude-opus-5-5": "Claude Opus 5.5",
	"claude-opus-5-6": "Claude Opus 5.6",
	"claude-fable-5-2": "Claude Fable 5.2",
	"deepseek-v4.1-flash-1017": "DeepSeek V4.1 Flash 1017",
	"gpt-6.2-sol": "GPT-6.2 Sol",
	"gpt-6.2-astra": "GPT-6.2 Astra",
	"gpt-6.3-astra": "GPT-6.3 Astra",
	"gpt-6.1-terra": "GPT-6.1 Terra",
	"gpt-6-luna": "GPT-6 Luna",
	"gpt-5.6-terra": "GPT-5.6 Terra",
	"kimi-k3.1-pro": "Kimi K3.1 Pro",
	"minimax-m3.1-flash": "MiniMax M3.1 Flash",
};
const anchorNames = ["Claude Haiku 5.5", "Claude Opus 5.5", "Claude Opus 5.5"];
const creatorOverrides = {
	glm: ["Zhipu AI", "Z AI", "Z.AI"],
	kimi: ["Moonshot AI"],
	minimax: ["MiniMax"],
	mimo: ["Xiaomi"],
};
const creatorOf = (id) => {
	const family = id.toLowerCase().split("-")[0];
	return {
		claude: ["Anthropic"],
		gpt: ["OpenAI"],
		deepseek: ["DeepSeek"],
		...creatorOverrides,
	}[family];
};

export function aaEvidence(rows, models) {
	if (!Array.isArray(rows))
		throw new Error("AA input must be an array of model rows");
	const anchors = {};
	const allowed = new Map();
	for (const index of new Set(Object.values(ACTIVITY_INDEX))) {
		const points = POLICY_ANCHORS.map(({ effort, value }, i) => {
			const name = `${anchorNames[i]} (${effort}`.toLowerCase();
			const matches = rows.filter(
				(row) =>
					row?.model_creator?.name === "Anthropic" &&
					[`${name})`, `${name}, default fallback)`].includes(
						typeof row.name === "string" ? row.name.trim().toLowerCase() : null,
					),
			);
			if (matches.length !== 1) return [null, value];
			allowed.set(matches[0], { base: POLICY_ANCHORS[i].key, effort });
			return [matches[0].evaluations?.[aaIndexKey(index)], value];
		});
		if (
			points.every(
				([value], i) =>
					Number.isFinite(value) && (i === 0 || value > points[i - 1][0]),
			)
		)
			anchors[index] = points;
	}
	if (!Object.keys(anchors).length)
		throw new Error("AA supplied no usable policy calibration");
	const names = new Map();
	for (const id of Object.keys(models)) {
		names.set(id.toLowerCase(), id);
		const display = DISPLAY_NAMES[id.toLowerCase()];
		if (display) names.set(display.toLowerCase(), id);
	}
	const candidates = new Map();
	for (const row of rows) {
		const parsed = allowed.get(row) ?? parseAaName(row?.name);
		if (!parsed) continue;
		const id = names.get(parsed.base);
		const creator = id && creatorOf(id);
		if (!creator || !creator.includes(row.model_creator?.name)) continue;
		if (
			POLICY_ANCHORS.some((a) => a.key === id && a.effort === parsed.effort) &&
			!allowed.has(row)
		)
			continue;
		const key = JSON.stringify([id, parsed.effort]);
		candidates.set(key, candidates.has(key) ? null : row);
	}
	const entries = {};
	for (const [key, row] of candidates) {
		if (!row) continue; // Ambiguous variants/duplicate rows cannot establish a capability.
		const [id, effort] = JSON.parse(key);
		const capability = aaCapability(row.evaluations, anchors);
		if (!capability) continue;
		(entries[id] ??= {})[effort] = {
			capability,
			confidence: "medium",
			source: "https://artificialanalysis.ai/",
			name: row.name,
			evaluations: row.evaluations,
		};
	}
	return entries;
}
