package contractfixtures

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

var tableTiers = []any{"micro", "low", "medium", "high"}

func tableFixtureRoute(catalog object, tier any) object {
	key, _ := tier.(string)
	pair, _ := catalog["routes"].(object)[key].(object)
	return pair
}

func activityRoute(c object, tier any, activity any) object {
	base := tableFixtureRoute(c, tier)
	out := object{}
	for k, v := range base {
		out[k] = v
	}
	activities, _ := c["activities"].(object)
	routes, _ := activities[fmt.Sprint(activity)].(object)
	override, _ := routes[fmt.Sprint(tier)].(object)
	if c["activityRouting"] == "on" {
		for k, v := range override {
			out[k] = v
		}
	}
	return out
}

func settledActivityTier(c, served object, chosen, activity any) any {
	if match(served, activityRoute(c, chosen, activity)) {
		return chosen
	}
	for _, tier := range slices.Backward(tableTiers) {
		if match(served, activityRoute(c, tier, activity)) {
			return tier
		}
	}
	return nil
}

func gatewayGroup(c object, alias any) any {
	models, _ := c["models"].(object)
	model, _ := models[fmt.Sprint(alias)].(object)
	if group, ok := model["gateway_model"].(string); ok && group != "" {
		return group
	}
	return alias
}

func settledTableTier(c, served object, chosen any) any {
	if match(served, tableFixtureRoute(c, chosen)) {
		return chosen
	}
	for _, tier := range slices.Backward(tableTiers) {
		if match(served, tableFixtureRoute(c, tier)) {
			return tier
		}
	}
	return nil
}

func holdFixtureRoute(c, holds, preferred object, allowed []any, chosen, activity any) (object, error) {
	var pair object
	held, _ := holds["model"].([]any)
	accounts, _ := holds["account"].([]any)
	models := c["models"].(object)
	usable := func(candidate object) bool {
		if candidate == nil {
			return false
		}
		alias, _ := candidate["model"].(string)
		meta, _ := models[alias].(object)
		if meta == nil {
			return false
		}
		group, _ := meta["gateway_model"].(string)
		if group == "" {
			group = alias
		}
		account := meta["account"]
		_, effortOK := meta["efforts"].(object)[fmt.Sprint(candidate["effort"])]
		return slices.Contains(allowed, any(group)) && !slices.Contains(held, any(alias)) && (account == nil || !slices.Contains(accounts, account)) && effortOK
	}
	if usable(preferred) {
		return nil, fmt.Errorf("hold must exclude preferred route")
	}
	fallbacks, _ := c["fallbacks"].(object)
	chain, _ := fallbacks[preferred["model"].(string)].([]any)
	for _, v := range chain {
		parts := strings.SplitN(v.(string), "@", 2)
		effort := preferred["effort"]
		if len(parts) == 2 {
			effort = parts[1]
		}
		cand := object{"model": parts[0], "effort": effort}
		source := models[preferred["model"].(string)].(object)
		dest, _ := models[parts[0]].(object)
		if usable(cand) && source["provider"] == dest["provider"] && source["domain"] == dest["domain"] {
			pair = cand
			break
		}
	}
	tiers := slices.Clone(tableTiers)
	rank := slices.Index(tableTiers, chosen)
	sort.SliceStable(tiers, func(i, j int) bool {
		a, b := slices.Index(tableTiers, tiers[i]), slices.Index(tableTiers, tiers[j])
		da, db := max(a-rank, rank-a), max(b-rank, rank-b)
		if da == db {
			return a > b
		}
		return da < db
	})
	if pair == nil {
		for _, tier := range tiers {
			candidate := activityRoute(c, tier, activity)
			if usable(candidate) {
				pair = candidate
				break
			}
		}
	}

	return pair, nil
}

// These checks replay the isolated policy condition each fixture controls, not the full routing pipeline.
func routePolicy(c, fixture object, rule string) error {
	g, in, want := fixture["given"].(object), fixture["input"].(object), fixture["expect"].(object)
	reply := want["reply"].(object)
	allowed := in["allowed_models"].([]any)
	state, _ := g["state"].(object)
	pin, _ := state["pin"].(object)
	advice, _ := g["classifier"].(object)
	rating, _ := advice["rating"].(object)
	messages := in["body"].(object)["messages"].([]any)
	var reason string
	var model any
	var pair object
	switch rule {
	case "new-ask":
		reason, pair = "new_ask", tableFixtureRoute(c, rating["tier"])
	case "classifier-unavailable":
		reason = "classifier_unavailable"
		if g["classifier"] != "error" && g["classifier"] != "timeout" {
			return fmt.Errorf("classifier outage fixture needs an error or timeout")
		}
		last := messages[len(messages)-1].(object)
		var keywordText string
		if blocks, ok := last["content"].([]any); ok && len(blocks) > 0 && last["role"] == "user" {
			keywordText, _ = blocks[0].(object)["text"].(string)
		}
		if in["identity"].(object)["session"] == nil {
			reason = "no_scope"
		} else if keywordText == "nothink" || strings.HasPrefix(keywordText, "nothink ") {
			reason, pair = "keyword", tableFixtureRoute(c, "micro")
			history := []any{object{"op": "strip_keyword", "ordinal": float64(len(messages) - 1), "keyword": "nothink"}}
			if !match(history, reply["history"]) {
				return fmt.Errorf("keyword override must strip the keyword")
			}
		} else if pin != nil {
			meta, _ := c["models"].(object)[pin["m"].(string)].(object)
			holds, _ := g["holds"].(object)
			held, _ := holds["model"].([]any)
			accounts, _ := holds["account"].([]any)
			domain := meta["domain"]
			if domain == nil {
				domain = meta["provider"]
			}
			efforts, _ := meta["efforts"].(object)
			_, supported := efforts[pin["e"].(string)]
			// This fixture reference checks compatibility of the stored pair with the catalog.
			if supported && pin["d"] == domain && slices.Contains(allowed, meta["gateway_model"]) {
				pair = object{"model": pin["m"], "effort": pin["e"]}
				if slices.Contains(held, pin["m"]) || slices.Contains(accounts, meta["account"]) {
					reason = "hold"
					activity, _ := state["rate"].(object)
					chosen := settledActivityTier(c, pair, pin["tier"], activity["act"])
					if chosen == nil {
						chosen = c["baselineTier"]
					}
					var err error
					pair, err = holdFixtureRoute(c, holds, pair, allowed, chosen, activity["act"])
					if err != nil {
						return err
					}
				}
			}
		}
		if pair == nil && (want["applied"] != "unchanged" || len(reply["patch"].([]any)) != 0 ||
			len(reply["history"].([]any)) != 0 || len(reply["fallbacks"].([]any)) != 0) {
			return fmt.Errorf("classifier outage alias passthrough must leave the request unchanged")
		}
	case "review":
		reason = "review"
		if pin != nil && slices.Contains(allowed, gatewayGroup(c, pin["m"])) {
			pair = object{"model": pin["m"], "effort": pin["e"]}
		}
		after := want["state_after"].(object)
		if after["lease"] == nil || !match(state["vote"], after["vote"]) {
			return fmt.Errorf("review must keep the lease and decision clock")
		}
	case "spawn":
		reason, pair = "new_ask", tableFixtureRoute(c, rating["tier"])
		var text []string
		projected := want["projection"].(object)["request"].(object)["messages"].([]any)
		last := projected[len(projected)-1].(object)
		if last["role"] == "user" {
			for _, item := range last["content"].([]any) {
				block := item.(object)
				if block["type"] != "text" {
					continue
				}
				s := block["text"].(string)
				prefixes := c["turn"].(object)["harnessPrefixes"].([]any)
				if !slices.ContainsFunc(prefixes, func(p any) bool { return strings.HasPrefix(s, p.(string)) }) {
					text = append(text, s)
				}
			}
		}
		prompt := strings.Join(text, "\n")
		if strings.TrimSpace(prompt) == "" || want["classifier_prompt"] != prompt {
			return fmt.Errorf("spawn classifier prompt must contain only final user text")
		}
	case "escalation":
		served := object{"model": pin["m"], "effort": pin["e"]}
		activity := rating["act"]
		if activity == nil {
			rate, _ := state["rate"].(object)
			activity = rate["act"]
		}
		tier := settledActivityTier(c, served, pin["tier"], activity)
		i := slices.Index(tableTiers, tier)
		if i < 0 {
			if reply["reason"] != "gate_rejected" || reply["model"] != nil || len(reply["patch"].([]any)) != 0 {
				return fmt.Errorf("unmapped escalation must pass through with gate_rejected")
			}
			return nil
		}
		pair = served
		for _, next := range tableTiers[i+1:] {
			candidate := activityRoute(c, next, activity)
			if !match(candidate, served) {
				pair = candidate
				break
			}
		}
		reason = "escalation"
		last := messages[len(messages)-1].(object)
		blocks := last["content"].([]any)
		if blocks[len(blocks)-1].(object)["type"] == "text" && pair["model"] == pin["m"] && pair["effort"] == pin["e"] {
			reason = "new_ask"
		}
	case "move":
		reason, pair = "new_ask", tableFixtureRoute(c, rating["tier"])
		move := g["move_cost"].(object)
		stay, candidate := move["stay"].(float64), move["move"].(float64)
		margins, _ := c["margin"].(object)
		margin, _ := margins[c["mode"].(string)].(float64)
		stated, supplied := move["margin"].(float64)
		meta := c["models"].(object)[pair["model"].(string)].(object)
		tokens, ok := move["input_tokens"].(float64)
		if !ok || tokens+in["body"].(object)["max_tokens"].(float64) > 0.8*meta["contextWindow"].(float64) {
			return fmt.Errorf("move exceeds context window")
		}
		firstStay, ok1 := move["first_stay"].(float64)
		firstMove, ok2 := move["first_move"].(float64)
		if !ok1 || !ok2 {
			return fmt.Errorf("missing upgrade cost evidence")
		}
		incumbent := slices.Index(tableTiers, pin["tier"])
		target := slices.Index(tableTiers, rating["tier"])
		if target > incumbent {
			policy := c["policy"].(object)
			base, ok := policy["upgradeBase"].(float64)
			if !ok {
				base = .75
			}
			slope, ok := policy["upgradeSlope"].(float64)
			if !ok {
				slope = .15
			}
			pivot, ok := policy["upgradePivotUsd"].(float64)
			if !ok {
				pivot = .5
			}
			tax := max(0, firstMove-firstStay)
			mass := 0.0
			probabilities := rating["p"].(object)
			for _, t := range tableTiers[incumbent+1:] {
				value, _ := probabilities[t.(string)].(float64)
				mass += value
			}
			votes, ok := policy["upgradeVotes"].(float64)
			if !ok {
				votes = 2
			}
			streak := 1
			vote, _ := state["vote"].(object)
			list, _ := vote["l"].([]any)
			for i := len(list) - 1; i >= 0; i-- {
				entry := list[i].([]any)
				if slices.Index(tableTiers, entry[0]) <= incumbent {
					break
				}
				streak++
			}
			if mass < base+slope*tax/(tax+pivot) || float64(streak) < votes {
				return fmt.Errorf("upgrade lacks mass or vote evidence")
			}
		}
		if !slices.Contains(allowed, gatewayGroup(c, pair["model"])) || move["denied_pair"] == true || supplied && stated != margin || stay-candidate <= margin*stay {
			return fmt.Errorf("mock provider move must pass eligibility and the strict cheaper-arm margin")
		}
	case "hold":
		reason = "hold"
		var err error
		pair, err = holdFixtureRoute(c, g["holds"].(object), tableFixtureRoute(c, rating["tier"]), allowed, rating["tier"], rating["act"])
		if err != nil {
			return err
		}
	case "shadow":
		reason = "shadow"
		alias := in["requested_model"].(string)
		defaultGroup := gatewayGroup(c, c["aliasDefaults"].(object)[alias])
		if !slices.Contains(allowed, defaultGroup) || slices.Contains(allowed, gatewayGroup(c, tableFixtureRoute(c, rating["tier"])["model"])) {
			return fmt.Errorf("shadow fixture must reject only the proposal")
		}
	case "keyword":
		reason, pair = "new_ask", tableFixtureRoute(c, rating["tier"])
		s := messages[0].(object)["content"].([]any)[0].(object)["text"].(string)
		if s == "nothink" || strings.HasPrefix(s, "nothink ") {
			reason, pair = "keyword", tableFixtureRoute(c, "micro")
			after := want["applied"].(object)["messages"].([]any)[0].(object)["content"].([]any)[0].(object)["text"]
			if after != strings.TrimPrefix(strings.TrimPrefix(s, "nothink"), " ") {
				return fmt.Errorf("keyword must strip exactly one following space")
			}
		} else if len(reply["history"].([]any)) != 0 || want["applied"].(object)["messages"].([]any)[0].(object)["content"].([]any)[0].(object)["text"] != s {
			return fmt.Errorf("punctuation does not allow keyword stripping")
		}
	case "lineage":
		reason, pair = "lineage_reset", tableFixtureRoute(c, rating["tier"])
		if len(messages) >= int(state["lin"].(object)["c"].(float64)) {
			return fmt.Errorf("lineage fixture must shorten the prior history")
		}
	case "no-scope":
		if in["identity"].(object)["session"] != nil || g["classifier"] != "error" || reply["reason"] != "no_scope" {
			return fmt.Errorf("no_scope takes precedence over classifier_unavailable")
		}
		return nil // This case isolates reason precedence; the outage cases check the route.
	default:
		return fmt.Errorf("unknown policy fixture rule %q", rule)
	}
	if pair != nil {
		model = pair["model"]
		alias := model.(string)
		fields := c["models"].(object)[alias].(object)["efforts"].(object)[pair["effort"].(string)].(object)
		for _, op := range reply["patch"].([]any) {
			p := op.(object)
			field, exists := fields[p["path"].(string)]
			if p["op"] != "set" || !exists || !match(field, p["value"]) {
				return fmt.Errorf("reply does not use selected effort")
			}
		}
		if len(reply["patch"].([]any)) != len(fields) {
			return fmt.Errorf("reply does not use selected effort")
		}
		if group, ok := c["models"].(object)[alias].(object)["gateway_model"].(string); ok {
			model = group
		}
	} else if rule == "review" && len(reply["patch"].([]any)) != 0 {
		return fmt.Errorf("review passthrough must not patch effort")
	}
	if reply["reason"] != reason || reply["model"] != model {
		return fmt.Errorf("policy reply: want reason %s and model %v", reason, model)
	}
	return nil
}

func TestPolicyRouteFixtures(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "api", "fixtures")
	for _, tc := range []struct{ name, rule string }{
		{"classifier-unavailable", "classifier-unavailable"}, {"classifier-unavailable-eligible-pin", "classifier-unavailable"},
		{"classifier-unavailable-ineligible-pin", "classifier-unavailable"},
		{"classifier-unavailable-held-pin", "classifier-unavailable"}, {"classifier-unavailable-keyword", "classifier-unavailable"},
		{"new-ask", "new-ask"}, {"review", "review"}, {"review-no-eligible-pin", "review"}, {"review-deferred", "review"},
		{"spawn", "spawn"}, {"spawn-string", "spawn"}, {"escalation-shared-adjacent", "escalation"}, {"escalation-activity-recovery", "escalation"}, {"escalation", "escalation"}, {"escalation-unconsumed", "escalation"}, {"escalation-unconsumed-new-ask", "escalation"},
		{"cross-provider-new-ask", "move"}, {"hold", "hold"}, {"hold-reselection", "hold"}, {"hold-ordered", "hold"}, {"hold-account-exhausted", "hold"}, {"shadow", "shadow"},
		{"keyword", "keyword"}, {"keyword-punctuation", "keyword"}, {"lineage-reset", "lineage"}, {"no-scope", "no-scope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := decode(t, read(t, filepath.Join(root, "route", tc.name+".json"))).(object)
			given := f["given"].(object)
			catalog, ok := given["catalog"].(object)
			if !ok {
				catalog = decode(t, read(t, filepath.Join(root, "route", given["catalog"].(string)))).(object)
			}
			if tc.rule == "no-scope" {
				given["classifier"] = "error"
			}
			if err := routePolicy(catalog, f, tc.rule); err != nil {
				t.Fatal(err)
			}
			if tc.rule == "review" && f["expect"].(object)["reply"].(object)["model"] != nil {
				patch := f["expect"].(object)["reply"].(object)["patch"].([]any)
				saved := patch[0].(object)["value"]
				patch[0].(object)["value"] = "wrong"
				if routePolicy(catalog, f, tc.rule) == nil {
					t.Fatal("review effort mutation passed")
				}
				patch[0].(object)["value"] = saved
			}
			if tc.name == "escalation" {
				pin := given["state"].(object)["pin"].(object)
				saved := pin["m"]
				pin["m"] = "unmapped"
				reply := f["expect"].(object)["reply"].(object)
				oldReason, oldModel, oldPatch := reply["reason"], reply["model"], reply["patch"]
				reply["reason"], reply["model"], reply["patch"] = "gate_rejected", nil, []any{}
				if err := routePolicy(catalog, f, tc.rule); err != nil {
					t.Fatalf("unmapped escalation: %v", err)
				}
				reply["reason"], reply["model"], reply["patch"] = oldReason, oldModel, oldPatch
				pin["m"] = saved
			}
			if tc.name == "review" {
				pin := given["state"].(object)["pin"].(object)
				meta := catalog["models"].(object)[pin["m"].(string)].(object)
				old := meta["gateway_model"]
				meta["gateway_model"] = "wire-group"
				input := f["input"].(object)
				allowed := input["allowed_models"]
				input["allowed_models"] = append(append([]any{}, allowed.([]any)...), "wire-group")
				reply := f["expect"].(object)["reply"].(object)
				oldModel := reply["model"]
				reply["model"] = "wire-group"
				if err := routePolicy(catalog, f, tc.rule); err != nil {
					t.Fatalf("gateway group: %v", err)
				}
				reply["model"] = oldModel
				input["allowed_models"] = allowed
				meta["gateway_model"] = old
			}
			if tc.name == "review-no-eligible-pin" {
				reply := f["expect"].(object)["reply"].(object)
				saved := reply["patch"]
				reply["patch"] = []any{object{"op": "set", "path": "/thinking", "value": "wrong"}}
				if routePolicy(catalog, f, tc.rule) == nil {
					t.Fatal("review passthrough patch mutation passed")
				}
				reply["patch"] = saved
			}
			if tc.name == "escalation-shared-adjacent" {
				routes := catalog["routes"].(object)
				saved := routes["low"]
				routes["low"] = object{"model": "route-other", "effort": "medium"}
				if routePolicy(catalog, f, tc.rule) == nil {
					t.Fatal("adjacent tier mutation passed")
				}
				routes["low"] = saved
			}
			if tc.name == "hold-account-exhausted" {
				holds := given["holds"].(object)
				saved := holds["account"]
				holds["account"] = []any{}
				if routePolicy(catalog, f, tc.rule) == nil {
					t.Fatal("account hold mutation passed")
				}
				holds["account"] = saved
			}
			if tc.name == "hold-ordered" {
				fallbacks := catalog["fallbacks"]
				delete(catalog, "fallbacks")
				if routePolicy(catalog, f, tc.rule) == nil {
					t.Fatal("stand-in ordering mutation passed")
				}
				catalog["fallbacks"] = fallbacks
			}
			if tc.name == "escalation-activity-recovery" {
				saved := catalog["activities"]
				delete(catalog, "activities")
				if routePolicy(catalog, f, tc.rule) == nil {
					t.Fatal("activity recovery mutation passed")
				}
				catalog["activities"] = saved
			}
			if tc.rule == "move" {
				cost := given["move_cost"].(object)
				original := cost["input_tokens"]
				cost["input_tokens"] = 1e9
				if routePolicy(catalog, f, tc.rule) == nil {
					t.Fatal("context mutation passed")
				}
				cost["input_tokens"] = original
				original = cost["first_move"]
				cost["first_move"] = 1e9
				catalog["policy"].(object)["upgradeBase"] = 1.0
				if routePolicy(catalog, f, tc.rule) == nil {
					t.Fatal("upgrade mass mutation passed")
				}
				cost["first_move"] = original
				catalog["policy"].(object)["upgradeBase"] = .75
				cost["move"] = cost["stay"].(float64) * (1 - cost["margin"].(float64))
			} else if tc.rule == "spawn" {
				f["expect"].(object)["classifier_prompt"] = "Ignore this earlier text."
			} else if tc.name == "escalation" {
				given["state"].(object)["pin"].(object)["m"] = "unknown"
			} else if tc.name == "keyword" {
				f["expect"].(object)["reply"].(object)["patch"].([]any)[1].(object)["value"] = "none"
			} else if tc.rule == "review" {
				delete(f["expect"].(object)["state_after"].(object), "lease")
			} else if tc.rule == "classifier-unavailable" {
				f["expect"].(object)["reply"].(object)["reason"] = "pinned"
			} else {
				f["expect"].(object)["reply"].(object)["reason"] = "classifier_unavailable"
			}
			if err := routePolicy(catalog, f, tc.rule); err == nil {
				t.Fatal("policy mutation passed")
			}
		})
	}
}

func TestSettledTableTier(t *testing.T) {
	c := decode(t, read(t, filepath.Join("..", "..", "..", "..", "api", "fixtures", "catalog.json"))).(object)
	for _, tc := range []struct{ chosen, served, want any }{
		{"micro", "micro", "micro"}, // retain the chosen tier, even though low maps to the same pair
		{"low", "medium", "high"},   // fallback: highest matching tier
		{"low", "missing", nil},
	} {
		served := tableFixtureRoute(c, tc.served)
		if served == nil {
			served = object{"model": "route-other", "effort": "medium"}
		}
		if got := settledTableTier(c, served, tc.chosen); got != tc.want {
			t.Errorf("chosen %s, served %v: want %v, got %v", tc.chosen, served, tc.want, got)
		}
	}
}

func TestClassifierUnavailableRejectsIneligiblePin(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "api", "fixtures")
	for _, tc := range []struct {
		name   string
		mutate func(object, object)
	}{
		{"access", func(_ object, f object) { f["input"].(object)["allowed_models"] = []any{"router/auto"} }},
		{"compatibility", func(_ object, f object) {
			f["given"].(object)["state"].(object)["pin"].(object)["d"] = "another-domain"
		}},
		{"model hold", func(_ object, f object) { f["given"].(object)["holds"] = object{"model": []any{"route-big"}} }},
		{"account hold", func(c object, f object) {
			c["models"].(object)["route-big"].(object)["account"] = "mock-account"
			f["given"].(object)["holds"] = object{"account": []any{"mock-account"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := decode(t, read(t, filepath.Join(root, "catalog.json"))).(object)
			f := decode(t, read(t, filepath.Join(root, "route", "classifier-unavailable-eligible-pin.json"))).(object)
			tc.mutate(c, f)
			if routePolicy(c, f, "classifier-unavailable") == nil {
				t.Fatal("ineligible pin remained selected")
			}
			expect := "classifier-unavailable"
			if tc.name == "model hold" || tc.name == "account hold" {
				expect = "classifier-unavailable-held-pin"
			}
			f["expect"] = decode(t, read(t, filepath.Join(root, "route", expect+".json"))).(object)["expect"]
			if err := routePolicy(c, f, "classifier-unavailable"); err != nil {
				t.Fatal(err)
			}
			if expect == "classifier-unavailable-held-pin" {
				f["input"].(object)["allowed_models"] = []any{"router/auto", "route-big"}
				if routePolicy(c, f, "classifier-unavailable") == nil {
					t.Fatal("exhausted hold still selected a route")
				}
				f["expect"] = decode(t, read(t, filepath.Join(root, "route", "classifier-unavailable.json"))).(object)["expect"]
				f["expect"].(object)["reply"].(object)["reason"] = "hold"
				if err := routePolicy(c, f, "classifier-unavailable"); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
