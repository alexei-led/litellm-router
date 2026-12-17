// Import saved local evidence for review, never into the bundled output.
import { readFileSync, writeFileSync } from "node:fs";
import { modelResolver } from "./check-evidence.mjs";
import { aaEvidence } from "./lib/evidence-aa.mjs";
import { probeEvidence } from "./lib/evidence-probe.mjs";

try {
	const [kind, input, output, ...extra] = process.argv.slice(2);
	if (!["aa", "probe"].includes(kind) || !input || !output || extra.length) {
		throw new Error(
			"Usage: node tools/capability/private-evidence.mjs aa|probe INPUT.json NEW-PRIVATE-OUTPUT.json",
		);
	}
	// Parse data, not executable overlays; keep private inputs out of the error output.
	let payload;
	try {
		payload = JSON.parse(readFileSync(input, "utf8"));
	} catch {
		throw new Error("Cannot read private input as JSON");
	}
	const { models } = JSON.parse(
		readFileSync(new URL("./capability.json", import.meta.url), "utf8"),
	);
	const entries =
		kind === "aa"
			? aaEvidence(Array.isArray(payload) ? payload : payload?.data, models)
			: probeEvidence(payload?.rows, modelResolver(models));
	const checked =
		typeof payload?.checked === "string" &&
		/^\d{4}-\d{2}-\d{2}$/.test(payload.checked)
			? payload.checked
			: null;
	writeFileSync(output, `${JSON.stringify({ checked, entries }, null, 2)}\n`, {
		mode: 0o600,
		flag: "wx",
	});
} catch (error) {
	console.error(
		error.code
			? `private evidence: ${error.code}`
			: `private evidence: ${error.message}`,
	);
	process.exitCode = 1;
}
