package catalog_test

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/contract/fixture"
)

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path) // #nosec G304 -- The test harness supplies this fixture path.
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func parse(t *testing.T, b []byte) *catalog.Catalog {
	t.Helper()
	c, err := catalog.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Acceptance inputs from the old router (not a local profile):
// Source                                      Fields
// docs/configuration.md:460–469               classifiers.jev.timeoutMs, policy.downgradeVotes
// test/fixtures/model-proxy-router.json:1–58   models, routes, activityRouting, subagentRouting, cache
// contract.md §8                             provider, gateway_model, efforts map, aliasDefaults, candidateOrder
func TestLegacyAcceptance(t *testing.T) {
	c := parse(t, read(t, "testdata/claude-model-router.json"))
	if c.Policy().DowngradeVotes != 3 {
		t.Fatal("lost legacy policy override")
	}
	if want := []string{"/classifiers", "/subagentRouting"}; !slices.Equal(c.Ignored, want) {
		t.Fatalf("Ignored = %v, want %v", c.Ignored, want)
	}
	if cfg := c.Classifier(); cfg.Active != nil || cfg.TimeoutMS != 0 || cfg.Clients["jev"].TimeoutMS != 1500 {
		t.Fatal("legacy classifier settings changed egress config")
	}
}

func TestContractCatalogs(t *testing.T) {
	root, err := fixture.Root(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	root = filepath.Join(root, "fixtures")
	parse(t, read(t, filepath.Join(root, "catalog.json")))
	files, err := filepath.Glob(filepath.Join(root, "route", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	inline := 0
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			f, err := fixture.LoadAs[fixture.RouteCase](t.Context(), filepath.Join("route", filepath.Base(file)))
			if err != nil {
				t.Fatal(err)
			}
			if f.Given.Catalog.Path != nil {
				return
			}
			inline++
			var input struct {
				Given struct{ Catalog json.RawMessage }
			}
			if err := json.Unmarshal(read(t, file), &input); err != nil {
				t.Fatal(err)
			}
			parse(t, input.Given.Catalog)
		})
	}
	if inline == 0 {
		t.Fatal("no inline fixture catalogs ran")
	}
	t.Logf("parsed default catalog and %d inline catalogs", inline)
}

const minimal = `{
 "models":{"small":{"id":"native-a","provider":"mock","gateway_model":"g1","efforts":{"low":{"/thinking":{"type":"adaptive"},"/output_config/effort":"low"}}},"big":{"id":"native-b","provider":"mock","gateway_model":"g2","efforts":{"low":{"/output_config/effort":"low","/thinking":{"type":"adaptive"}},"high":{}}}},
 "candidateOrder":["small","big"],"aliasDefaults":{"router/auto":"g1"},
 "routes":{"micro":{"model":"small","effort":"low"},"low":{"model":"small","effort":"low"},"medium":{"model":"big","effort":"high"},"high":{"model":"big","effort":"high"}}
}`

func extra(s string) string          { return strings.TrimSuffix(minimal, "}") + "," + s + "}" }
func changed(old, new string) string { return strings.Replace(minimal, old, new, 1) }
func client(fields string) string    { return extra(`"classifier":{"clients":{"jev":{` + fields + `}}}`) }

func TestDefaults(t *testing.T) {
	c := parse(t, []byte(minimal))
	if got, want := c.Policy(), (catalog.PolicyConfig{
		UpgradeVotes: 2, UpgradeBase: .75, UpgradeSlope: .15, UpgradePivotUSD: .5, JumpConfidence: .95,
		DowngradeVotes: 2, DowngradeMass: .9, DowngradeSlope: .08, DowngradePivotUSD: .5, DowngradeHorizonTurns: 5,
		ContinuationMass: .7, EscalationHoldTurns: 2, CashCapUSD: 2, ActivityMass: .6, ReviewEveryRequests: 4, MinDwellRequests: 8, InLoopMoveBar: .85, OutputEstimateTokens: 1024,
	}); got != want {
		t.Fatalf("Policy = %+v, want %+v", got, want)
	}
	if got, want := c.State(), (catalog.StateConfig{ScopeTTL: 4 * time.Hour, PendingTTL: 10 * time.Minute}); got != want {
		t.Fatalf("State = %+v, want %+v", got, want)
	}
	if want := map[string]time.Duration{"rate_limit": 5 * time.Minute, "overload": 5 * time.Minute, "server": 2 * time.Minute, "not_found": time.Hour}; !reflect.DeepEqual(c.Holds(), want) {
		t.Fatalf("Holds = %v, want %v", c.Holds(), want)
	}
	if want := []string{"<system-reminder>", "<command-name>", "<local-command-stdout>", "This session is being continued from a previous conversation"}; !slices.Equal(c.Turn().HarnessPrefixes, want) {
		t.Fatal("bad default harness prefixes")
	}
	cfg := c.Classifier()
	if cfg.DeadlineMS != 300 || cfg.TimeoutMS != 0 || cfg.Active != nil || cfg.RecentTurns != 6 || cfg.MaxTextChars != 1200 {
		t.Fatal("bad default classifier limits")
	}
	wantClients := map[string]int{"jev": 1500, "ollama": 5000, "valar-joey": 3000, "valar-elephant": 3000}
	if len(cfg.Clients) != len(wantClients) {
		t.Fatalf("got %d default clients, want %d", len(cfg.Clients), len(wantClients))
	}
	for id, ms := range wantClients {
		if got := cfg.Clients[id].TimeoutMS; got != ms {
			t.Errorf("%s timeout = %d, want %d", id, got, ms)
		}
	}
	m, ok := c.Model("small")
	if !ok || m.Domain != "mock" || m.Account != nil || m.Prices.Input != nil {
		t.Fatalf("bad unset model defaults: %+v", m)
	}
	if c.Mode() != contract.ModeBalanced || c.BaselineTier() != contract.TierLow || c.ActivityRouting() != contract.ActivityRoutingOn {
		t.Fatal("bad default routing config")
	}
	if got, want := c.Version(), fmt.Sprintf("%x", sha256.Sum256([]byte(minimal))); got != want {
		t.Fatalf("Version = %s, want %s", got, want)
	}
}

func assertFaults(t *testing.T, input string, paths ...string) *catalog.FaultError {
	t.Helper()
	c, err := catalog.Parse([]byte(input))
	var fe *catalog.FaultError
	if c != nil || !errors.Is(err, catalog.ErrInvalidCatalog) || !errors.As(err, &fe) {
		t.Fatalf("Parse returned %v, %v; want FaultError", c, err)
	}
	got := make([]string, 0, len(fe.Faults))
	for _, f := range fe.Faults {
		got = append(got, f.Path)
	}
	if !slices.Equal(got, paths) {
		t.Fatalf("paths = %q, want %q: %v", got, paths, err)
	}
	return fe
}

func TestFaultPaths(t *testing.T) {
	const jev = `"api":"system-one","endpoint":"https://api.typesafe.ai/v1/systemone","model":"jev-1.14.0","key":"TYPESAFE_API_KEY","timeoutMs":1500`
	for _, tc := range []struct{ name, input, path string }{
		{"unknown top", extra(`"legacy":4`), "/legacy"},
		{"plan account missing", changed(`"id":"native-a"`, `"id":"native-a","billing":"plan"`), "/models/small/account"},
		{"plan account null", changed(`"id":"native-a"`, `"id":"native-a","billing":"plan","account":null`), "/models/small/account"},
		{"unknown model", changed(`"id":"native-a"`, `"id":"native-a","bogus":4`), "/models/small/bogus"},
		{"unknown patch path", changed(`"/output_config/effort":"low"`, `"/tools":[]`), "/models/small/efforts/low/~1tools"},
		{"unknown thinking field", changed(`"type":"adaptive"`, `"type":"adaptive","other":true`), "/models/small/efforts/low/~1thinking/other"},
		{"unknown ignored subagent key", extra(`"subagents":{"other":true}`), "/subagents/other"},
		{"empty id", changed(`"native-a"`, `""`), "/models/small/id"},
		{"whitespace provider", changed(`"mock"`, `"mock provider"`), "/models/small/provider"},
		{"invalid alias default key", changed(`"router/auto"`, `"router/bad name"`), "/aliasDefaults/router~1bad name"},
		{"alias with byte order mark", changed(`"router/auto"`, `"gateway/\uFEFFauto"`), "/aliasDefaults/gateway~1\uFEFFauto"},
		{"alias equals default group", changed(`"router/auto":"g1"`, `"g1":"g1"`), "/aliasDefaults/g1"},
		{"alias equals a different gateway group", changed(`"router/auto":"g1"`, `"g2":"g1"`), "/aliasDefaults/g2"},
		{"undeclared gateway group", changed(`"router/auto":"g1"`, `"router/auto":"small"`), "/aliasDefaults/router~1auto"},
		{"unknown route model", changed(`"model":"small"`, `"model":"missing"`), "/routes/micro/model"},
		{"unconfigured route effort", changed(`"micro":{"model":"small","effort":"low"}`, `"micro":{"model":"small","effort":"high"}`), "/routes/micro/effort"},
		{"model-only override", extra(`"activities":{"code":{"high":{"model":"small"}}}`), "/activities/code/high/model"},
		{"effort-only override", extra(`"activities":{"code":{"micro":{"effort":"high"}}}`), "/activities/code/micro/effort"},
		{"empty override", extra(`"activities":{"code":{"micro":{}}}`), "/activities/code/micro"},
		{"missing tier", changed(`,"high":{"model":"big","effort":"high"}`, ``), "/routes/high"},
		{"missing candidate", changed(`["small","big"]`, `["small"]`), "/candidateOrder"},
		{"duplicate candidate", changed(`["small","big"]`, `["small","big","small"]`), "/candidateOrder/2"},
		{"extra candidate", changed(`["small","big"]`, `["small","big","extra"]`), "/candidateOrder/2"},
		{"empty efforts", changed(`"low":{"/thinking":{"type":"adaptive"},"/output_config/effort":"low"}`, ``), ""},
		{"invalid effort level", changed(`"high":{}`, `"ultra":{}`), ""},
		{"fallback provider", strings.Replace(extra(`"fallbacks":{"small":["big"]}`), `"native-b","provider":"mock"`, `"native-b","provider":"other","domain":"mock"`, 1), "/fallbacks/small/0"},
		{"fallback domain", strings.Replace(extra(`"fallbacks":{"small":["big"]}`), `"native-b","provider":"mock"`, `"native-b","provider":"mock","domain":"other"`, 1), "/fallbacks/small/0"},
		{"E9 fallback patch mismatch", strings.Replace(extra(`"fallbacks":{"small":["big"]}`), `"/output_config/effort":"low","/thinking"`, `"/output_config/effort":"medium","/thinking"`, 1), "/fallbacks/small/0"},
		{"fallback missing effort", extra(`"fallbacks":{"big":["small"]}`), "/fallbacks/big/0"},
		{"fallback self", extra(`"fallbacks":{"small":["small"]}`), "/fallbacks/small/0"},
		{"fallback duplicate", extra(`"fallbacks":{"small":["big","big"]}`), "/fallbacks/small/1"},
		{"fallback target undeclared", extra(`"fallbacks":{"small":["unknown"]}`), "/fallbacks/small/0"},
		{"fallback effort changes", extra(`"fallbacks":{"small":["big@high"]}`), "/fallbacks/small/0"},
		{"unknown active", extra(`"classifier":{"active":"missing"}`), "/classifier/active"},
		{"legacy OpenAI API", client(strings.Replace(jev, "system-one", "openai-decisions", 1)), "/classifier/clients/jev/api"},
		{"placeholder", client(strings.Replace(jev, "v1/systemone", "v1/{placeholder}", 1)), "/classifier/clients/jev/endpoint"},
		{"relative URL", client(strings.Replace(jev, "https://api.typesafe.ai", "", 1)), "/classifier/clients/jev/endpoint"},
		{"null key not loopback", client(strings.Replace(jev, `"TYPESAFE_API_KEY"`, "null", 1)), "/classifier/clients/jev/key"},
		{"token-like key", client(strings.Replace(jev, `TYPESAFE_API_KEY`, `sk-synthetic-placeholder`, 1)), "/classifier/clients/jev/key"},
		{"unapproved endpoint", client(strings.Replace(jev, "api.typesafe.ai", "example.invalid", 1)), "/classifier/clients/jev"},
		{"unapproved model", client(strings.Replace(jev, "jev-1.14.0", "new-model", 1)), "/classifier/clients/jev"},
		{"client timeout above approval", client(strings.Replace(jev, "1500", "1501", 1)), "/classifier/clients/jev/timeoutMs"},
		{"timeout above active client", extra(`"classifier":{"active":"jev","timeoutMs":1501}`), "/classifier/timeoutMs"},
		{"too much dialogue", extra(`"classifier":{"recentTurns":7}`), "/classifier/recentTurns"},
		{"text limit too high", extra(`"classifier":{"maxTextChars":1201}`), "/classifier/maxTextChars"},
		{"text limit zero", extra(`"classifier":{"maxTextChars":0}`), "/classifier/maxTextChars"},
		{"in-loop bar", extra(`"policy":{"inLoopMoveBar":1.1}`), "/policy/inLoopMoveBar"},
		{"pivot zero", extra(`"policy":{"upgradePivotUsd":0}`), "/policy/upgradePivotUsd"},
		{"bad duration", extra(`"state":{"pendingTtl":"0s"}`), "/state/pendingTtl"},
		{"unknown hold", extra(`"holds":{"authentication":"5m"}`), "/holds/authentication"},
		{"unconfigured capability", changed(`"id":"native-a"`, `"id":"native-a","capability":{"high":2}`), "/models/small/capability/high"},
		{"negative price", changed(`"id":"native-a"`, `"id":"native-a","input":-1`), "/models/small/input"},
		{"nonobject root", `[]`, ""},
		{"trailing document", minimal + `{}`, ""},
		{"syntax", `{"routes":[}`, "/routes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			switch tc.name {
			case "empty efforts":
				_ = assertFaults(t, tc.input, "/models/small/efforts", "/routes/low/effort", "/routes/micro/effort")
			case "invalid effort level":
				_ = assertFaults(t, tc.input, "/models/big/efforts/ultra", "/routes/high/effort", "/routes/medium/effort")
			default:
				_ = assertFaults(t, tc.input, tc.path)
			}
		})
	}
}

func TestOwnHistoryRequiresSingleProvider(t *testing.T) {
	flagged := changed(`"id":"native-a"`, `"id":"native-a","requiresOwnHistory":true`)
	c := parse(t, []byte(flagged))
	if m, _ := c.Model("small"); !m.RequiresOwnHistory {
		t.Fatal("single-provider catalog lost requiresOwnHistory")
	}
	mixed := strings.Replace(flagged, `"native-b","provider":"mock"`, `"native-b","provider":"other"`, 1)
	_ = assertFaults(t, mixed, "/models/small/requiresOwnHistory")
}

func TestFaultAggregation(t *testing.T) {
	const input = `{"models":{"small":{"id":"native","provider":"mock","gateway_model":"g","efforts":{"low":{}}},"small":{}},"candidateOrder":["small"],"aliasDefaults":{"router/a":"g"},"routes":{"micro":{"model":"small","effort":"low"},"low":{"model":"small","effort":"low"},"medium":{"model":"small","effort":"low"},"high":{"model":"small","effort":"low"}},"policy":{"upgradeVotes":0,"a/b~c":4},"state":{"scopeTtl":"bad"},"classifier":{"maxTextChars":-1}}`
	_ = assertFaults(t, input, "/classifier/maxTextChars", "/models/small", "/policy/a~1b~0c", "/policy/upgradeVotes", "/state/scopeTtl")
}

func TestRolloutImport(t *testing.T) {
	for _, legacy := range []string{"", "table", "shadow", "auto"} {
		for _, engine := range []string{"", "table", "auto"} {
			for _, state := range []string{"off", "shadow", "live"} {
				if engine == "" && state != "shadow" {
					continue
				}
				t.Run(legacy+"/"+state+"/"+engine, func(t *testing.T) {
					var fields []string
					mapped := "table"
					if legacy == "auto" {
						mapped = "auto"
					}
					if legacy != "" {
						fields = append(fields, fmt.Sprintf(`"routingEngine":%q`, legacy))
					}
					if engine != "" {
						fields = append(fields, fmt.Sprintf(`"rollout":{"state":%q,"engine":%q}`, state, engine))
					}
					input := minimal
					if len(fields) > 0 {
						input = extra(strings.Join(fields, ","))
					}
					if legacy != "" && engine != "" && mapped != engine {
						_ = assertFaults(t, input, "/routingEngine")
						return
					}
					want := engine
					if want == "" {
						want = mapped
						if legacy != "shadow" {
							state = "live"
						}
					}
					got := parse(t, []byte(input)).Rollout()
					if got.State != contract.RolloutState(state) || got.Engine != contract.RolloutEngine(want) {
						t.Fatalf("Rollout = %+v, want %s/%s", got, state, want)
					}
				})
			}
		}
	}
}

func TestClassifierOptIn(t *testing.T) {
	ignored := parse(t, []byte(extra(`"classifier":"jev","classifiers":["inert"],"context":{"recentTurns":1}`)))
	if cfg := ignored.Classifier(); cfg.Active != nil || cfg.RecentTurns != 6 || cfg.Clients["jev"].TimeoutMS != 1500 || !slices.Equal(ignored.Ignored, []string{"/classifier", "/classifiers"}) {
		t.Fatal("legacy settings affected classifier")
	}
	for _, tc := range []struct {
		config, id string
		timeout    int
	}{
		{`"active":"jev"`, "jev", 1500},
		{`"active":"ollama","timeoutMs":4500`, "ollama", 4500},
		{`"active":"clef-flash","clients":{"clef-flash":{"api":"system-one","endpoint":"https://api.cloudflare.com/client/v4/accounts/test-account/ai/run/@cf/cloudflare/clef-flash","model":"clef-flash","key":"CLOUDFLARE_API_TOKEN","timeoutMs":2500}}`, "clef-flash", 2500},
	} {
		t.Run(tc.id, func(t *testing.T) {
			cfg := parse(t, []byte(extra(`"classifier":{`+tc.config+`}`))).Classifier()
			if cfg.Active == nil || *cfg.Active != tc.id || cfg.TimeoutMS != tc.timeout {
				t.Fatal("unexpected effective classifier")
			}
		})
	}
}

func TestActivityOverridesAndEffortParity(t *testing.T) {
	c := parse(t, []byte(extra(`"fallbacks":{"small":["big@low"]},"activities":{"code":{"micro":{"model":"big"}},"docs":{"high":{"effort":"low"}}}`)))
	for _, tc := range []struct {
		tier     contract.Tier
		activity contract.Activity
		want     contract.CatalogRoute
	}{
		{contract.TierMicro, contract.ActivityCode, contract.CatalogRoute{Model: "big", Effort: contract.EffortLow}},
		{contract.TierHigh, contract.ActivityDocs, contract.CatalogRoute{Model: "big", Effort: contract.EffortLow}},
		{contract.TierMicro, contract.ActivityDocs, contract.CatalogRoute{Model: "small", Effort: contract.EffortLow}},
	} {
		if got, ok := c.Route(tc.tier, tc.activity); !ok || got != tc.want {
			t.Errorf("route = %v/%v, want %v", got, ok, tc.want)
		}
	}
	m, _ := c.Model("small")
	if got := string(m.Efforts[contract.EffortLow][contract.PathThinking]); got != `{"type":"adaptive"}` {
		t.Fatalf("lost whole thinking patch: %s", got)
	}
	if got := c.Fallbacks("small"); len(got) != 1 || got[0].Model != "big" || got[0].Effort == nil || *got[0].Effort != contract.EffortLow {
		t.Fatalf("bad fallback: %+v", got)
	}
}

func TestHolderLastGoodAndConcurrentReaders(t *testing.T) {
	h := catalog.NewHolder()
	if _, ok := h.Get("a"); ok {
		t.Fatal("unexpected initial catalog")
	}
	input := []byte(extra(`"classifiers":{}`))
	if err := h.Update("a", input); err != nil {
		t.Fatal(err)
	}
	first, _ := h.Get("a")
	if err := h.Update("a", []byte(`{}`)); !errors.Is(err, catalog.ErrInvalidCatalog) {
		t.Fatalf("bad catalog update error = %v", err)
	}
	if got, _ := h.Get("a"); got.Version() != first.Version() {
		t.Fatal("failed update changed published catalog")
	}
	if _, ok := h.Get("b"); ok {
		t.Fatal("leaked catalog to another tenant")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				c, ok := h.Get("a")
				if !ok {
					t.Error("lost published catalog")
					return
				}
				c.Ignored[0] = "changed"
				cfg := c.Classifier()
				*cfg.Clients["jev"].Key = "changed"
				m, _ := c.Model("small")
				m.Efforts[contract.EffortLow][contract.PathThinking][0] = '?'
				c.Turn().HarnessPrefixes[0] = "changed"
				c.CandidateOrder()[0] = "changed"
			}
		})
	}
	for range 10 {
		if err := h.Update("a", input); err != nil {
			t.Error(err)
		}
	}
	wg.Wait()
	c, _ := h.Get("a")
	m, _ := c.Model("small")
	if c.Ignored[0] != "/classifiers" || *c.Classifier().Clients["jev"].Key != "TYPESAFE_API_KEY" || c.CandidateOrder()[0] != "small" || c.Turn().HarnessPrefixes[0] != "<system-reminder>" || !json.Valid(m.Efforts[contract.EffortLow][contract.PathThinking]) {
		t.Fatal("reader changed checked snapshot")
	}
	if err := h.Update("a", append(input, '\n')); err != nil {
		t.Fatal(err)
	}
	if next, _ := h.Get("a"); next.Version() == first.Version() {
		t.Fatal("raw input version did not change after reload")
	}
}

func TestConfiguredValues(t *testing.T) {
	input := strings.Replace(extra(`"state":{"scopeTtl":"2h","pendingTtl":"5m"},"holds":{"overload":"3m"},"turn":{"harnessPrefixes":["Example marker"]},"policy":{"reviewEveryRequests":0},"modes":{"cost":{"policy":{"reviewEveryRequests":2}}},"margin":{"cost":0.2},"activityHorizonRequests":{"code":4},"cache":{"mode":"explicit","effortScope":"shared","writeMultiplier":{"5m":1.5},"ttlMs":{"5m":250000},"warmMarginMs":20000},"context":{"recentTurns":4,"maxTextChars":600},"classifier":{"recentTurns":0,"maxTextChars":1}`), `"id":"native-a"`, `"id":"native-a","domain":"same-history","account":"quota-x","billing":"credits","strength":1,"input":0,"output":7,"cacheRead":0.02,"longContext":{"above":100000,"multiplier":5},"offPeak":{"multiplier":0.5,"peakDays":[1,2,5],"peakHoursUtc":[[1,4],[6,10]]},"contextWindow":1000000,"imageInput":true,"autoUse":{"cost":"recovery"},"capability":{"low":{"default":1,"code":1.5}}`, 1)
	c := parse(t, []byte(input))
	if a, ok := c.AliasDefault("router/auto"); !ok || a != "g1" {
		t.Fatalf("alias default = %s/%v", a, ok)
	}
	if a, ok := c.AliasDefault("router/absent"); ok || a != "" {
		t.Fatal("invented alias default")
	}
	if c.Policy().ReviewEveryRequests != 0 || c.TablePolicy(contract.ModeCost).ReviewEveryRequests != 2 || c.TablePolicy(contract.ModeBalanced).ReviewEveryRequests != 0 {
		t.Fatal("table policy override leaked across engines or modes")
	}
	if c.Margin(contract.ModeCost) != 0.2 || c.Margin(contract.ModeBalanced) != 0 || c.ActivityHorizonRequests(contract.ActivityCode) != 4 {
		t.Fatal("lost margin or activity horizon")
	}
	if state := c.State(); state.ScopeTTL != 2*time.Hour || state.PendingTTL != 5*time.Minute {
		t.Fatalf("bad state durations: %+v", state)
	}
	if c.Holds()["overload"] != 3*time.Minute || c.Holds()["rate_limit"] != 5*time.Minute || !slices.Equal(c.Turn().HarnessPrefixes, []string{"Example marker"}) {
		t.Fatal("bad hold or turn overrides")
	}
	if cfg := c.Classifier(); cfg.RecentTurns != 0 || cfg.MaxTextChars != 1 {
		t.Fatal("v1 classifier limits did not take precedence over legacy context")
	}
	if cache := c.Cache(); cache.Mode != "explicit" || cache.EffortScope != "shared" || cache.WriteMultiplier["5m"] != 1.5 || cache.WriteMultiplier["1h"] != 2 || cache.TTLMS["5m"] != 250000 || cache.WarmMarginMS != 20000 {
		t.Fatalf("bad cache: %+v", cache)
	}
	m, _ := c.Model("small")
	if m.Domain != "same-history" || *m.Account != "quota-x" || !m.ImageInput || *m.ContextWindow != 1000000 || m.AutoUse[contract.ModeCost] != "recovery" || m.Capability[contract.EffortLow].Activities[contract.ActivityCode] != 1.5 {
		t.Fatalf("bad model config: %+v", m)
	}
	prices := m.Prices
	if *prices.Input != 0 || *prices.Output != 7 || *prices.CacheRead != 0.02 || prices.LongContext.Above != 100000 || prices.OffPeak.PeakHoursUTC[1] != [2]int{6, 10} {
		t.Fatalf("bad prices: %+v", prices)
	}
	c.Routes()[contract.TierMicro] = contract.CatalogRoute{}
	m.Capability[contract.EffortLow].Activities[contract.ActivityCode] = 0
	m.Prices.OffPeak.PeakHoursUTC[1] = [2]int{}
	m, _ = c.Model("small")
	if c.Routes()[contract.TierMicro].Model != "small" || m.Capability[contract.EffortLow].Activities[contract.ActivityCode] != 1.5 || m.Prices.OffPeak.PeakHoursUTC[1] != [2]int{6, 10} {
		t.Fatal("accessors leaked mutable catalog data")
	}
}

func TestAdditionalFaultPaths(t *testing.T) {
	for _, tc := range []struct{ name, input, path string }{
		{"no effort map", changed(`,"efforts":{"low":{"/thinking":{"type":"adaptive"},"/output_config/effort":"low"}}`, ``), "/models/small/efforts"},
		{"unknown base cell key", changed(`"micro":{"model":"small"`, `"micro":{"other":false,"model":"small"`), "/routes/micro/other"},
		{"unknown activity", extra(`"activities":{"unknown":{}}`), "/activities/unknown"},
		{"unknown tier", extra(`"activities":{"code":{"uncertain":{"effort":"low"}}}`), "/activities/code/uncertain"},
		{"negative review interval", extra(`"policy":{"reviewEveryRequests":-1}`), "/policy/reviewEveryRequests"},
		{"fractional voter cap", extra(`"policy":{"downgradeVotes":2.5}`), "/policy/downgradeVotes"},
		{"margin bound", extra(`"margin":{"cost":1.01}`), "/margin/cost"},
		{"zero horizon", extra(`"activityHorizonRequests":{"code":0}`), "/activityHorizonRequests/code"},
		{"unknown rollout property", extra(`"rollout":{"live":true}`), "/rollout/live"},
		{"retired gateway shape", extra(`"gateway":{}`), "/gateway"},
		{"retired Jev shape", extra(`"jev":{}`), "/jev"},
		{"unsupported account reset", extra(`"accounts":{"quota":{"reset":{"monthly":1,"tz":"UTC"}}}`), "/accounts"},
		{"unapproved Clef account path", extra(`"classifier":{"clients":{"test":{"api":"system-one","endpoint":"https://api.cloudflare.com/client/v4/accounts/x%2Fy/ai/run/@cf/cloudflare/clef","model":"clef","key":"CLOUDFLARE_API_TOKEN","timeoutMs":3000}}}`), "/classifier/clients/test"},
		{"invalid UTF8", string([]byte{0xff}), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "no effort map" {
				_ = assertFaults(t, tc.input, tc.path, "/routes/low/effort", "/routes/micro/effort")
				return
			}
			_ = assertFaults(t, tc.input, tc.path)
		})
	}
}

func TestCatalogIntegralNumbers(t *testing.T) {
	for _, tc := range []struct {
		number string
		valid  bool
	}{
		{"30000.0", true}, {"3e4", true}, {"0.003E+7", true}, {"3000000e-2", true},
		{"1.5", false}, {"1e400", false}, {"3e999999999999999999999", false},
		{"29999.9999999999999999999", false},
	} {
		t.Run(tc.number, func(t *testing.T) {
			t.Parallel()
			input := extra(`"classifier":{"deadlineMs":` + tc.number + `}`)
			if !tc.valid {
				_ = assertFaults(t, input, "/classifier/deadlineMs")
				return
			}
			if got := parse(t, []byte(input)).Classifier().DeadlineMS; got != 30000 {
				t.Errorf("deadline = %d, want 30000", got)
			}
		})
	}
}

func TestDuplicateGatewayModel(t *testing.T) {
	input := changed(`"gateway_model":"g2"`, `"gateway_model":"g1"`)
	_ = assertFaults(t, input, "/models/small/gateway_model")
}

func TestCatalogNestingLimit(t *testing.T) {
	nested := func(n int) string {
		return extra(`"classifiers":` + strings.Repeat("[", n) + "0" + strings.Repeat("]", n))
	}
	if got := parse(t, []byte(nested(63))).CandidateOrder(); len(got) != 2 {
		t.Fatalf("catalog at the nesting limit has candidates %v, want two", got)
	}
	fault := assertFaults(t, nested(64), "/classifiers"+strings.Repeat("/0", 64)).Faults[0]
	if !strings.Contains(fault.Msg, "nesting is too deep") {
		t.Fatalf("unexpected fault: %+v", fault)
	}
}

func TestFallbackIntegralPatchParity(t *testing.T) {
	input := extra(`"fallbacks":{"small":["big"]}`)
	input = strings.Replace(input, `"type":"adaptive"`, `"type":"enabled","budget_tokens":3e4`, 1)
	input = strings.Replace(input, `"type":"adaptive"`, `"type":"enabled","budget_tokens":30000.0`, 1)
	c := parse(t, []byte(input))
	m, _ := c.Model("small")
	if got := string(m.Efforts[contract.EffortLow][contract.PathThinking]); got != `{"budget_tokens":30000,"type":"enabled"}` {
		t.Fatalf("unexpected thinking patch %s", got)
	}
}

func TestCapabilityFallbackAndCacheOverride(t *testing.T) {
	catalogJSON := changed(`"gateway_model":"g2","efforts"`, `"gateway_model":"g2","cache":{"mode":"disabled","effortScope":"shared"},"capability":{"low":{"default":0,"code":1.5}},"efforts"`)
	catalogJSON = strings.TrimSuffix(catalogJSON, "}") + `,
	 "rollout":{"state":"live","engine":"auto"},"activities":{"code":{"low":{"model":"big"}}},
	 "cache":{"mode":"explicit","effortScope":"separate"},"policy":{"outputEstimateTokens":19}}`
	c := parse(t, []byte(catalogJSON))
	m, _ := c.Model("big")
	if m.CapabilityFor("low", "code") != 1.5 || m.CapabilityFor("low", "docs") != 0 || m.CapabilityFor("high", "code") != 1 {
		t.Fatalf("wrong explicit, default or tier fallback: %+v", m)
	}
	if c.Policy().OutputEstimateTokens != 19 || c.CacheFor("small").Mode != "explicit" || c.CacheFor("big").Mode != "disabled" {
		t.Fatal("output estimate or per-model cache was not loaded")
	}
	m.Cache.TTLMS["5m"] = 1
	if c.CacheFor("big").TTLMS["5m"] != 300000 {
		t.Fatal("model accessor leaked cache configuration")
	}
	warnings := c.CapabilityWarnings()
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/models/big/capability/low/code", false},
		{"/models/big/capability/low/default", false},
		{"/models/big/capability/low/docs", true},
		{"/models/big/capability/high/default", true},
	} {
		if got := slices.ContainsFunc(warnings, func(w catalog.Fault) bool { return w.Path == tc.path }); got != tc.want {
			t.Errorf("warning at %s = %t, want %t", tc.path, got, tc.want)
		}
	}
	_ = assertFaults(t, strings.Replace(catalogJSON, `"mode":"disabled"`, `"mode":"wrong"`, 1), "/models/big/cache/mode")
	_ = assertFaults(t, strings.Replace(catalogJSON, `"outputEstimateTokens":19`, `"outputEstimateTokens":0`, 1), "/policy/outputEstimateTokens")
}

func TestAdaptiveEconomicsBasePolicyOnly(t *testing.T) {
	for _, v := range []string{`null`, `"true"`, `1`} {
		_ = assertFaults(t, extra(`"policy":{"adaptiveEconomics":`+v+`}`), "/policy/adaptiveEconomics")
	}
	for _, mode := range []string{"cost", "quality"} {
		_ = assertFaults(t, extra(`"modes":{"`+mode+`":{"policy":{"adaptiveEconomics":false}}}`), "/modes/"+mode+"/policy/adaptiveEconomics")
	}
}
