import assert from "node:assert/strict";
import { AsyncLocalStorage } from "node:async_hooks";
import { registerHooks } from "node:module";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

const source = ["auto-engine", "auto-startup", "auto-activity", "hook-auto"].map(
  (name) => `test/${name}.test.mjs`,
);
const functions = {
  "lib/auto-engine.mjs":
    "advanceDemand assessCandidates decideMove initialIncumbentState proposeAutoRoute selectTarget capabilityOf",
  "lib/auto-route.mjs": "autoRoute autoCatalogKey takeAutoAdvice takeObservedActivity keywordPin continueProposal",
};

export async function autoReference(oldRepo) {
  const root = pathToFileURL(`${resolve(oldRepo)}/`).href;
  const active = new AsyncLocalStorage();
  const cases = [];
  // Observe calls in memory; the original checkout and assertion bodies are untouched.
  const hook = registerHooks({
    load(url, context, next) {
      const loaded = next(url, context);
      const path = url.startsWith(root) ? url.slice(root.length).split("?")[0] : "";
      if (!source.includes(path) && !Object.hasOwn(functions, path)) return loaded;
      const bridge = `import {trace, wrapTest} from ${JSON.stringify(import.meta.url)};\n`;
      let body = loaded.source.toString();
      if (source.includes(path)) {
        body = body.replace(
          /^import (?:test|\{ test \}) from 'node:test';$/m,
          `import {test as nodeTest} from 'node:test'; const test = wrapTest(nodeTest, ${JSON.stringify(path)});`,
        );
      } else {
        const names = functions[path].split(" ");
        body = body.replace(
          new RegExp(`^(export )?function (${names.join("|")})\\(`, "gm"),
          (_, exported, name) =>
            `${exported ?? ""}function ${name}(...args) { return trace(${JSON.stringify(name)}, original_${name}, args); }\nfunction original_${name}(`,
        );
      }
      return { ...loaded, source: body + "\n" + bridge };
    },
  });
  try {
    return await registry.run({ active, cases }, async () => {
      for (const path of source) await import(new URL(path, root));
      await Promise.all(cases.map((c) => c.done));
      for (const c of cases)
        assert.equal(c.passed, true, `Reference failed: ${c.source}: ${c.name}`);
      return { source, cases };
    });
  } finally {
    hook.deregister();
  }
}

const registry = new AsyncLocalStorage();
export function wrapTest(test, source) {
  return (name, fn) => {
    const { active, cases } = registry.getStore();
    const line = Number(new Error().stack.split("\n")[2].match(/:(\d+):\d+\)?$/)[1]);
    const c = { name, source, line, calls: [] };
    cases.push(c);
    c.done = test(name, async (t) => {
      if (!fn.toString().includes("mock.timers.enable"))
        t.mock.timers.enable({ apis: ["Date"], now: Date.parse("2026-11-17T10:00:00Z") });
      await active.run(c, () => fn(t));
      c.passed = !t.signal.aborted;
    });
    return c.done;
  };
}

export function trace(fn, original, args) {
  const c = registry.getStore()?.active.getStore();
  if (!c) return original(...args);
  if (fn === "capabilityOf" && c.parent) return original(...args);
  const parent = c.parent;
  const snapshot = value => JSON.parse(JSON.stringify(value));
  const details = { fn, parent: parent?.fn, legacyInput: snapshot(args.length === 1 ? args[0] : args) };
  Object.defineProperty(details, "caller", { value: parent });
  c.parent = details;
  try {
    const result = original(...args);
    details.golden = fn === "takeAutoAdvice" || fn === "takeObservedActivity"
      ? snapshot(fn === "takeAutoAdvice" ? args[1] : args[0])
      : result === undefined ? null : snapshot(result);
    return result;
  } catch (error) {
    details.error = { name: error.name, message: error.message };
    throw error;
  } finally {
    c.parent = parent;
    c.calls.push(details);
  }
}
