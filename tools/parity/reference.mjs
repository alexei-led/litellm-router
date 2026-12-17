// Reconstruct the checked-in native Table cases without changing that checkout.
// Scenario builder ported from claude-model-router test/route-golden.test.mjs:14–375.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

export async function referenceCases(oldRepo) {
  const load = (path) => import(pathToFileURL(resolve(oldRepo, path)));
  const { loadConfig, TIERS } = await load('lib/config.mjs');
  const { decide, initialState } = await load('lib/policy.mjs');
  const { chooseRoute, continueRoute, emptyLoop } = await load('lib/route.mjs');
  const { advice, EFFORT_SHARED, T0 } = await load('test/helpers.mjs');
  const source = 'test/fixtures/route-golden.json';
  const revision = execFileSync('git', ['-C', oldRepo, 'rev-parse', 'HEAD'], { encoding: 'utf8' }).trim();
  const golden = JSON.parse(readFileSync(resolve(oldRepo, source), 'utf8'));
  const cases = new Map();
  const NOW = T0 + 1_000_000;
  const WARM = NOW - 60_000;
  const STALE = NOW - 400_000;
  const NATIVE = 'claude-haiku-5-5';
  const tiny = {
    id: 'claude-haiku-4-5',
    input: 1,
    output: 5,
    cacheRead: 0.1,
    contextWindow: 200_000,
    billing: 'plan',
    efforts: [],
  };
  // The record is the 1.5 tier routing, so the configs route with activity routing off; the tests below run the same
  // scenarios in the other modes.
  const OFF = { activityRouting: 'off' };
  const CONFIGS = {
    defaults: loadConfig({ userFile: OFF }),
    // Window diversity, a route that keeps the session effort and a model with no effort field.
    mixed: loadConfig({
      userFile: {
        ...OFF,
        models: { tiny },
        routes: { micro: { model: 'tiny' }, low: { model: 'sonnet', effort: null } },
      },
    }),
    metered: loadConfig({ userFile: { ...OFF, models: { opus: { billing: 'credits', input: 10 } } } }),
    allCredits: loadConfig({
      userFile: {
        ...OFF,
        models: { opus: { billing: 'credits' }, sonnet: { billing: 'credits' }, haiku: { billing: 'credits' } },
        policy: { cashCapUsd: 0 },
      },
    }),
  };

  // The cache key a tier's route uses: one cache per effort, except on the models that keep one cache across efforts.
  function keyOf(config, tier, sent) {
    const { model, effort } = config.routes[tier];
    const spec = config.models[model];
    const used = spec.efforts.length ? (effort ?? sent) : null;
    return used && !EFFORT_SHARED.includes(spec.id) ? `${spec.id}@${used}` : spec.id;
  }

  const SHAPES = {
    confident: (c) => ({ [c]: 0.97, uncertain: 0.03 }),
    split: (c) => ({ [c]: 0.8, [TIERS[TIERS.indexOf(c) === 0 ? 1 : TIERS.indexOf(c) - 1]]: 0.2 }),
    weak: (c) => ({ micro: 0.15, low: 0.15, medium: 0.15, high: 0.15, uncertain: 0.15, [c]: 0.4 }),
  };
  const adviceFor = (choice, shape, continuation = 0) =>
    choice === 'uncertain'
      ? advice('uncertain', { uncertain: 0.9, low: 0.1 }, { continuation })
      : advice(choice, SHAPES[shape](choice), { continuation });

  function cacheModels(config, { cache, lastRoute, choice, tokens, effort }) {
    const entry = (at) => ({ lastAt: at, prefixTokens: tokens });
    const warm = {
      none: [],
      incumbent: [[lastRoute, WARM]],
      candidate: [[choice, WARM]],
      both: [
        [lastRoute, WARM],
        [choice, WARM],
      ],
      stale: [[lastRoute, STALE]],
    }[cache];
    return Object.fromEntries(
      warm.filter(([tier]) => TIERS.includes(tier)).map(([tier, at]) => [keyOf(config, tier, effort), entry(at)]),
    );
  }

  function scenario(config, s) {
    const {
      lastRoute = 'low',
      choice = 'low',
      shape = 'confident',
      prior = false,
      cache = 'incumbent',
      tokens = 20_000,
      output = 1_500,
      effort = 'medium',
      continuation = 0,
      noAdvice = false,
      failure = null,
      pin = null,
      contextKnown = true,
      historyMeasured = true,
      availableModels,
      ineligible = [],
      resolutions = {},
      factsRoute = lastRoute,
      nativeModel = NATIVE,
      activity,
    } = s;
    const state =
      s.state ?? (prior ? { ...initialState(), turn: 1, votes: [{ tier: choice, turn: 1 }] } : initialState());
    const models = s.models ?? cacheModels(config, { cache, lastRoute, choice, tokens, effort });
    const lastRequest = {
      model: config.models[config.routes[lastRoute].model].id,
      tokens,
      outputTokens: output,
      cacheReadTokens: tokens,
      cacheWriteTokens: 0,
      at: WARM,
    };
    const loop = {
      ...emptyLoop(config, nativeModel),
      lastRoute,
      lastActivity: null,
      route: null,
      state,
      models,
      resolutions,
      lastRequest,
      historyMeasured,
      ineligible,
    };
    const facts = {
      lastRoute: factsRoute,
      lastRequest,
      models,
      effort,
      failure,
      contextTokens: tokens,
      continuation: false,
      prompt: 'x',
      turns: [],
      pin: null,
      turnKey: 't',
      historyMeasured,
    };
    const tierAdvice = noAdvice ? null : adviceFor(choice, shape, continuation);
    const input = {
      facts,
      advice: tierAdvice && activity ? { ...tierAdvice, activity } : tierAdvice,
      pin,
      nativeModel,
      now: NOW,
    };
    return { loop, input: { ...input, contextKnown, availableModels } };
  }

  const record = (loop) => {
    const { tier, reason, model, effort, state, estimate, comparison } = loop.decision;
    return { tier, reason, model, effort, votes: state.votes.length, estimate, comparison, lastRoute: loop.lastRoute };
  };

  // `configs` and `activity` (an activity answer added to every advice) run the same scenarios in another mode; `view`
  // reads each resulting loop.
  function scenarios() {
    const configs = CONFIGS;
    const activity = undefined;
    const view = record;
    const routed = (configName, s) => {
      const config = configs[configName];
      const { loop, input } = scenario(config, { ...s, activity });
      return { fn: "chooseRoute", configName, config, loop, input, result: view(chooseRoute(config, loop, input)) };
    };
    const out = {};
    const add = (name, value) => {
      assert.ok(!Object.hasOwn(out, name), name);
      out[name] = value.result;
      cases.set(name, value);
    };
    for (const configName of ['defaults', 'mixed']) {
      for (const lastRoute of TIERS) {
        for (const choice of [...TIERS, 'uncertain']) {
          for (const shape of Object.keys(SHAPES))
            for (const prior of [false, true])
              add(
                `${configName} ${lastRoute}->${choice} ${shape}${prior ? ' prior-vote' : ''}`,
                routed(configName, { lastRoute, choice, shape, prior }),
              );
          if (choice === 'uncertain') continue;
          for (const cache of ['none', 'candidate', 'both', 'stale'])
            add(
              `${configName} ${lastRoute}->${choice} cache-${cache}`,
              routed(configName, { lastRoute, choice, prior: true, cache }),
            );
          for (const tokens of [150_000, 600_000, 900_000])
            add(
              `${configName} ${lastRoute}->${choice} context-${tokens}`,
              routed(configName, { lastRoute, choice, prior: true, cache: 'both', tokens }),
            );
          add(
            `${configName} ${lastRoute}->${choice} continuation`,
            routed(configName, { lastRoute, choice, prior: true, continuation: 0.9 }),
          );
          add(
            `${configName} ${lastRoute}->${choice} weak-continuation`,
            routed(configName, { lastRoute, choice, prior: true, continuation: 0.5 }),
          );
          add(`${configName} ${lastRoute} pin-${choice}`, routed(configName, { lastRoute, choice, pin: choice }));
          add(
            `${configName} ${lastRoute} pin-${choice} large`,
            routed(configName, { lastRoute, choice, pin: choice, tokens: 600_000 }),
          );
        }
        add(`${configName} ${lastRoute} no-advice`, routed(configName, { lastRoute, noAdvice: true }));
        add(
          `${configName} ${lastRoute} escalation`,
          routed(configName, { lastRoute, choice: 'micro', failure: { signature: 'boom', index: 3 } }),
        );
        add(
          `${configName} ${lastRoute} escalation already-handled`,
          routed(configName, {
            lastRoute,
            choice: 'micro',
            prior: true,
            failure: { signature: 'boom', index: 3 },
            state: { ...initialState(), turn: 4, escalatedSignature: 'boom' },
          }),
        );
        add(
          `${configName} ${lastRoute} hold`,
          routed(configName, { lastRoute, choice: 'micro', state: { ...initialState(), turn: 1, holdUntilTurn: 3 } }),
        );
      }
    }
    // Session effort through a route that keeps it: none, a level, and a token budget.
    for (const effort of [null, 'high', 2000])
      for (const [lastRoute, choice] of [
        ['low', 'micro'],
        ['micro', 'low'],
        ['high', 'low'],
        ['low', 'medium'],
      ])
        for (const cache of ['incumbent', 'both'])
          add(
            `mixed effort-${effort} ${lastRoute}->${choice} cache-${cache}`,
            routed('mixed', { lastRoute, choice, prior: true, cache, effort, tokens: 150_000 }),
          );
    // Credits billing: a cold write above the cap is blocked, a warm one passes.
    for (const lastRoute of TIERS)
      for (const choice of TIERS)
        for (const cache of ['none', 'candidate'])
          for (const tokens of [20_000, 150_000])
            add(
              `metered ${lastRoute}->${choice} cache-${cache} context-${tokens}`,
              routed('metered', { lastRoute, choice, prior: true, cache, tokens }),
            );
    for (const lastRoute of TIERS) {
      add(
        `metered ${lastRoute} escalation`,
        routed('metered', { lastRoute, failure: { signature: 'boom', index: 3 }, tokens: 150_000 }),
      );
      add(`allCredits ${lastRoute}->high`, routed('allCredits', { lastRoute, choice: 'high', prior: true }));
      add(`allCredits ${lastRoute}->micro`, routed('allCredits', { lastRoute, choice: 'micro', prior: true }));
      add(
        `allCredits ${lastRoute} escalation`,
        routed('allCredits', { lastRoute, failure: { signature: 'boom', index: 3 } }),
      );
    }
    // An unknown incumbent falls back to the baseline.
    add('defaults no incumbent ->high', routed('defaults', { choice: 'high', prior: true, factsRoute: null }));
    add('defaults no incumbent ->micro', routed('defaults', { choice: 'micro', prior: true, factsRoute: null }));
    // Context the router cannot measure: a smaller window is not trusted.
    for (const lastRoute of ['low', 'medium'])
      for (const [contextKnown, historyMeasured] of [
        [false, true],
        [true, false],
        [false, false],
      ]) {
        const flags = `known-${contextKnown} measured-${historyMeasured}`;
        add(
          `mixed ${lastRoute}->micro ${flags}`,
          routed('mixed', { lastRoute, choice: 'micro', prior: true, cache: 'both', contextKnown, historyMeasured }),
        );
        add(
          `mixed ${lastRoute} pin-micro ${flags}`,
          routed('mixed', { lastRoute, choice: 'micro', pin: 'micro', contextKnown, historyMeasured }),
        );
      }
    // A history with no measured reply yet: one vote, no cache evidence.
    for (const configName of ['defaults', 'mixed'])
      for (const lastRoute of TIERS)
        for (const choice of TIERS)
          if (choice !== lastRoute)
            add(
              `${configName} fresh-history ${lastRoute}->${choice}`,
              routed(configName, { lastRoute, choice, cache: 'none', historyMeasured: false }),
            );
    // Models the session cannot use, by availability list or by an observed context overflow.
    for (const [label, extra] of [
      ['available-sonnet', { availableModels: ['sonnet'] }],
      ['available-haiku', { availableModels: ['haiku'] }],
      ['available-default', { availableModels: ['default'] }],
      ['available-none', { availableModels: [] }],
      ['ineligible-opus', { ineligible: ['claude-opus-5-5'] }],
      ['ineligible-haiku', { ineligible: ['claude-haiku-5-5'] }],
    ])
      for (const configName of ['defaults', 'mixed'])
        for (const [lastRoute, choice, pin] of [
          ['low', 'high', null],
          ['high', 'micro', null],
          ['low', 'high', 'high'],
          ['medium', 'micro', 'micro'],
        ])
          add(
            `${configName} ${label} ${lastRoute}->${choice}${pin ? ' pinned' : ''}`,
            routed(configName, {
              lastRoute,
              choice,
              pin,
              prior: true,
              cache: 'both',
              nativeModel: 'claude-sonnet-5-5',
              ...extra,
            }),
          );
    // A served snapshot id: its warm cache prices under the resolved id.
    for (const [lastRoute, choice] of [
      ['high', 'medium'],
      ['low', 'high'],
      ['medium', 'micro'],
    ])
      add(
        `defaults resolved-snapshot ${lastRoute}->${choice}`,
        routed('defaults', {
          lastRoute,
          choice,
          prior: true,
          tokens: 150_000,
          resolutions: { 'claude-opus-5-5': 'claude-opus-5-5-20260101' },
          models: {
            'claude-opus-5-5-20260101': { lastAt: WARM, prefixTokens: 150_000 },
            'claude-haiku-5-5': { lastAt: WARM, prefixTokens: 150_000 },
          },
        }),
      );
    // A tool continuation keeps the turn's route unless the context or the model list forbids it.
    for (const configName of ['defaults', 'mixed'])
      for (const tier of TIERS)
        for (const [label, extra] of [
          ['same', { contextTokens: 20_000, contextKnown: true }],
          ['grown', { contextTokens: 600_000, contextKnown: true }],
          ['grown-unknown', { contextTokens: 600_000, contextKnown: false }],
          ['unavailable', { contextTokens: 20_000, contextKnown: true, availableModels: ['sonnet'] }],
        ]) {
          const config = configs[configName];
          const { loop, input } = scenario(config, { lastRoute: 'low', choice: tier, pin: tier, activity });
          const chosen = chooseRoute(config, loop, input);
          const continuation = { nativeModel: NATIVE, effort: 'medium', ...extra };
          add(`${configName} continue pin-${tier} ${label}`, {
            fn: 'continueRoute', configName, config, loop, input, continuation,
            result: view(continueRoute(config, chosen, continuation)),
          });
        }
    // The session model a fresh loop starts from.
    for (const configName of ['defaults', 'mixed'])
      for (const model of ['claude-opus-5-5', 'claude-sonnet-5-5', 'claude-haiku-5-5', 'claude-haiku-4-5', 'gpt-x'])
        add(`${configName} empty-loop ${model}`, {
          fn: 'emptyLoop', configName, model, result: { lastRoute: emptyLoop(configs[configName], model).lastRoute },
        });
    // decide() on its own, with the default costs.
    for (const lastRoute of TIERS)
      for (const choice of TIERS) {
        const config = configs.defaults;
        const { input } = scenario(config, { lastRoute, choice, prior: true, cache: 'both', tokens: 150_000, activity });
        const state = { ...initialState(), turn: 1, votes: [{ tier: choice, turn: 1 }] };
        const d = decide({ config, facts: input.facts, advice: input.advice, state, baseline: 'low', now: NOW });
        add(`decide ${lastRoute}->${choice}`, {
          fn: "decide", configName: "defaults", config, input, state,
          result: { tier: d.tier, reason: d.reason, votes: d.state.votes.length, estimate: d.estimate },
        });
      }
    return out;
  }

  // Match the reference suite's normalization (test/route-golden.test.mjs:378–380).
  const current = JSON.parse(JSON.stringify(scenarios(), (_, value) =>
    typeof value === 'number' ? Math.round(value * 1e9) / 1e9 : value));
  assert.deepEqual(Object.keys(current), Object.keys(golden));
  for (const [name, expected] of Object.entries(golden)) {
    assert.deepEqual(current[name], expected, name);
    cases.get(name).result = expected;
  }
  return { revision, source, cases };
}
