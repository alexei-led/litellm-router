package contractfixtures

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestCatalogPolicy(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "api")
	c := schemas(t, root)
	raw := read(t, filepath.Join(root, "fixtures", "catalog.json"))
	for _, tc := range []struct {
		name string
		edit func(object)
		want string
	}{
		{"valid", func(object) {}, ""},
		{"valid gateway group distinct from ID", func(v object) {
			v["models"].(object)["route-small"].(object)["gateway_model"] = "shared-group"
			v["aliasDefaults"].(object)["router/auto"] = "shared-group"
		}, ""},
		{"margin outside fraction", func(v object) { v["margin"] = object{"balanced": 1.1} }, "catalog:"},
		{"nonpositive horizon", func(v object) { v["activityHorizonRequests"] = object{"docs": 0} }, "catalog:"},
		{"invalid alias name", func(v object) { v["aliasDefaults"].(object)["wrong name"] = "route-small" }, "catalog:"},
		{"unknown alias group", func(v object) { v["aliasDefaults"].(object)["router/auto"] = "unknown" }, "aliasDefaults.router/auto"},
		{"distinct native ID", func(v object) { v["models"].(object)["route-small"].(object)["id"] = "native-id" }, ""},
		{"invalid native ID", func(v object) { v["models"].(object)["route-small"].(object)["id"] = "" }, "catalog:"},
		{"non-boolean adaptive economics", func(v object) { v["policy"].(object)["adaptiveEconomics"] = "true" }, "catalog:"},
		{"zero pivot", func(v object) { v["policy"].(object)["upgradePivotUsd"] = 0 }, "catalog:"},
		{"sparse effort override", func(v object) { v["activities"] = object{"code": object{"low": object{"effort": "low"}}} }, ""},
		{"sparse model override", func(v object) { v["activities"] = object{"code": object{"low": object{"model": "route-small"}}} }, ""},
		{"unsupported inherited effort", func(v object) { v["activities"] = object{"code": object{"low": object{"effort": "max"}}} }, "activities.code.low.effort"},
		{"unknown route model", func(v object) { v["routes"].(object)["low"].(object)["model"] = "unknown" }, "routes.low.model"},
		{"unsupported route effort", func(v object) { v["routes"].(object)["low"].(object)["effort"] = "max" }, "routes.low.effort"},
		{"unknown activity route model", func(v object) {
			v["activities"] = object{"code": object{"low": object{"model": "unknown", "effort": "low"}}}
		}, "activities.code.low.model"},
		{"incomplete candidate order", func(v object) { v["candidateOrder"] = []any{"route-small"} }, "candidateOrder"},
		{"unknown candidate ID", func(v object) { v["candidateOrder"].([]any)[0] = "unknown" }, "candidateOrder"},
		{"duplicate candidate ID", func(v object) { v["candidateOrder"].([]any)[0] = "route-big" }, "candidateOrder"},
		{"conflicting rollout", func(v object) { v["routingEngine"] = "auto" }, "rollout.engine"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := decode(t, raw).(object)
			tc.edit(catalog)
			err := checkCatalog(c, "", catalog)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("got %v, want error containing %q (empty means success)", err, tc.want)
			}
		})
	}
}

func normalizedRollout(catalog object) (state, engine string, err error) {
	legacy, hasLegacy := catalog["routingEngine"].(string)
	engine = "table"
	if legacy == "auto" {
		engine = "auto"
	}
	if rollout, ok := catalog["rollout"].(object); ok {
		if hasLegacy && rollout["engine"] != engine {
			return "", "", errors.New("catalog: rollout.engine conflicts with routingEngine")
		}
		return rollout["state"].(string), rollout["engine"].(string), nil
	}
	return "shadow", engine, nil
}

func checkCatalogPolicy(catalog object) error {
	if _, _, err := normalizedRollout(catalog); err != nil {
		return err
	}
	models := catalog["models"].(object)
	groups := make(map[string]bool, len(models))
	for _, raw := range models {
		model := raw.(object)
		groups[model["gateway_model"].(string)] = true
	}
	for alias, group := range catalog["aliasDefaults"].(object) {
		if !groups[group.(string)] {
			return fmt.Errorf("catalog: aliasDefaults.%s refers to an unknown gateway group", alias)
		}
	}
	order := catalog["candidateOrder"].([]any)
	if len(order) != len(models) {
		return errors.New("catalog: candidateOrder must list every model alias exactly once")
	}
	for i, id := range order {
		if _, ok := models[id.(string)]; !ok {
			return fmt.Errorf("catalog: candidateOrder[%d] refers to an unknown model", i)
		}
	}
	checkRoutes := func(prefix string, routes object) error {
		for tier, raw := range routes {
			cell := raw.(object)
			model, ok := models[cell["model"].(string)].(object)
			if !ok {
				return fmt.Errorf("catalog: %s.%s.model refers to an unknown model", prefix, tier)
			}
			if _, ok := model["efforts"].(object)[cell["effort"].(string)]; !ok {
				return fmt.Errorf("catalog: %s.%s.effort is unsupported by its model", prefix, tier)
			}
		}
		return nil
	}
	if err := checkRoutes("routes", catalog["routes"].(object)); err != nil {
		return err
	}
	activities, _ := catalog["activities"].(object)
	for activity, routes := range activities {
		merged := object{}
		for tier, raw := range routes.(object) {
			cell := object{}
			for key, value := range catalog["routes"].(object)[tier].(object) {
				cell[key] = value
			}
			for key, value := range raw.(object) {
				cell[key] = value
			}
			merged[tier] = cell
		}
		if err := checkRoutes("activities."+activity, merged); err != nil {
			return err
		}
	}
	return nil
}

func TestRolloutNormalization(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "api")
	c := schemas(t, root)
	raw := read(t, filepath.Join(root, "fixtures", "catalog.json"))
	for _, tc := range []struct {
		name          string
		legacy        string
		explicit      object
		state, engine string
	}{
		{"default", "", nil, "shadow", "table"},
		{"table import", "table", nil, "shadow", "table"},
		{"shadow import", "shadow", nil, "shadow", "table"},
		{"auto import", "auto", nil, "shadow", "auto"},
		{"explicit live", "shadow", object{"state": "live", "engine": "table"}, "live", "table"},
		{"explicit off", "", object{"state": "off", "engine": "auto"}, "off", "auto"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := decode(t, raw).(object)
			delete(catalog, "rollout")
			delete(catalog, "routingEngine")
			if tc.legacy != "" {
				catalog["routingEngine"] = tc.legacy
			}
			if tc.explicit != nil {
				catalog["rollout"] = tc.explicit
			}
			if err := checkCatalog(c, "", catalog); err != nil {
				t.Fatal(err)
			}
			state, engine, err := normalizedRollout(catalog)
			if err != nil || state != tc.state || engine != tc.engine {
				t.Fatalf("got %s/%s (%v), want %s/%s", state, engine, err, tc.state, tc.engine)
			}
		})
	}
}

func TestStoredRatingActivity(t *testing.T) {
	c := schemas(t, filepath.Join("..", "..", "..", "..", "api"))
	for _, path := range []string{"rate.act", "pend.018bcfe5-6800-7000-8000-000000000001.r.act"} {
		t.Run(path, func(t *testing.T) {
			snapshot := decode(t, read(t, filepath.Join("..", "..", "..", "..", "api", "fixtures", "auto-snapshot.json"))).(object)
			snapshot["pend"].(object)["018bcfe5-6800-7000-8000-000000000001"].(object)["r"] = decode(t, read(t, filepath.Join("..", "..", "..", "..", "api", "fixtures", "auto-snapshot.json"))).(object)["rate"]
			parts := strings.Split(path, ".")
			current := snapshot
			for _, part := range parts[:len(parts)-1] {
				current = current[part].(object)
			}
			current["act"] = "read"
			if err := validate(c, formatURL+"#/$defs/auto-snapshot", snapshot); err == nil {
				t.Fatal("invalid stored activity accepted")
			}
		})
	}
}

func TestClassifierRatingPolicy(t *testing.T) {
	c := schemas(t, filepath.Join("..", "..", "..", "..", "api"))
	for _, tc := range []struct {
		name, key string
		value     any
		want      string
	}{
		{"uncertain activity", "act", "uncertain", ""},
		{"observed activity is not a classifier activity", "act", "read", "schema"},
		{"confidence outside unit interval", "conf", 1.1, "schema"},
		{"nullable continuation", "continuation", nil, ""},
		{"valid phase", "phase", object{"choice": "verify", "p": 1.0}, ""},
		{"unknown phase", "phase", object{"choice": "review", "p": 1.0}, "schema"},
		{"invalid probability mass", "p", object{"micro": 0.0, "low": 0.0, "medium": 0.0, "high": 0.0, "uncertain": 0.0}, "sum to one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rating := object{"tier": "uncertain", "act": "code", "conf": 0.5,
				"p": object{"micro": 0.0, "low": 0.0, "medium": 0.0, "high": 0.0, "uncertain": 1.0}}
			rating[tc.key] = tc.value
			err := validate(c, formatURL+"#/$defs/rating", rating)
			if err != nil {
				err = fmt.Errorf("schema: %w", err)
			} else {
				err = checkRating(rating)
			}
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("got %v, want error containing %q (empty means success)", err, tc.want)
			}
		})
	}
}
