// Aggregate saved probe observations only. This tool does not launch a provider.
import { ACTIVITIES, EFFORTS } from "./evidence.mjs";

const TIERS = ["micro", "low", "medium", "high"];

/** Validate stored probe rows before writing or refreshing evidence. */
export function validateProbeRows(rows) {
	if (!Array.isArray(rows)) throw new Error("Probe rows must be an array");
	for (const [index, row] of rows.entries()) {
		if (
			!row ||
			typeof row.model !== "string" ||
			!row.model ||
			(row.effort != null && !EFFORTS.includes(row.effort)) ||
			!ACTIVITIES.includes(row.activity) ||
			!TIERS.includes(row.tier) ||
			(typeof row.passed !== "boolean" && row.passed !== null)
		) {
			throw new Error(`Invalid probe row ${index + 1}`);
		}
	}
	return rows;
}

/**
 * The capability a set of tier results supports: the highest tier whose pass rate clears `passBar`, or 0 when micro
 * was attempted and failed, or null when too few attempts exist to decide. A next tier that is partly adequate
 * (at least half the bar) adds a half-step. `tiers` maps micro/low/medium/high to `{ passed, attempts }`.
 */
export function probeCapability(
	tiers,
	{ passBar = 0.8, minAttempts = 3 } = {},
) {
	const measured = TIERS.map((tier, index) => ({
		index,
		stat: tiers?.[tier],
	})).filter(({ stat }) => stat && stat.attempts >= minAttempts);
	if (!measured.length) return null;
	const rate = (stat) => stat.passed / stat.attempts;
	/** @type {number | null} */
	let level = null;
	for (const { index, stat } of measured)
		if (rate(stat) >= passBar) level = index;
	// A missing lower tier is no evidence against a higher one; only a measured micro tier can establish level 0.
	if (level === null)
		return measured.some(({ index }) => index === 0) ? 0 : null;
	const partial = measured.some(
		({ index, stat }) => index === level + 1 && rate(stat) >= passBar / 2,
	);
	return partial ? level + 0.5 : level;
}

// Every tier up to and including `high` was measured and passed: the set cannot distinguish this model from a stronger one.
export function isSaturated(tiers, { passBar = 0.8, minAttempts = 3 } = {}) {
	const measured = TIERS.map((tier, index) => ({
		index,
		stat: tiers?.[tier],
	})).filter(({ stat }) => stat && stat.attempts >= minAttempts);
	return (
		measured.length === TIERS.length &&
		measured.every(({ stat }) => stat.passed / stat.attempts >= passBar)
	);
}

const addAttempt = (bucket, passed) => {
	const stat = bucket ?? { passed: 0, attempts: 0 };
	stat.passed += passed ? 1 : 0;
	stat.attempts += 1;
	return stat;
};

function capabilityOf(tiers, options) {
	const capability = probeCapability(tiers, options);
	const attempts = Object.values(tiers).reduce(
		(sum, stat) => sum + stat.attempts,
		0,
	);
	const passRate = attempts
		? Object.values(tiers).reduce((sum, stat) => sum + stat.passed, 0) /
			attempts
		: null;
	const confidence = attempts >= 12 ? "high" : attempts >= 6 ? "medium" : "low";
	return {
		capability,
		attempts,
		passRate,
		confidence,
		saturated: isSaturated(tiers, options),
		tiers,
	};
}

export function probeEvidence(rows, resolve) {
	const buckets = new Map();
	for (const row of validateProbeRows(rows)) {
		if (row.effort == null || row.passed === null || row.activity === "default")
			continue;
		const model = resolve(row.model);
		if (!model) continue;
		const key = JSON.stringify([model, row.effort, row.activity]);
		const tiers = buckets.get(key) ?? {};
		tiers[row.tier] = addAttempt(tiers[row.tier], row.passed);
		buckets.set(key, tiers);
	}
	const entries = {};
	for (const [key, tiers] of buckets) {
		const [model, effort, activity] = JSON.parse(key);
		const stats = capabilityOf(tiers, {});
		((entries[model] ??= {})[effort] ??= {})[activity] = {
			...stats,
			capability: stats.saturated ? null : stats.capability,
			source: "local probe",
		};
	}
	return entries;
}
