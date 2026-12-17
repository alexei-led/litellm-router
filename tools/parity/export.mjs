import assert from 'node:assert/strict';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { referenceCases } from './reference.mjs';
import { exportAuto } from './auto-export.mjs';
import { autoReference } from './auto-reference.mjs';

const [oldRepo, flag, ...extra] = process.argv.slice(2);
assert(oldRepo && (!flag || flag === '--check') && !extra.length, 'usage: node tools/parity/export.mjs <old-repo-path> [--check]');
const output = fileURLToPath(new URL('../../src/service/internal/policy/testdata/parity/', import.meta.url));
const auto = await autoReference(oldRepo);
const { revision, source, cases } = await referenceCases(oldRepo);
if (flag !== '--check') mkdirSync(output, { recursive: true });
await exportAuto(oldRepo, revision, resolve(output, 'auto.json'), flag === '--check', auto);
const load = (path) => import(pathToFileURL(resolve(oldRepo, path)));
const [costs, { chooseRoute, economicConfig }, { decide }] = await Promise.all([
  load('lib/cost.mjs'), load('lib/route.mjs'), load('lib/policy.mjs'),
]);
const tiers = ['micro', 'low', 'medium', 'high'];
const configs = {};
const exclusions = [];
const vectors = [];
const exclude = (name, c, why, ref) => exclusions.push({ name, source: name, fn: c.fn, config: c.configName, why, ref });

for (const [name, c] of cases) {
  if (c.fn === 'emptyLoop') {
    exclude(name, c, 'native model initializes a session cell', 'D21');
    continue;
  }
  if (c.configName === 'mixed') {
    exclude(name, c, 'empty effort list and session effort inheritance', 'AD-64');
    continue;
  }
  if (c.result.tier === null) {
    exclude(name, c, 'uses the native session model instead of alias passthrough', 'D21');
    continue;
  }
  if (['context-fit', 'context-unknown', 'context-full', 'model-unavailable'].includes(c.result.reason)) {
    exclude(name, c, 'native context or availability reselection changes the outcome', 'AD-61');
    continue;
  }
  configs[c.configName] ??= translate(c.config);
  const cfg = { ...c.config, models: Object.fromEntries(Object.entries(c.config.models).map(([k, m]) => [k, { ...m, billing: 'credits' }])) };
  const derived = Object.values(c.config.routes).some(r => c.config.models[r.model].billing !== 'credits');
  const { input } = c;
  const { facts } = input;
  const result = !derived || c.fn === 'continueRoute' ? c.result
    : c.fn === 'decide' ? decide({ config: cfg, facts, advice: input.advice, state: c.state, baseline: 'low', now: input.now })
    : chooseRoute(cfg, c.loop, input).decision;
  const { tier, reason: outcome, estimate } = result;
  const r = cfg.routes[tier];
  const model = result.model ?? cfg.models[r.model].id;
  const effort = result.effort ?? r.effort;
  const continuation = c.fn === 'continueRoute';
  const clock = c.state ?? c.loop.state;
  const k = Math.max(cfg.policy.upgradeVotes, cfg.policy.downgradeVotes);
  const incumbent = continuation ? tier : facts.lastRoute ?? cfg.baselineTier;
  const from = cfg.routes[incumbent];
  const fromModel = cfg.models[from.model];
  const now = input.now;
  const observations = {};
  const deployments = {};
  for (const [alias, m] of Object.entries(cfg.models)) {
    const id = c.loop?.resolutions[m.id] ?? m.id;
    deployments[alias] = id;
    const obs = facts.models[id];
    if (facts.historyMeasured && (obs || alias === from.model)) {
      observations[`mock/${m.id}/${id}/`] = { at: obs?.lastAt ?? facts.lastRequest.at, reads: obs?.prefixTokens ?? 0, in: facts.contextTokens, out: facts.lastRequest.outputTokens };
    }
  }
  const advice = input.advice && {tier: input.advice.choice, act: 'uncertain', conf: input.advice.confidence, p: input.advice.probabilities, continuation: input.advice.continuation};
  const allow = c.continuation?.availableModels ?? input.availableModels ?? Object.keys(cfg.models);
  const wireReason = outcome === 'pinned' ? (continuation ? 'pinned' : 'pin_model')
    : outcome === 'no-advice' ? 'classifier_unavailable' : outcome === 'escalation' || (outcome === 'cash-gate' && facts.failure && clock.escalatedSignature !== facts.failure.signature && incumbent !== 'high') ? 'escalation' : 'new_ask';
  const economic = c.fn === 'decide' ? cfg : economicConfig(cfg, c.loop);
  const costInputs = continuation || input.pin ? {} : legacyInputs(economic, facts, input.advice, clock, estimate, tier, outcome, now);
  vectors.push({ name, source:name, fn:c.fn, config:c.configName, derived, golden:c.result,
    input:{
      Turn:continuation ? 'continuation' : 'new_ask', Now:new Date(now).toISOString(),
      RequestedModel:input.pin && !continuation ? `router/pin-${input.pin}` : 'router/auto',
      AllowedModels:allow.filter(a=>cfg.models[a] && !c.loop?.ineligible.includes(cfg.models[a].id)).map(a=>cfg.models[a].id),
      InputTokens:c.continuation?.contextTokens ?? facts.contextTokens,
      Deployments:deployments, Advice:advice,
      Failure:facts.failure ? {Signature:facts.failure.signature,Index:facts.failure.index} : null,
      Scope:{ n:clock.turn+1, pin:{ m:fromModel.id,e:from.effort,d:'mock',seq:clock.turn,tier:incumbent },
        vote:{ l:clock.votes.filter(v=>tiers.includes(v.tier)).map(v=>[v.tier,v.turn,k]), m:facts.historyMeasured ? 1 : 0,t:clock.turn },
        fail:{ esc:clock.escalatedSignature,hold:clock.holdUntilTurn }, cache:observations },
    },
    expected:{ tier, model, effort, outcome, reason:wireReason, estimate:estimate ?? null, comparison:result.comparison ?? null }, costInputs,
  });
}

// Capture only prices actually read by decide. Native Table cases in these
// catalogs have no activity or keyword override and each adjacent tier differs.
// Replay the native policy with the captured inputs to validate the oracle.
function legacyInputs(config, facts, advice, state, golden, tier, outcome, now) {
  const byTier = {};
  const derived = new Set();
  const notes = {
    switchTaxUSD:'lib/cost.mjs:127–132 switchingTaxUsd',
    downgradeTaxUSD:'lib/cost.mjs:173–183 downgradeTaxUsd',
    coldWriteUSD:'lib/cost.mjs:116–122 coldWriteUsd',
    warm:'lib/cost.mjs:85–89 isWarm',
  };
  const args = { config, facts, advice, state, baseline:config.baselineTier, now };
  const keyToTier = new Map(tiers.map(t => [costs.routeCacheKey(config,config.routes[t],facts.effort),t]));
  const aliasToTier = new Map(tiers.map(t => [config.routes[t].model,t]));
  const cell = (t) => byTier[t] ??= { known:true, move:{}, stay:{} };
  const routeTier = (r) => tiers.find(t => config.routes[t].model === r.model && config.routes[t].effort === r.effort);
  // The final estimate belongs to the proposed target when pending, and to
  // the chosen landing when a downgrade passed its bar (including dwell).
  const offered = [];
  let cashTarget;
  const traces = {
    ...costs,
    switchingTaxUsd(...xs) {
      const t=routeTier(xs[1]);
      offered.push(t);
      return cell(t).switchTaxUSD = Math.max(0,costs.switchingTaxUsd(...xs));
    },
    downgradeTaxUsd(...xs) {
      const t=routeTier(xs[1]);
      offered.push(t);
      return cell(t).downgradeTaxUSD = costs.downgradeTaxUsd(...xs);
    },
    coldWriteUsd(...xs) {
      const t=offered.at(-1) ?? aliasToTier.get(xs[1]);
      cashTarget=t;
      return cell(t).move.coldWriteUSD = costs.coldWriteUsd(...xs);
    },
  };
  const reference = decide({ ...args, costs:traces });
  assert.equal(reference.tier,tier,`legacy trace tier for ${facts.lastRoute}->${advice?.choice}`);
  assert.equal(reference.reason,outcome,`legacy trace reason for ${facts.lastRoute}->${advice?.choice}`);
  const estimated = outcome === 'downgrade-pending' ? offered[0] : offered.at(-1);
  for (const [t,c] of Object.entries(byTier)) {
    for (const field of ['switchTaxUSD','downgradeTaxUSD']) if (c[field] !== undefined) {
      if (t === estimated && golden?.taxUsd !== undefined) {
        assert(Math.abs(c[field]-golden.taxUsd)<=1e-9);
        c[field]=golden.taxUsd;
      } else derived.add(field);
    }
  }
  if (cashTarget) {
    let target=cashTarget;
    if (!offered.length && facts.failure) target=tiers[tiers.indexOf(facts.lastRoute ?? config.baselineTier)+1] ?? cashTarget;
    if (target !== cashTarget) {
      cell(target).move=cell(cashTarget).move;
      delete byTier[cashTarget];
    }
    const { move }=cell(target);
    move.coldWriteKnown=true;
    if (golden?.coldUsd !== undefined) {
      assert(Math.abs(move.coldWriteUSD-golden.coldUsd)<=1e-9);
      move.coldWriteUSD=golden.coldUsd;
    } else derived.add('coldWriteUSD');
  }
  const warm = (r) => costs.isWarm(facts.models[costs.routeCacheKey(config,r,facts.effort)],now,config.cache);
  // A successful escalation only checks warmth and can have no estimate.
  if (outcome === 'escalation') cell(tier);
  for (const [t,c] of Object.entries(byTier)) {
    const current=config.routes[facts.lastRoute ?? config.baselineTier];
    const incumbentWarm=warm(current), moveWarm=warm(config.routes[t]);
    c.stay.warm=incumbentWarm;
    c.move.warm=moveWarm;
    if (typeof golden?.cache !== 'object' || t !== estimated) derived.add('warm');
  }
  const replay = decide({ ...args, costs:{
    ...costs,
    switchingTaxUsd:(_config,route) => cell(routeTier(route)).switchTaxUSD,
    downgradeTaxUsd:(_config,route) => cell(routeTier(route)).downgradeTaxUSD,
    coldWriteUsd:(_config,alias) => {
      const entry=Object.entries(byTier).find(([t,c])=>config.routes[t].model===alias && c.move.coldWriteKnown);
      assert(entry, `missing captured cold write for ${alias}`);
      return entry[1].move.coldWriteUSD;
    },
    isWarm:(state,at,cache) => {
      const tier=keyToTier.get(Object.keys(facts.models).find(k=>facts.models[k]===state));
      return byTier[tier]?.move.warm ?? costs.isWarm(state,at,cache);
    },
  }});
  assert.equal(replay.tier,reference.tier,'old cost replay tier');
  assert.equal(replay.reason,reference.reason,'old cost replay outcome');
  return { byTier, derivedFromOld:[...derived], derivedFrom:Object.fromEntries([...derived].map(k=>[k,notes[k]])) };
}

function translate(config) {
  const models = Object.fromEntries(Object.entries(config.models).map(([a, m]) => [a, {
    id:m.id, gateway_model:m.id, provider:'mock', billing:'credits', input:m.input, output:m.output,
    cacheRead:m.cacheRead, longContext:m.longContext, contextWindow:m.contextWindow, strength:m.strength,
    efforts:Object.fromEntries(m.efforts.map(e=>[e,{ '/output_config/effort':e }])),
  }]));
  return { models, candidateOrder:Object.keys(models), routes:config.routes, baselineTier:config.baselineTier,
    activityRouting:'off', aliasDefaults:{ 'router/auto':config.models[config.routes[config.baselineTier].model].id },
    policy:config.policy, cache:{...config.cache,effortScope:'shared'},
  };
}
const file = resolve(output, 'table.json');
// Keep one case per line so a golden update makes a local diff.
const list = (rows) => `[\n${rows.map(row => '    '+JSON.stringify(row)).join(',\n')}\n  ]`;
const prefix = JSON.stringify({revision,source,catalogs:configs},null,2).slice(0,-2);
const json = `${prefix},\n  "exclusions": ${list(exclusions)},\n  "vectors": ${list(vectors)}\n}\n`;
if (flag === '--check') assert(readFileSync(file, 'utf8') === json, 'table.json differs; regenerate with the recorded native checkout');
else {mkdirSync(output,{recursive:true});writeFileSync(file,json);}
console.log(`${revision}: ${vectors.length} vectors, ${exclusions.length} exclusions, ${cases.size} total`);
