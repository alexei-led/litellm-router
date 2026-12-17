import assert from "node:assert/strict";
import { readFileSync, writeFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

const tiers = ["micro", "low", "medium", "high"];
const efforts = new Set(["none", "low", "medium", "high", "xhigh", "max"]);
const effortOf = (effort) => effort ?? "none";
const pick = (obj, keys) =>
  Object.fromEntries(
    keys
      .split(" ")
      .filter((k) => obj?.[k] != null)
      .map((k) => [k, obj[k]]),
  );
const COST_SOURCE = {
  HorizonUSD: "lib/auto-engine.mjs:271–289 (native upper estimate)",
  ColdWriteUSD: "lib/cost.mjs:116–122 coldWriteUsd",
  SwitchTaxUSD: "lib/cost.mjs:127–132 switchingTaxUsd",
  DowngradeTaxUSD: "lib/cost.mjs:173–183 downgradeTaxUsd",
};
const AUTO_POLICY =
  "upgradeVotes upgradeBase upgradeSlope upgradePivotUsd jumpConfidence downgradeVotes downgradeMass downgradeSlope downgradePivotUsd downgradeHorizonTurns continuationMass escalationHoldTurns cashCapUsd activityMass reviewEveryRequests minDwellRequests inLoopMoveBar";

function gatewayConfig(config, defaultAlias) {
  const models = Object.fromEntries(
    Object.entries(config.models).map(([alias, model]) => {
      const slots = model.efforts.length ? model.efforts : ["none"];
      const capability = Object.fromEntries(
        slots.flatMap((e) => {
          const cap = model.capability?.[model.efforts.length ? e : "default"];
          return cap == null ? [] : [[e, cap]];
        }),
      );
      return [
        alias,
        {
          ...pick(
            model,
            "id input output cacheRead longContext offPeak contextWindow imageInput strength autoUse",
          ),
          imageInput: model.imageInput !== false,
          gateway_model: model.id,
          provider: "mock",
          billing: "credits",
          efforts: Object.fromEntries(slots.map((e) => [e, {}])),
          ...(Object.keys(capability).length ? { capability } : {}),
        },
      ];
    }),
  );
  const candidateOrder = Object.keys(models);
  const defaultModel = models[defaultAlias] ?? models[candidateOrder[0]];
  if (
    !defaultModel ||
    candidateOrder.some(alias => /\s/u.test(alias)) ||
    Object.values(models).some((m) => Object.keys(m.efforts).some((e) => !efforts.has(e)))
  )
    return null;
  const routes = Object.fromEntries(
    tiers.map((tier) => {
      const old = config.routes[tier];
      const model = Object.hasOwn(models, old.model) ? old.model : candidateOrder[0];
      const slots = models[model].efforts;
      const effort = Object.hasOwn(slots, effortOf(old.effort))
        ? effortOf(old.effort)
        : Object.keys(slots)[0];
      return [tier, { model, effort }];
    }),
  );
  return {
    models,
    candidateOrder,
    routes,
    aliasDefaults: { "router/auto": defaultModel.gateway_model },
    baselineTier: config.baselineTier,
    activityRouting: config.activityRouting,
    rollout: { engine: "auto", state: "shadow" },
    policy: pick(config.policy, AUTO_POLICY),
    cache: {
      ...pick(config.cache, "mode writeMultiplier ttlMs warmMarginMs"),
      effortScope: config.cache.effortScope ?? "shared",
    },
  };
}

// Contract §9 emits the point, pin, escalation or gate reason instead of the
// native engine's move outcome. Preserve the native outcome separately.
function wireReason(input, golden, costInputs) {
  const selected = golden.target.route;
  const selectedCap = golden.target.capability ?? -1;
  const price = (r) => costInputs[JSON.stringify([r.model, effortOf(r.effort)])]?.move.horizonUSD ?? Infinity;
  const preferredHeld = golden.candidates.some(c => c.reasons.length === 1 && c.reasons[0] === "held-out" &&
      (selected == null || ((c.capability ?? -1) >= golden.target.requirement && selectedCap < golden.target.requirement) ||
       ((c.capability ?? -1) >= golden.target.requirement && selectedCap >= golden.target.requirement && price(c.route) < price(selected))));
  if (preferredHeld) return "hold";
  if (input.keyword) return "keyword";
  if (input.pin != null && golden.move.route) return "pin_model";
  if (!golden.move.route) return "gate_rejected";
  if (golden.demand.escalated) return "escalation";
  if (!input.advice) return "classifier_unavailable";
  return input.facts.midTurn ? "pinned" : "new_ask";
}

function proposal(call, costs, native, state) {
  const { legacyInput: old, golden } = call;
  const { config, facts, advice, now } = old;
  const candidate = golden.candidates.find((c) => c.incumbent);
  const incumbent = candidate?.route;
  const catalog = gatewayConfig(config, incumbent?.model);
  // Legacy native sessions can keep arbitrary numeric/unresolved effort and
  // missing defaults (D21, AD-64). Keep the original stages, not a fake pin.
  if (
    !catalog ||
    !incumbent ||
    !efforts.has(effortOf(incumbent.effort)) ||
    (incumbent.effort == null && config.models[incumbent.model]?.efforts.length) ||
    golden.candidates.some((c) => c.reasons.includes("cash-cap"))
  )
    return call;
  const T = state?.turn ?? 0;
  const cap = Math.max(config.policy.upgradeVotes, config.policy.downgradeVotes);
  const requestedModel =
    old.pin == null ? "router/auto" : `router/pin-${tiers[old.pin] ?? old.pin}`;
  const currentModel = config.models[incumbent.model]?.id;
  const costInputs = {};
  const arm = (c) => ({
    known: c?.estimate != null,
    warm: c?.cache === "fresh",
    coldWriteKnown: c?.coldWriteUsd != null,
    coldWriteUSD: c?.coldWriteUsd ?? 0,
    firstUSD: c?.estimate?.maxUsd ?? 0,
    horizonUSD: c?.estimate?.maxUsd ?? 0,
  });
  const priced = (r) => (typeof r.effort === "number" ? { ...r, effort: null } : r);
  for (const c of golden.candidates) {
    const known = Boolean(candidate?.estimate && c.estimate);
    const args = [config, priced(c.route), priced(incumbent), facts, now];
    const taxes = known
      ? {
          switchTaxUSD: Math.max(0, costs.switchingTaxUsd(...args)),
          downgradeTaxUSD: costs.downgradeTaxUsd(...args, config.policy.downgradeHorizonTurns),
        }
      : {};
    costInputs[JSON.stringify([c.route.model, effortOf(c.route.effort)])] = {
      known,
      stay: arm(candidate),
      move: arm(c),
      ...taxes,
    };
  }
  const allowed = Object.values(config.models)
    .filter(
      (m) =>
        native.isModelAllowed(m.id, old.availableModels, old.nativeModel) &&
        !(facts.ineligible ?? []).some(
          (id) => native.canonicalModel(id) === native.canonicalModel(m.id),
        ),
    )
    .map((m) => m.id);
  const held = Object.fromEntries(
    Object.values(config.models)
      .filter((m) =>
        old.held?.some((id) => native.canonicalModel(id) === native.canonicalModel(m.id)),
      )
      .map((m) => [m.id, new Date(now + 1).toISOString()]),
  );
  const probabilities = Object.fromEntries([...tiers, "uncertain"].map(t => [t, advice?.probabilities?.[t] ?? 0]));
  const sum = Object.values(probabilities).reduce((a,b) => a+b, 0);
  if (sum < 1) probabilities.uncertain += 1 - sum; // Preserve native rated-tier mass.
  const phase = advice?.phase?.choice;
  const activity = native.adviceActivity(config, advice);
  const selected = golden.move.route;
  const reply = facts.lastRequest;
  const obs = {};
  // Native cache entries only carry prefix evidence. The last reply supplies
  // measured usage for its own model and, when scoped separately, its effort.
  const served = Object.values(catalog.models).find(m => m.id === reply?.model);
  const effort = catalog.cache.effortScope === "shared" ? "" : effortOf(reply?.effort);
  if (served && (effort === "" || Object.hasOwn(served.efforts, effort)) &&
      [reply.at, reply.tokens, reply.outputTokens].every(n => Number.isSafeInteger(n) && n >= 0)) {
    obs[`${served.provider}/${served.gateway_model}//${effort}`] = {
      at: reply.at,
      reads: reply.cacheReadTokens ?? 0,
      in: reply.tokens,
      out: reply.outputTokens,
    };
  }
  return {
    ...call,
    catalog,
    costInputs,
    input: {
      Now: new Date(now).toISOString(),
      Turn: facts.midTurn && call.caller?.fn === "autoRoute" ? "continuation" : "new_ask",
      RequestedModel: requestedModel,
      Mode: old.mode ?? config.routingMode?.mode ?? config.mode,
      View: { HasImages: Boolean(facts.hasImages) },
      InputTokens: costs.nextContextTokens(facts),
      CompletedSince: Boolean(facts.downAllowed),
      Progress: Boolean(facts.progress),
      AllowedModels: [...new Set(allowed)],
      HeldModels: held,
      Failure: facts.failure
        ? { Signature: facts.failure.signature, Index: facts.failure.index ?? 0 }
        : null,
      Advice: advice
        ? {
            tier: advice.choice,
            p: probabilities,
            conf: advice.activity?.probabilities?.[advice.activity.choice] ?? advice.confidence,
            act: activity ?? "uncertain",
            continuation: advice.continuation,
            phase: phase ? { choice: phase, p: advice.phase.probabilities?.[phase] } : undefined,
          }
        : null,
      Auto: { DefaultEffort: effortOf(incumbent.effort) },
      Scope: {
        n: T + 1,
        rd: old.startup ? 0 : 1,
        pin: currentModel
          ? { m: currentModel, e: effortOf(incumbent.effort), d: "mock", seq: T, tier: null }
          : undefined,
        auto: {
          ...(!old.startup && state
            ? { ...pick(state, "demand demandCause routedDemand headroom") }
            : {}),
          cc: old.changeCause ?? undefined,
          act: old.activity ?? null,
          be: Boolean(old.boundedExecute),
          ep: state?.headroom ? T : undefined,
          fb: old.incumbentOrigin === "external-fallback" ? T : undefined,
        },
        vote: {
          l: (state?.votes ?? []).map((v, i, vs) => [
            tiers[v],
            Math.max(0, T - vs.length + i + 1),
            cap,
          ]),
          m: facts.historyMeasured === false ? 0 : 1,
          t: T,
          dwell: facts.dwellAllowed === false ? 0 : config.policy.minDwellRequests,
        },
        fail: {
          esc: state?.escalatedSignature ?? null,
          idx: state?.escalatedIndex ?? null,
          hold: state?.holdUntilTurn ?? 0,
        },
        cache: obs,
      },
    },
    expected: {
      alias: selected?.model ?? null,
      model: config.models[selected?.model]?.id ?? null,
      effort: selected ? effortOf(selected.effort) : null,
      outcome: old.pin != null && !selected ? "no-route" : golden.move.reason,
      reason: wireReason(old, golden, costInputs),
      demand: golden.demand.raw,
      demandOutcome: golden.demand.reason,
      requirement: golden.target.requirement,
      accept:
        golden.move.move || golden.move.reason === "same-route"
          ? golden.move.state.routedDemand
          : null,
    },
  };
}

// These calls test one policy stage in isolation. Keep the fixture's original
// inputs and price the native arms independently so Go can re-run that stage.
function stageProjection(call, costs, native) {
  const old = call.legacyInput;
  if (call.fn === "autoCatalogKey") {
    const [config, args] = old;
    const catalog = gatewayConfig(config);
    if (!catalog) return call;
    const allowed = Object.entries(config.models).filter(([alias,m]) =>
      native.isModelAllowed((args.models ?? config.models)[alias].id,args.availableModels,args.nativeModel)).map(([,m]) => m.id);
    return {...call,catalog,input:{AllowedModels:allowed}};
  }
  if (!["initialIncumbentState", "decideMove", "assessCandidates"].includes(call.fn)) return call;
  const { config, incumbent, facts, now = 0, activity, mode } = old;
  const nativeCandidates = call.fn === "assessCandidates" ? call.golden : old.candidates;
  const current = nativeCandidates?.find(c => c.incumbent)?.route ?? incumbent;
  const catalog = gatewayConfig(config,current?.model);
  if (!catalog || !current || typeof current.effort === "number") return call;
  const m = catalog.models[current.model];
  const effort = effortOf(current.effort ?? facts.effort);
  if (typeof effort !== "string") return call;
  const costInputs = {};
  for (const c of nativeCandidates ?? []) {
    if (!c.estimate || !config.models[c.route.model] || !config.models[current.model]) continue;
    const args = [config,c.route,current,facts,now];
    const incumbent = nativeCandidates.find(c => c.incumbent);
    costInputs[JSON.stringify([c.route.model,effortOf(c.route.effort)])] = {
      Known:true,
      Stay:{Known:true,HorizonUSD:incumbent?.estimate?.maxUsd ?? 0},
      Move:{Known:true,HorizonUSD:c.estimate.maxUsd},
      SwitchTaxUSD:Math.max(0,costs.switchingTaxUsd(...args)),
      DowngradeTaxUSD:costs.downgradeTaxUsd(...args,config.policy.downgradeHorizonTurns)
    };
  }
  const allowed = Object.values(catalog.models).filter(m => native.isModelAllowed(m.id,old.availableModels,old.nativeModel) &&
      !(facts.ineligible ?? []).some(id => native.canonicalModel(id) === native.canonicalModel(m.id))).map(m => m.id);
  const held = Object.fromEntries((old.held ?? []).map(m => [m,new Date(now+1).toISOString()]));
  const eligibilityExclusions = call.fn === "assessCandidates" ? nativeCandidates
    .filter(c => c.reasons.length === 1 && c.reasons[0] === "context-unknown")
    .map(c => ({ route:c.route,
      why:"Native rejects a smaller window without measured context; gateway uses the projected 80% fit.",
      ref:"lib/auto-engine.mjs:254-259; docs/contract.md §10 (Cross-provider moves)" })) : [];
  return {...call,catalog,costInputs,...(eligibilityExclusions.length ? {eligibilityExclusions} : {}),input:{Now:new Date(now).toISOString(),Turn:"new_ask",RequestedModel:"router/auto",
    Mode: mode ?? config.routingMode?.mode ?? config.mode, AllowedModels:allowed,HeldModels:held,
    View:{HasImages:Boolean(facts.hasImages)},InputTokens:costs.nextContextTokens(facts),
    CompletedSince:Boolean(facts.downAllowed),Progress:Boolean(facts.progress),
    Scope:{pin:m ? {m:m.gateway_model,e:effort,d:"mock",seq:1,tier:null} : null,
      auto:{act:activity ?? null},vote:{l:[],m:facts.historyMeasured === false ? 0 : 1,
      dwell:facts.dwellAllowed ? config.policy.minDwellRequests : 0}}
  }};
}

// The native test checks the full Cartesian product. Keep a bounded Go witness
// set spanning sparse caps, every effort rank, ties, incumbents and cost order.
function matrixWitness({ candidates, demand }) {
  const caps = JSON.stringify(candidates.map(c => c.capability));
  return ["[null,null,null]", "[null,0,3]", "[0.5,1,1.5]", "[2,2.5,3]", "[3,3,3]"].includes(caps) &&
    [0, 1.5, 3].includes(demand);
}

// Keep only policy configuration, not native service setup or classifier endpoints.
function policySnapshot(call) {
  const compact = old => ({ ...old, config: pick(old.config,
    "models routes baselineTier activityRouting mode routingMode policy cache") });
  const old = call.legacyInput;
  if (old?.config) return { ...call, legacyInput: compact(old) };
  if (call.fn === "takeAutoAdvice") return { ...call, legacyInput: [pick(old[0], "activityRouting policy"), old[1], old[2]] };
  if (call.fn === "autoCatalogKey") return { ...call, legacyInput: [pick(old[0],
    "models routes baselineTier activityRouting mode routingMode policy cache"), old[1]] };
  if (call.fn === "continueProposal") return { ...call, legacyInput: [compact(old[0]), pick(old[1], "state boundedExecute demandResult")] };
  return call;
}

const nonPolicy = {
  "trace loop preserves explicit routed-history marker and does not invent freshness for legacy histories":
    ["legacy replay trace hydration", "AD-66"],
  "fresh auto sessions start on for catalog-only models and off for models outside the catalog": [
    "native session startup enablement",
    "D21",
  ],
  "a view read failure cannot bypass the frozen auto mode exclusion": [
    "native view failure and hook fallback; no Auto policy call",
    "AD-61",
  ],
  "turning auto off during classification lets the manual native request through": [
    "native hook cancellation while classifier is in flight",
    "AD-66",
  ],
};

export async function exportAuto(oldRepo, revision, file, check, { cases, source }) {
  const load = (path) => import(pathToFileURL(resolve(oldRepo, path)));
  const [costs, route, canonical, activity] = await Promise.all([
    load("lib/cost.mjs"),
    load("lib/route.mjs"),
    load("lib/providers.mjs"),
    load("lib/auto-route.mjs"),
  ]);
  const vectors = [],
    exclusions = [];
  const files = Object.fromEntries(
    source.map((path) => [path, { total: 0, vectors: 0, exclusions: 0 }]),
  );
  for (const { name, source, line, calls } of cases) {
    const counts = files[source];
    counts.total++;
    if (!calls.length) {
      assert(Object.hasOwn(nonPolicy, name), `No policy call captured: ${source}:${line} ${name}`);
      const [why, ref] = nonPolicy[name];
      exclusions.push({ name, source, line, why, ref });
      counts.exclusions++;
      continue;
    }
    const captured = [];
    const omitted = new Map();
    const omit = (ref, why) => {
      const key = `${ref}: ${why}`;
      omitted.set(key, { ref, why, calls: (omitted.get(key)?.calls ?? 0) + 1 });
    };
    const monotonic = name === "mode capability monotonicity over differing prices, sparse capabilities, unknowns and incumbent ties";
    const proposals = calls.some(c => c.fn === "proposeAutoRoute");
    for (const c of calls) {
      if (monotonic && !matrixWitness(c.legacyInput)) continue;
      if (c.parent && !["proposeAutoRoute", "continueProposal"].includes(c.fn) &&
          !(c.fn === "assessCandidates" && c.parent === "continueProposal")) continue;
      if (c.fn === "autoRoute" && (proposals || calls.some(x => x.caller === c && x.fn === "continueProposal"))) continue;
      if (c.fn === "continueProposal") {
        omit("§7.3 continuation", `native plain continuation at ${source}:${line} recomputes demand acceptance; gateway uses the pinned path`);
        continue;
      }
      const candidates = c.golden?.candidates ?? c.legacyInput?.candidates ??
        (c.fn === "assessCandidates" ? c.golden : null);
      if (candidates?.some(x => x.reasons?.includes("cash-cap"))) {
        omit("AD-67", "legacy cold-cash-cap prefilter removes a candidate before selection");
        continue;
      }
      if (c.error) {
        omit("AD-46", `invalid helper argument at ${source}:${line} is validated at the gateway boundary`);
        continue;
      }
      if (c.fn === "selectTarget" && c.golden?.reason === "escalation-unknown") {
        omit("§7.3 escalation: stronger must be declared", `legacy subcase at ${source}:${line} escalates to undeclared capability`);
        continue;
      }
      if (c.fn === "proposeAutoRoute") {
        if (source === "test/auto-engine.test.mjs" && line === 1049 && c.golden.move.reason === "escalation-unknown") {
          const row = c.legacyInput.state.demand === 0 ? 1069 : 1078;
          omit("§7.3 escalation: stronger must be declared", `legacy subcase at ${source}:${row} escalates to undeclared capability`);
          continue;
        }

        if (!c.legacyInput.advice && c.legacyInput.pin == null && !c.golden.demand.escalated) {
          omit("D30", "§9 outage rule replaces the legacy serving move without advice");
          // Demand and selection are still comparable independently of the serving outage rule.
          const stage = calls.find(x => x.caller === c && x.fn === "selectTarget");
          const demand = calls.find(x => x.caller === c && x.fn === "advanceDemand");
          assert(stage && demand, `Missing stages for ${source}:${line} ${name}`);
          if (stage.legacyInput.candidates.some(c => typeof c.route.effort === "number" || !c.selectable)) {
            omit("D21 / AD-64", `legacy target at ${source}:${line} relies on a native-only effort or session candidate`);
          } else if (stage.golden.reason !== "escalation-unknown") captured.push(stage);
          else omit("§7.3 escalation: stronger must be declared", `legacy subcase at ${source}:${line} escalates to undeclared capability`);
          captured.push(demand);
          continue;
        }
        const advance = calls.find(x => x.caller === c && x.fn === "advanceDemand");
        assert(advance, `Missing demand input for ${source}:${line} ${name}`);
        const target = c.golden.candidates.find(x => x.route.model === c.golden.target.route?.model && x.route.effort === c.golden.target.route?.effort);
        const { config, facts, pin } = c.legacyInput;
        const ids = Object.values(config.models).map(m => m.id);
        if (new Set(ids).size !== ids.length) {
          omit("AD-84", `native proposal at ${source}:${line} has two catalog aliases in one gateway group (docs/contract.md §8)`);
          captured.push(advance);
          continue;
        }
        let limitation;
        if (!config.models[c.golden.candidates.find(x => x.incumbent)?.route.model]) {
          limitation = ["D21", `native incumbent at ${source}:${line} is outside the catalog and has no gateway alias default`];
        } else if (c.golden.candidates.some(x => x.reasons.includes("context-unknown"))) {
          limitation = ["contract.md §10 Compatibility gate", `legacy context-unknown filter at ${source}:${line} differs from projected 80% fit`];
        } else if (c.legacyInput.boundedExecute && !activity.adviceActivity(config,c.legacyInput.advice)) {
          limitation = ["§7.3 activity evidence", `synthetic boundedExecute at ${source}:${line} lacks accepted activity and execute phase`];
        } else if (facts.midTurn && (pin == null || c.caller?.legacyInput[3]?.continuation)) {
          limitation = ["§7.3 continuation", "gateway continuation uses the persisted pin rather than running a fresh proposal"];
        } else if (target && !target.incumbent && target.cache !== "fresh" && target.coldWriteUsd > config.policy.cashCapUsd &&
          config.models[target.route.model]?.billing === "plan") {
          limitation = ["AD-65", "native plan billing bypasses the cold cash gate; credits projection does not"];
        }
        const projected = limitation ? c : proposal(c, costs, { ...route, ...canonical, ...activity }, advance.legacyInput.state);
        if (projected === c) {
          omit(...(limitation ?? ["D21 / AD-64", "native alias or native effort cannot be represented in a gateway proposal"]));
          const stage = calls.find(x => x.caller === c && x.fn === "selectTarget");
          assert(stage, `Missing target input for ${source}:${line} ${name}`);
          if (stage.legacyInput.candidates.some(c => typeof c.route.effort === "number" || !c.selectable)) {
            omit("D21 / AD-64", `legacy target at ${source}:${line} relies on a native-only effort or session candidate`);
          } else captured.push(stage);
          captured.push(advance);
        } else captured.push(projected);
      } else if (c.fn === "selectTarget" && c.legacyInput.candidates.some(c => typeof c.route.effort === "number" || !c.selectable)) {
        omit("D21 / AD-64", `legacy target at ${source}:${line} relies on a native-only effort or session candidate`);
      } else if (c.fn === "assessCandidates" && name.startsWith("range boundaries")) {
        omit("AD-46", `malformed capability at ${source}:${line} is rejected at catalog load, not normalized to unknown`);
      } else if (c.fn === "assessCandidates" && c.golden.some(x => typeof x.route.effort === "number" || !x.selectable)) {
        omit("D21 / AD-64", `native numeric or unresolved effort at ${source}:${line} cannot be evaluated by the gateway`);
      } else if (c.fn === "assessCandidates" && /^(the output estimate|an output estimate|after a one-turn pin|a reply from a model|a model without efforts)/.test(name)) {
        omit("AD-65", `native per-effort output scale estimates at ${source}:${line} use the old range-cost model`);
      } else captured.push(stageProjection(c,costs,{...route,...canonical}));
    }
    const unique = [...new Map(captured.map(policySnapshot).map(c => [JSON.stringify(c), c])).values()];
    if (!unique.length) {
      assert(omitted.size, `No comparable policy call: ${source}:${line} ${name}`);
      exclusions.push({ name, source, line, why: [...omitted.values()].map(x=>x.why).join("; "), ref: [...new Set([...omitted.values()].map(x=>x.ref))].join(", ") });
      counts.exclusions++;
      continue;
    }
    vectors.push({ name, source, line, calls: unique, ...(omitted.size ? { omitted: [...omitted.values()] } : {}),
      ...(monotonic ? { invariant: "quality capability never below cost capability", nativeChecks: calls.length / 2 } : {}) });
    counts.vectors++;
  }
  assert.equal(
    cases.length,
    137,
    "Audit the four reference suites before changing their expected count",
  );
  const list = (rows) => `[\n${rows.map((row) => "    " + JSON.stringify(row)).join(",\n")}\n  ]`;
  const prefix = JSON.stringify({ revision, source, files, costSource: COST_SOURCE }, null, 2).slice(0, -2);
  const json = `${prefix},\n  "exclusions": ${list(exclusions)},\n  "vectors": ${list(vectors)}\n}\n`;
  if (check)
    assert(
      readFileSync(file, "utf8") === json,
      "auto.json differs; regenerate with the recorded native checkout",
    );
  else writeFileSync(file, json);
  console.log(
    `${revision}: Auto ${vectors.length} vectors, ${exclusions.length} exclusions, ${cases.length} total`,
  );
}
