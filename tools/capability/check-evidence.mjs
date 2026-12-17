// Offline generator and catalog proposal tool. Provenance never enters the catalog.
import { readFileSync, writeFileSync } from "node:fs";
import { pathToFileURL } from "node:url";
import { ACTIVITIES, buildEvidence, buildResolver } from "./lib/evidence.mjs";

const output = new URL("./capability.json", import.meta.url);
export function modelResolver(models) {
	return buildResolver(
		Object.entries(models).map(([key, row]) => ({ key, aliases: row.aliases })),
	);
}

// Return only numeric capability maps, keyed by catalog alias. Never replace a declared map,
// infer a provider identity from a suffix, or suggest a level outside the deployment's own efforts.
export function proposals(catalog, models) {
	const resolve = modelResolver(models);
	return Object.fromEntries(
		Object.entries(catalog.models).flatMap(([alias, model]) => {
			if (Object.hasOwn(model, "capability")) return [];
			const key = resolve(model.id);
			if (key === null) return [];
			const capability = Object.fromEntries(
				Object.entries(models[key].capability).filter(([effort]) =>
					Object.hasOwn(model.efforts, effort),
				),
			);
			return Object.keys(capability).length ? [[alias, capability]] : [];
		}),
	);
}

// The report takes explicit profile/default efforts. No universal default can be inferred from a benchmark.
export function report(models, efforts) {
	const resolve = modelResolver(models);
	const columns = ["Model", "Effort", ...ACTIVITIES, "Confidence"];
	const line = (cells) => `| ${cells.join(" | ")} |`;
	return [
		line(columns),
		line(columns.map(() => "---")),
		...Object.entries(efforts).map(([model, effort]) => {
			const key = resolve(model);
			const row = key === null ? undefined : models[key];
			const values = row?.capability[effort];
			const confidence = [
				...new Set(
					Object.values(row?.provenance[effort] ?? {}).map(
						(cell) => cell.confidence,
					),
				),
			];
			return line([
				`\`${model}\``,
				effort ?? "—",
				...ACTIVITIES.map((activity) => values?.[activity] ?? "—"),
				confidence.join(", ") || "—",
			]);
		}),
	].join("\n");
}

const json = (value) => `${JSON.stringify(value, null, 2)}\n`;
const readJSON = (path) => JSON.parse(readFileSync(path, "utf8"));

// The Go loader rejects duplicate names. JSON.parse validates syntax first, so a
// string token immediately before ':' is unambiguously the key of an object.
export function parseCatalog(text) {
	const parsed = JSON.parse(text);
	const stack = [];
	let previous;
	for (const token of text.matchAll(/"(?:[^"\\]|\\.)*"|[{}:\[\]]/gs)) {
		switch (token[0]) {
			case "{":
				stack.push(new Set());
				break;
			case "[":
				stack.push(null);
				break;
			case "}":
			case "]":
				stack.pop();
				break;
			case ":": {
				const key = JSON.parse(previous[0]);
				const keys = stack.at(-1);
				if (keys.has(key))
					throw new Error(
						`Duplicate catalog key ${JSON.stringify(key)} at offset ${previous.index}`,
					);
				keys.add(key);
				break;
			}
		}
		previous = token;
	}
	return parsed;
}

function main(args) {
	const [command, file] = args;
	if (
		args.length > 2 ||
		(command
			? file
				? !["--report", "--catalog"].includes(command)
				: command !== "--write"
			: false)
	) {
		throw new Error(
			"Usage: node tools/capability/check-evidence.mjs [--write | --catalog CATALOG.json | --report EFFORTS.json]",
		);
	}
	const { warnings, ...built } = buildEvidence();
	for (const warning of warnings) console.error(warning);
	if (command === "--catalog")
		process.stdout.write(
			json(proposals(parseCatalog(readFileSync(file, "utf8")), built.models)),
		);
	else if (command === "--report")
		console.log(report(built.models, readJSON(file)));
	else if (command === "--write") writeFileSync(output, json(built));
	else {
		if (readFileSync(output, "utf8") !== json(built))
			throw new Error("capability.json is stale; run make capability");
		console.log(
			`Capability drift check passed (${Object.keys(built.models).length} models)`,
		);
	}
}

if (
	process.argv[1] &&
	import.meta.url === pathToFileURL(process.argv[1]).href
) {
	try {
		main(process.argv.slice(2));
	} catch (error) {
		console.error(`capability: ${error.message}`);
		process.exitCode = 1;
	}
}
