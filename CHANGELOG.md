# Changelog

## v0.5.1 (2026-12-28)

### v0.5.1: Highlights

- The example catalogs, LiteLLM configs and `provision-key.py` use Claude Opus 5.6 and Sonnet 5.6 instead of 5.5. Your own catalogs that name 5.5 work as before.
- The bundled evidence no longer rates `deepseek-flash`. It held the scores of the October build (1017), but DeepSeek has served the December build (1214) under that name since 2026-12-14. IDs that name the 1017 build keep their scores.
- The 5.6 models have no measured scores yet, so the examples let Auto use their route tier. Changing effort on a 5.6 route can miss the prompt cache, because per-message effort covers the 5.5 models only.

### v0.5.1: Upgrade

1. If your catalog has a copied capability map for `deepseek-flash`, remove it. The router keeps using a declared map, so Auto would still rate the model by the October build.
2. Switch your LiteLLM config to the 5.6 model names before you run `provision-key.py` again. New keys do not allow the 5.5 names.

### v0.5.1: Fixes

- give deepseek-flash no bundled rating (`0135de6`)
- move the example routes to Claude Opus 5.6 and Sonnet 5.6 (`6972760`)

## v0.5.0 (2026-12-16)

### v0.5.0: Highlights

- Live Auto remembers its proposed route, votes and dwell when it selects a model, even if no streaming outcome arrives. An exact retry can confirm a failed selection without repeating the escalation.
- Table and Auto estimate cost and context fit using full tool-result lengths, assistant tool arguments and visible thinking. Only the new counts cross the wire. Missing output usage no longer overwrites measured output with zero.
- Set `policy.adaptiveEconomics` to `true` to let scoped live Auto learn request counts by phase and compare a model switch with a same-model effort change, including one cold return. This is off by default. Savings have not been verified in a paired live evaluation.
- For verified native Messages groups only, `stream_success_groups` lets the adapter confirm a clean stream when the success log identifies the serving deployment. The default is empty. Production verification remains **NOT CHECKED**.
- A decision with `pt: true` identifies alias passthrough, not a confirmed deployment.

### Upgrade

1. Run the [alias preflight](https://github.com/alexei-led/litellm-model-router/blob/v0.5.0/docs/guide/configure.md#check-alias-defaults). Use separate aliases for tenants with different defaults.
2. Drain and stop **all old sidecars** before new replicas serve live or shadow Auto. Older readers reject the new Redis state. Upgrade all sidecars before adapters or new catalog settings. Mixed versions can fall back to the alias default.
3. To [roll back](https://github.com/alexei-led/litellm-model-router/blob/v0.5.0/docs/guide/operate.md#upgrade-and-rollback), revert adapters and catalogs, stop new writers and wait for affected scopes to expire before restarting old sidecars. Do not flush shared Redis.

### v0.5.0: Documentation

- file Stage 3 backlog items (`299a985`)
- record D68 alias passthrough decision (`2bd234a`)
- row 3.8 covers preconditions 3–8 (`21bc478`)
- alias Messages protocol parity (`6f0a099`)
- specify Auto selection-time state (`f5502fc`)
- D69 Auto state for streamed requests; backlog proxy over-switching RCA (`a3942e7`)
- clarify Auto proposed pin costs (`13e3cd8`)
- explain Auto proposal confirmation and rollback (`99b5d0f`)
- mark Auto shadow pending entries (D69) (`cdd5d14`)
- mark Auto recovery pending entries (D69) (`9e919f3`)
- specify full tool-result input estimate (`b049eef`)
- refresh adapter pointers after D70 (`ae03597`)
- count assistant tool inputs and visible thinking in route estimates (D71) (`17a92df`)
- define opt-in phase horizons and round-trip comparison for Auto (D72) (`7b850a2`)
- require two signals for verified native stream success (D73) (`c351252`)
- use a rolling phase median for adaptive horizons (AD-100) (`7c999c7`)
- align proposal and estimate descriptions with D69 (`748dc60`)
- clarify the stop-all-sidecars upgrade and reconcile sizing notes (`130096f`)

### v0.5.0: Features

- persist the Auto pin proposal fence (`8efcce0`)
- install live Auto decisions and count dwell at selection (`59ae319`)
- confirm native stream completion and served usage on verified groups (D73) (`d25090a`)
- learn Auto phase horizons and compare a cold return against local effort (D72) (`d8c02c8`)
- price assistant tool inputs and visible thinking (D71) (`bbad9aa`)

### v0.5.0: Fixes

- fence Auto outcome updates by the selecting proposal (`12f0da8`)
- estimate an unobserved Auto proposal at the steady stay price (`029f750`)
- rank the proposed Auto incumbent at its own stay price (`60a9fc2`)
- reconcile Auto dwell and preserve the staged rollout and proposal fences (`eaebac3`)
- retain Auto selection evidence across conflicts, outages and effort deferral (`0dae30f`)
- preserve Auto recovery history across catalog reloads (`c6a7229`)
- reconcile Auto dwell across overlapping retries and keep measured history scoped (`d253569`)
- count pinned Auto dwell only after route validation (`db2a87e`)
- retry pinned Auto dwell without replacing the staged route (`f7fdb04`)
- preserve Auto dwell across same-route retry settlement (`89f7c1a`)
- preserve Auto history and Store errors across dwell retries (`2b1c907`)
- fence Auto engine markers from outstanding Table routes (`2c45878`)
- stage shadow conflict replies without claiming Table work (`b91835a`)
- fence shadow retries by the original pending snapshot (`938c308`)
- account for full tool result input size (`6bf2775`)
- harden tool result size accounting (`babfc2e`)
- preserve the last measured output when usage omits it (`eee06fc`)
- close matching Auto markers when an exact retry confirms the route (`b368911`)
- reject stateless phase forecasts and run both experiment suites in CI (`65b7149`)
- price a domain-invalidated Auto pin as a new move (`24b5e69`)

### v0.5.0: Other changes

- document alias retry and direct model bypass (#190) (`ed34496`)
- Validate alias passthrough targets (D68) (#191) (`769a2a2`)
- Verify concrete Messages alias deployments (D68 follow-up) (#192) (`ccc4d7d`)
- Merge remote-tracking branch 'origin/main' into contract/d69-auto-select-commit (`a5d8670`)
- Merge pull request #193 from alexei-led/contract/d69-auto-select-commit (`9241adc`)
- Merge pull request #194 from alexei-led/contract/d69-pend-shadow (`2c06710`)
- Merge remote-tracking branch 'origin/main' into feat/d69-auto-select-commit (`3c75920`)
- Merge pull request #195 from alexei-led/contract/d69-auto-recovery (`1c0deb3`)
- Merge remote-tracking branch 'origin/main' into feat/d69-auto-select-commit (`ca00b78`)
- D70 clipped tool results in the move estimate (`91dbf9d`)
- Merge remote-tracking branch 'origin/main' into feat/d69-auto-select-commit (`d068a15`)
- Merge pull request #196 from alexei-led/feat/d69-auto-select-commit (`fc6462e`)
- D69 test gaps, unmeasured continuation gate (`74c016b`)
- Merge pull request #197 from alexei-led/contract/d70-tool-result-chars (`235e30c`)
- tool-result normalization edges (missing and malformed content) (`511abe1`)
- Merge remote-tracking branch 'origin/main' into feat/d70-tool-result-chars (`c0892fb`)
- separate message and tool result sizes (`8492772`)
- Merge pull request #198 from alexei-led/feat/d70-tool-result-chars (`dc1027e`)
- Merge pull request #199 from alexei-led/docs/d70-pointers (`7b36d65`)
- decision records do not name gate-excluded candidates (`5995f41`)
- per-message effort is opt-in (`8a66881`)
- Merge pull request #200 from alexei-led/backlog/d66-effort-scope-default (`fd9c719`)
- move estimate is far below the real cold write in long sessions (`2c51560`)
- name the dropped content types in the move estimate (`aacd183`)
- Merge pull request #201 from alexei-led/backlog/move-estimate-undercount (`65f70bf`)
- Merge pull request #203 from alexei-led/contract/adaptive-economics (`04e90f0`)
- Merge pull request #202 from alexei-led/fix/usage-presence (`2b9728c`)
- replay both legs of recorded model and effort changes (`67f0caf`)
- Merge remote-tracking branch 'origin/main' into experiment/adaptive-replay (`0b5b2a3`)
- Merge pull request #204 from alexei-led/experiment/adaptive-replay (`a85953d`)
- check native stream termination before and after fallback (`0486a9e`)
- Merge remote-tracking branch 'origin/main' into test/stream-seam (`58641ac`)
- Merge pull request #205 from alexei-led/test/stream-seam (`9868a3b`)
- Merge pull request #206 from alexei-led/contract/adaptive-auto (`50215b6`)
- Merge pull request #209 from alexei-led/contract/stream-confirmation (`585e31c`)
- keep both CLI probe replicas on the default-off adapter configuration (`81e2fb8`)
- simulate scoped prefix reuse, TTL and budgeted refresh (`153c6ad`)
- Merge remote-tracking branch 'origin/main' into experiment/cache-reuse (`0f1587e`)
- Merge pull request #208 from alexei-led/experiment/cache-reuse (`1118ac9`)
- Merge remote-tracking branch 'origin/main' into contract/phase-median (`cee5690`)
- Merge pull request #210 from alexei-led/contract/phase-median (`60a02f0`)
- score adaptive horizons against completed asks without lookahead (`4b6e2f6`)
- Merge remote-tracking branch 'origin/main' into feat/assistant-size (`8069709`)
- Merge remote-tracking branch 'origin/main' into feat/assistant-size (`3ac3c8b`)
- Merge pull request #207 from alexei-led/feat/assistant-size (`e806686`)
- Merge remote-tracking branch 'origin/main' into experiment/phase-forecast (`4505fc1`)
- Merge pull request #211 from alexei-led/experiment/phase-forecast (`73eb1b6`)
- Merge remote-tracking branch 'origin/main' into feat/adaptive-auto (`575fc7e`)
- Merge pull request #212 from alexei-led/feat/adaptive-auto (`c95735b`)
- Merge remote-tracking branch 'origin/main' into feat/stream-confirmation (`2bd5cf6`)
- Merge pull request #213 from alexei-led/feat/stream-confirmation (`7ef17b4`)
- Merge pull request #214 from alexei-led/fix/adaptive-revmux (`26bb18c`)

## v0.4.0 (2026-12-14)

### Highlights

- Upgrade (D64): stop all old sidecars before new sidecars serve. Then upgrade the adapters. New sidecars write `output` to Redis scope records. Old sidecars reject records with this field. For rollback, back up Redis first. Revert the adapters. Stop the new sidecars. Restore prior catalogs or remove `outputScale` and `policy.effortCeiling`. Remove `output` from every scope record or wait for `state.scopeTtl` before you start old sidecars. Removal deletes measured output samples. If you enabled D66 per-message effort, restore `cache.effortScope: separate` and wait for affected scopes to expire. See [upgrade and rollback](https://github.com/alexei-led/litellm-model-router/blob/v0.4.0/docs/guide/operate.md#upgrade-and-rollback).
- The router uses measured output by model and effort to estimate cost. Catalogs can set `outputScale` and an Auto limit with `policy.effortCeiling` (D64, D65).
- Per-message effort controls preserve the Claude 5.5 messages cache during supported native effort changes (D66).
- The public examples correct the Sonnet effort ratings and apply the Kimi ratings to Kimi fast (D67).
- The personal example catalog adds measured `default`, `code`, `debug` and `ops` ratings for GPT-6 Luna at `max` effort. Unmeasured cells do not change.

### v0.4.0: Documentation

- tune router agent instructions (`2ab00d6`)
- file cross-provider no-move backlog item and note verbatim tag cleanup (#176) (`8a6bf56`)
- file backlog item for tool search across providers (#179) (`610099f`)
- file backlog items for served-model visibility and check-4 rejects (#181) (`a11cddc`)
- file backlog items for unrated effort rank and effort cache (#183) (`498c5c5`)
- define effort-aware output pricing (#186) (`2e883aa`)
- record deferred output pricing follow-ups (#188) (`77eebf9`)

### v0.4.0: Features

- rate Luna max in the personal example (#178) (`a200fbe`)
- add classifier latency probe (#180) (`3bccede`)
- price output by model and effort (#187) (`5e13848`)
- preserve Claude 5.5 cache across effort moves (#185) (`fc76ccf`)

### v0.4.0: Fixes

- align example catalog capability ratings (#184) (`0b7226c`)

### v0.4.0: Other changes

- organize router sources, tests and API files and simplify the guides (#172) (`c1056e5`)
- Merge pull request #174 from alexei-led/chore/agent-instructions (`f0a12e0`)
- clean up routing and conformance suites in wave B (#175) (`3aa21cc`)
- bump redis (#173) (`a65c14f`)
- reorganize adapter behavior tests (#177) (`0ab2460`)
- prepare v0.4.0 (#189) (`b1488ee`)

### v0.4.0: Performance

- keep idle classifier clients warm (#182) (`4910e39`)

## v0.3.0 (2026-12-14)

### v0.3.0: Highlights

- Breaking (D57): remove `--tested-pairs` and its mount. Cross-provider moves at a new ask are allowed by default. Use `--denied-pairs` to block directed pairs.
- Breaking (D58): catalogs without `rollout` or `routingEngine` default to `live/table`. Legacy `table` and `auto` run live. Legacy `shadow` stays in shadow. To compare without serving, see [rollout configuration](https://github.com/alexei-led/litellm-model-router/blob/v0.3.0/docs/guide/operate.md#rollout).
- Upgrade order (D60): upgrade each sidecar before its adapter. On rollback, revert the adapter before its sidecar. D61a adds no Redis fields but has rolling-upgrade and rollback limits. See [upgrade and rollback](https://github.com/alexei-led/litellm-model-router/blob/v0.3.0/docs/guide/operate.md#upgrade-and-rollback).
- Route both example profiles across configured providers by activity and mode. Add the `router/auto-balanced` alias.
- Prefer qualified subscription routes in Auto without changing the per-token work profile (D63).
- Count tool definitions and full system text in move cost and context estimates (D60).
- Keep late classifier advice after a first-ask conflict with a pinned request in the same lineage (D61a).
- Warm the authenticated classifier at router startup without delaying readiness or changing routing deadlines (D61b).
- Detect turns and prepare classifier requests past trailing system messages (D59).
- Add provisional low and high effort capability ratings to rated Valar deployments in the work example (D62). Prices are unchanged.
- Repair thinking and effort in a recovered tool loop only if the deployment keeps thinking off. The example Haiku defaults pass the original request through unchanged. Apply compatibility checks to history ownership and fallback targets.
- Price provider switches with cold-cache estimates. Preserve explicit streaming options and guard streamed outcomes.

### v0.3.0: Documentation

- align board and plan with routing vision (#153) (`1a64522`)
- record items deferred from the D57 wave (#154) (`ad9980e`)
- record review findings deferred from #155 and #156 (#158) (`e2803ba`)
- align routing guidance with D57 (#160) (`cf2f11c`)
- record items deferred from #159, #160 and #161 (#162) (`3f284bc`)
- record items from live checks, #166 and #167 (#168) (`fafe9f9`)

### v0.3.0: Features

- add a local mixed-provider work stack (#150) (`7991d20`)
- port benchmark-derived capability evidence (#152) (`8f805f5`)
- apply D57 stream guards and thinking repair (#155) (`6e15666`)
- enforce D57 provider gates and history recovery (#157) (`83e9c3e`)
- apply D57 routing policy and cold-arm pricing (#156) (`434caac`)
- route work and personal profiles across configured providers (#159) (`2b1296f`)
- prefer qualified subscription routes in Auto (#165) (`5941c36`)

### v0.3.0: Fixes

- route turns with trailing system messages (#163) (`34153ed`)
- rate lower Valar efforts in the work catalog (#164) (`59f79a8`)
- include tools and system in move cost estimate (#167) (`fbf74a0`)

### v0.3.0: Other changes

- route across all configured providers (D57) (#151) (`8071b1e`)
- exercise routed Claude Code sessions against fake providers (#161) (`5d794e1`)
- clean up wave A suites and wire offline controls (#166) (`e53140c`)
- Keep late first-ask ratings after pinned routing conflicts (#169) (`d943489`)
- Warm the authenticated classifier at router startup (#170) (`4ff1efa`)
- prepare v0.3.0 (#171) (`83896ce`)

## v0.2.0 (2026-12-13)

### v0.2.0: Documentation

- record AD-92 and row 2.1 done (#74) (`425c8ef`)
- record rows 2.2, 2.3 and the R1 result on the board (#79) (`faa0c0b`)
- design live provider access for row 2.6 (#78) (`40a334a`)
- record R1 diagnosis, AD-95..AD-99, D36-D38 and v0.1.0 (#83) (`fa3aa4e`)
- define client credential scope (#84) (`69564e2`)
- record R1 local gate (D40), Valar sign-in (D39) and rows 2.5, 2.6 (#86) (`0a6a9bf`)
- operator guide, short README, doc map and one SVG style (#89) (`92170f0`)
- record owner decisions D41-D48 (#107) (`9586f9e`)
- align guide with generic LiteLLM proxies (#109) (`ed2f149`)
- record personal live results for row 2.6 (#110) (`4d7192f`)
- specify default tenant and failure provider verification (#112) (`abf5ace`)
- specify LiteLLM session fallback (#114) (`83341f1`)
- record owner decision D49 (#116) (`1d71468`)
- reserve fallback main and clarify guardrail apply (#117) (`c0bde7d`)
- record Phase 2 status and add backlog convention (#118) (`e796cec`)
- record overview late-rating timing (#122) (`69a4cdb`)
- record items deferred from #121 (#123) (`6378380`)
- record owner decisions D50-D54 and Phase 3 router work (#124) (`4101d78`)
- define LiteLLM compatibility range (#128) (`85838ac`)
- correct LiteLLM pre-call guardrail order (#134) (`566be93`)
- record items deferred from the repository audit (#130) (`63d08f4`)
- label the dated evidence records (#129) (`af61964`)
- shorten the project front pages (#125) (`9860803`)
- shorten the local fixture and evaluation guides (#132) (`3728ebe`)
- optional group and configurable routed aliases (D51, D52) (#133) (`274e8b5`)
- remove generated evidence from the working tree (#135) (`d32ef31`)
- verify LiteLLM provider-origin status (#136) (`b1ce5b7`)
- separate scope group from LiteLLM authorization (#138) (`33d6144`)
- record a one-off guard-7 fixture failure in CI (#137) (`090410f`)
- disallow routed alias and gateway group collisions (#142) (`4c77a5b`)
- record items deferred from #139 and #143 (#144) (`80d4fbe`)
- align operator guides with Phase 3 (#146) (`f5bfc19`)
- record operator guide facts deferred from #146 (#148) (`e779942`)
- refresh Phase 3 plan and status (#147) (`e909e3c`)

### v0.2.0: Features

- add the pinned LiteLLM router adapter (#72) (`c5049fa`)
- add the local Compose stack for G0 (#73) (`3329056`)
- prepare isolated R1 Compose runs (#75) (`69ab516`)
- scope client credentials to the serving deployment (#85) (`8322e50`)
- use the Valar CLI sign-in for the classifier (#87) (`101cb83`)
- route with LiteLLM session fallback (#115) (`48f64a7`)
- support LiteLLM 1.109.0 and later (#143) (`106ac2d`)

### v0.2.0: Fixes

- use a bounded reader for secret files (#103) (`d95e020`)
- prove integer conversion bounds (#106) (`465f156`)
- guard the LiteLLM version and warn on passthrough (#111) (`b26fd17`)
- verify failure providers and support a default tenant (#113) (`3e2e496`)

### v0.2.0: Other changes

- add pinned gateway conformance coverage (#77) (`fe471b9`)
- Validate the personal live stack (#88) (`1a4c23d`)
- refresh stack pins and add dependency updates (#90) (`16919a8`)
- centralize shared routing rules (#91) (`1c3d164`)
- add pinned lint and shared Make checks (#97) (`8330193`)
- share gateway alias and request mode lookups (#98) (`bc1c174`)
- filter checks by path and publish semver release bundles (#99) (`4e157b0`)
- add contributor hooks and repository checks (#101) (`d7517c7`)
- share engine startup and fallback rules (#100) (`b11f8ec`)
- depend on record and receipt ports (#102) (`b1a9db9`)
- share JSON syntax scanning and guard decoder entry points (#104) (`9d2dfb1`)
- detect OpenAPI and adapter wire drift (#105) (`e8e6b7a`)
- license under Apache-2.0 (#108) (`d86f6dd`)
- bump the images-minor-patch group across 2 directories with 1 update (#94) (`b7ffebb`)
- Fix round one router review findings (#119) (`330dcad`)
- upgrade Redis to 8 and PostgreSQL to 19 (#120) (`369e24e`)
- Make timeout tests deterministic and complete release packaging (#121) (`4373838`)
- repo audit fixes and run the unwired tool tests (#127) (`5a3319d`)
- Support Redis AUTH, TLS, and cluster deployments (#131) (`68878d6`)
- move Python version check into tools (#140) (`e1da6a7`)
- remove socket timing from route fixtures (#141) (`461a470`)
- Route configured aliases and support LiteLLM keys without a team (#139) (`78b59cd`)
- move personal deployment examples under deploy (#145) (`dc4beba`)
- prepare v0.2.0 (#149) (`0eba8d6`)

### v0.2.0: Performance

- measure the adapter under local R1 load (#76) (`8e6b40c`)
- reduce route allocations and parallelize event delivery across scopes (#81) (`5250b3c`)
- diagnose the local R1 burst failure (#80) (`8f0ee8b`)
- locate the R1 adapter delay before request write (#82) (`594443e`)

## v0.1.0 (2026-12-11)

### v0.1.0: Documentation

- record E2/E3/E4/E9/E10 spike findings and E3 decisions (#5) (`a01dd7e`)
- Phase 0 statuses and E3 answers (#7) (`16760cb`)
- E10 owner decisions (unchanged = JSON equality; adapter timeout 420 ms) (#10) (`2fc26fd`)
- E1 BLOCKED (D17), E6 PASS, E10 re-run PASS (#14) (`5b69dcd`)
- amend E1 pass wording (D17) and record batch-3 answers (#15) (`68bd12c`)
- fix document defects DD1, DD2, DD3, DD5, DD7 (#16) (`a0ce35f`)
- add classifier.timeoutMs (DD4) and record late-rating gap (DD10) (#17) (`2796e2a`)
- recheck LiteLLM citations at v1.109.0 (DD9) (#18) (`4c9dc7c`)
- late rating path in state scripts (DD10) (#19) (`3e4122e`)
- record DD12 vote-shape mismatch with claude-model-router policy (#20) (`7f50b5c`)
- move draft-4 review brief to backlog (D8); record G0 signer (D5) (#21) (`1640525`)
- D7 monthly cap; D16 recommendation (#22) (`a527abf`)
- owner decisions A–E (D18–D20), architect decisions, day-2 team rows (#23) (`ca15b9e`)
- fold Phase 0 spike findings into contract (#24) (`50deb2e`)
- show late rating state script (#28) (`d99fcdd`)
- propose decisions for G1 contract gaps (#30) (`5f33eac`)
- fold E11 outcome signals into the contract (#29) (`e85c9e6`)
- specify vote list and reset semantics (DD12) (#25) (`180ff26`)
- reconcile day-two merge and gate status (#31) (`6ee41ec`)
- specify Auto engine persisted state (DD13) (#33) (`520c365`)
- reconcile close-of-day board (#35) (`0ae96f4`)
- record AD-36 and fixture sync (#37) (`d290ac8`)
- record G1 policy decisions on board (#39) (`c71b4ce`)
- close G1 on board, record AD-41..43 (#41) (`14526be`)
- sign G0 and G2, Phase 0 exit with conditions (#42) (`d7383ac`)
- approved classifier clients activate by config, no terms record (#43) (`c60f47d`)
- start Phase 1 on board, record AD-45..AD-50 (#44) (`8ae3953`)
- close row 1.1 on board, start wave 2, record AD-51..AD-55 (#47) (`7f5121b`)
- specify Table policy gaps, lineage framing and scope admission (AD-56..AD-64) (#55) (`c13764f`)
- close rows 1.7b and 1.8 on board, record AD-65, correct AD-58 (#56) (`6439a2b`)
- close rows 1.6 and 1.7c on board, record AD-66..AD-68 (cash cap, unknown tax, engine switch) (#59) (`20fbe9c`)
- close row 1.5a on board, record AD-69..AD-75 (switch cost precisions, flow split, receipt tenant, rollout) (#61) (`551b518`)
- record AD-76..AD-79 (bounded-wait timeout, event dedup, future timestamps, checkpoint evidence) (#65) (`f3031c6`)
- rewrite the router overview and design (#66) (`0037198`)
- clarify contract and add boundary diagrams (#68) (`5d009a0`)
- record AD-80..AD-88 and Phase 1 row status (#69) (`b1df535`)
- record Phase 1 exit, row 1.9 done and AD-90..AD-91 (#71) (`726aae6`)

### v0.1.0: Features

- apply G1 mechanical decisions (#32) (`9108349`)
- define router contract types and fixture loaders (#45) (`62f9af1`)
- add Go protocol view and reply operations (#48) (`991746c`)
- load and validate tenant router catalogs (#49) (`24b3864`)
- add scope state transitions and memory store (#50) (`9e98924`)
- derive Go turn facts from projected messages (#52) (`8b3aed2`)
- write Go routing records in the background (#53) (`4d1a2f2`)
- add Redis scope state store (#54) (`0849e93`)
- add Go classifier rating clients (#51) (`b53079e`)
- apply Auto routing state transitions (#57) (`d617e2e`)
- add the Go Table routing policy and parity exporter (#58) (`cf7bb43`)
- add Go Table route and event flow (#63) (`4ff5f77`)
- add the Go router HTTP server (#62) (`d66f793`)
- add the Go Auto routing policy (#64) (`1fba4e6`)
- serve Auto routes in the Go flow (#70) (`2eb4d91`)

### v0.1.0: Fixes

- reject concrete model names in route requests (#60) (`beead1f`)

### v0.1.0: Other changes

- Add design draft 7, contract draft 1, plan draft 7 and task board (`815a659`)
- Update task board with owner answers and remote status (`6707440`)
- Record Phase 0 prerequisite check in task board (`0e7e90b`)
- Record E4 callback order spike (Phase 0) (#1) (`87e00f5`)
- Record E2 adapter guard spike (Phase 0) (#2) (`423f4f7`)
- Record E9 per-request fallback spike (Phase 0) (#3) (`06b6938`)
- Record E10 fail-open spike: FAIL against literal gate (Phase 0) (#4) (`912360c`)
- race and outcome evidence (#6) (`597e35c`)
- effort mapping evidence, Valar BLOCKED (#8) (`dee25b3`)
- loopback latency baseline (#9) (`aea509f`)
- Claude Code unknown-model requests, effort path verified (#11) (`e94f5e3`)
- rewrite-in-hook evidence, BLOCKED as written (#12) (`b7ca35e`)
- re-run at 420 ms, JSON equality, PASS on amended gate (#13) (`b9005df`)
- verify LiteLLM outcome and overload signals (E11) (#26) (`fd3b382`)
- Add G1 OpenAPI contract and shared fixture loaders (#27) (`b13f689`)
- Finalize DD12 vote fixture state and AD-18 (#34) (`8595044`)
- Sync G1 OpenAPI and fixtures with DD13 (#36) (`f07b65d`)
- Fold owner G1 policy decisions into the contract (#38) (`6a849ee`)
- Define the classifier-unavailable fallback (#40) (`295d801`)
- draft the fixed paired evaluation task set (#46) (`076f44e`)
- Probe native Messages terminal events after partial output (#67) (`b97f174`)
