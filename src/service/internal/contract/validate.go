package contract

import (
	"encoding/json"
	"math"
	"reflect"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func (v RouteRequest) Validate() error      { return validate(v) }
func (v Identity) Validate() error          { return validate(v) }
func (v Projection) Validate() error        { return validate(v) }
func (v Block) Validate() error             { return validate(v) }
func (v RouteReply) Validate() error        { return validate(v) }
func (v Patch) Validate() error             { return validate(v) }
func (v History) Validate() error           { return validate(v) }
func (v Outcome) Validate() error           { return validate(v) }
func (v Attempt) Validate() error           { return validate(v) }
func (v Error) Validate() error             { return validate(v) }
func (v ClassifierRating) Validate() error  { return validate(v) }
func (v TierProbabilities) Validate() error { return validate(v) }
func (v Phase) Validate() error             { return validate(v) }
func (v Catalog) Validate() error           { return validate(v) }
func (v CatalogModel) Validate() error      { return validate(v) }
func (v ScopeSnapshot) Validate() error     { return validate(v) }
func (v Rate) Validate() error              { return validate(v) }
func (v Pending) Validate() error           { return validate(v) }
func (v Vote) Validate() error              { return validate(v) }
func (v VoteAdd) Validate() error           { return validate(v) }
func (v Failure) Validate() error           { return validate(v) }
func (v AutoState) Validate() error         { return validate(v) }
func (v AutoPending) Validate() error       { return validate(v) }

func catalogName(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' })
}

func variant(fields map[string]any, path, discriminator string, required ...string) error {
	for _, key := range required {
		if _, ok := fields[key]; !ok {
			return invalid(member(path, key), "required for this variant")
		}
	}
	for key := range fields {
		if key == discriminator {
			continue
		}
		allowed := false
		for _, expect := range required {
			if key == expect {
				allowed = true
				break
			}
		}
		if !allowed {
			return invalid(member(path, key), "not allowed for this variant")
		}
	}
	return nil
}

func checkObjectRules(f map[string]any, t reflect.Type, path string) error {
	bad := func(key, message string) error { return invalid(member(path, key), message) }
	switch t {
	case reflect.TypeFor[RouteRequest]():
		if !catalogName(f["requested_model"].(string)) {
			return bad("requested_model", "must be a non-empty name without whitespace")
		}
	case reflect.TypeFor[Projection]():
		for _, key := range [...]string{"tools_chars", "system_chars", "tool_result_chars", "tool_use_chars", "thinking_chars"} {
			if n, ok := f[key].(json.Number); ok {
				v, err := strconv.ParseUint(string(n), 10, 64)
				if err != nil || v > 2147483647 {
					return bad(key, "expected integer from 0 through 2147483647")
				}
			}
		}
	case reflect.TypeFor[Block]():
		switch BlockType(f["type"].(string)) {
		case BlockText:
			return variant(f, path, "type", "text")
		case BlockImage:
			return variant(f, path, "type")
		case BlockToolUse:
			return variant(f, path, "type", "id", "name", "act")
		case BlockToolResult:
			if err := variant(f, path, "type", "tool_use_id", "is_error", "text"); err != nil {
				return err
			}
			if utf8.RuneCountInString(f["text"].(string)) > 8000 {
				return bad("text", "exceeds 8000 code points")
			}
		case BlockThinking, BlockRedactedThinking:
			return variant(f, path, "type", "signature_sha256")
		}
	case reflect.TypeFor[SystemBlock]():
		if f["type"] != string(BlockText) {
			return bad("type", "expected text")
		}
		if utf8.RuneCountInString(f["text"].(string)) > 4000 {
			return bad("text", "exceeds 4000 code points")
		}
	case reflect.TypeFor[Patch]():
		if f["op"] == string(PatchSet) {
			if _, ok := f["value"]; !ok {
				return bad("value", "required for set")
			}
		} else if _, ok := f["value"]; ok {
			return bad("value", "forbidden for remove")
		}
	case reflect.TypeFor[History]():
		if f["op"] == string(HistoryStripThinking) {
			return variant(f, path, "op", "ordinals")
		}
		return variant(f, path, "op", "ordinal", "keyword")
	case reflect.TypeFor[EffortMessage]():
		if before, _ := f["before"].(json.Number).Int64(); before < 1 {
			return bad("before", "expected a positive ordinal")
		}
		if f["effort"] == string(EffortNone) {
			return bad("effort", "expected a native effort level")
		}
	case reflect.TypeFor[RouteReply]():
		if changes, ok := f["effort_messages"].([]any); ok && (len(changes) == 0 || len(changes) > MaxEffortMessages) {
			return bad("effort_messages", "expected 1 through 256 entries")
		}
		if len(f["fallbacks"].([]any)) > 1 {
			return bad("fallbacks", "at most one fallback")
		}
	case reflect.TypeFor[Outcome]():
		if n, ok := f["reject_check"].(json.Number); ok {
			check, _ := n.Int64()
			if check < 1 || check > 7 {
				return bad("reject_check", "expected 1 through 7")
			}
		}
	case reflect.TypeFor[Attempt]():
		if n, ok := f["fallback_depth"].(json.Number); ok && n != "1" {
			return bad("fallback_depth", "expected null or 1")
		}
	case reflect.TypeFor[TierProbabilities]():
		var sum float64
		for _, k := range [...]string{"micro", "low", "medium", "high", "uncertain"} {
			p, _ := f[k].(json.Number).Float64()
			sum += p
		}
		if math.Abs(sum-1) > 1e-12 {
			return invalid(path, "tier probabilities must sum to 1 within 1e-12")
		}
	case reflect.TypeFor[Catalog]():
		return checkCatalog(f, path)
	case reflect.TypeFor[CatalogModel]():
		if f["billing"] == string(BillingPlan) && f["account"] == nil {
			return bad("account", "required for billing: plan")
		}
		if len(f["efforts"].(map[string]any)) == 0 {
			return bad("efforts", "expected at least one effort")
		}
	case reflect.TypeFor[CatalogActivityRoute]():
		if len(f) == 0 {
			return invalid(path, "activity route needs a model or effort")
		}
	case reflect.TypeFor[ScopeSnapshot]():
		if n, ok := f["effort_turn"].(json.Number); ok {
			if before, _ := n.Int64(); before < 1 {
				return bad("effort_turn", "expected a positive ordinal")
			}
		}
		if changes, ok := f["effort_changes"].([]any); ok && len(changes) > MaxEffortMessages {
			return bad("effort_changes", "at most 256 entries")
		}
		for _, key := range [...]string{"pend", "cache", "output"} {
			if items, ok := f[key].(map[string]any); ok && len(items) > 4 {
				return bad(key, "at most four entries")
			}
		}
		if items, ok := f["pend"].(map[string]any); ok {
			for key := range items {
				if !uuid7(key) {
					return bad("pend", "entry keys must be UUIDv7")
				}
			}
		}
		if items, ok := f["prov"].([]any); ok && len(items) > 32 {
			return bad("prov", "at most 32 entries")
		}
	case reflect.TypeFor[Rate]():
		if (f["t"] == nil) == (f["obs"] == nil) {
			return bad("obs", "set only for a review (t is null)")
		}
	case reflect.TypeFor[Vote]():
		previous, _ := strconv.ParseUint(string(f["reset_n"].(json.Number)), 10, 64)
		for i, entry := range f["l"].([]any) {
			tuple := entry.([]any)
			seq, _ := strconv.ParseUint(string(tuple[1].(json.Number)), 10, 64)
			cap, _ := strconv.ParseUint(string(tuple[2].(json.Number)), 10, 64)
			p := index(member(path, "l"), i)
			if seq <= previous {
				return invalid(index(p, 1), "vote sequence must increase after reset_n")
			}
			if uint64(i)+1 > cap {
				return invalid(index(p, 2), "vote list must already be folded to each entry's cap")
			}
			previous = seq
		}
	case reflect.TypeFor[Lineage]():
		if turn, ok := f["turn"]; ok && turn != "new_ask" && turn != "continuation" && turn != "none" {
			return bad("turn", "invalid original turn classification")
		}
		if recover, ok := f["recover"]; ok && recover != true {
			return bad("recover", "must be true or absent")
		}
	case reflect.TypeFor[HistoryOrigin]():
		if unknown, ok := f["unknown"]; ok && unknown != true {
			return bad("unknown", "must be true or absent")
		}
	case reflect.TypeFor[Pending]():
		if f["auto_shadow"] == true && f["auto_recovery"] == true {
			return bad("auto_recovery", "live recovery cannot be shadow")
		}
		for _, key := range [...]string{"pt", "effort_beta", "auto_shadow", "auto_recovery"} {
			if flag, ok := f[key]; ok && flag != true {
				return bad(key, "must be true or absent")
			}
		}
		if n, ok := f["effort_turn_before"].(json.Number); ok {
			if ordinal, _ := n.Int64(); ordinal < 0 {
				return bad("effort_turn_before", "must be nonnegative")
			}
		}
		rating, hasRating := f["r"].(map[string]any)
		vote, hasVote := f["v"].(map[string]any)
		if hasRating && hasVote {
			for _, key := range [...]string{"n", "k"} {
				if vote[key] != rating[key] {
					return bad("v."+key, "must match pending rating r."+key)
				}
			}
		}
	case reflect.TypeFor[AutoHorizon]():
		phase, active := f["active"].(string)
		samples := f["samples"].(map[string]any)
		if phase == string(PhaseUncertain) || active != (f["count"].(json.Number) != "0") {
			return bad("active", "expected a specific phase iff count is positive")
		}
		if !active && len(samples) == 0 {
			return bad("samples", "omit horizon without history")
		}
		for phase, raw := range samples {
			counts := raw.([]any)
			if phase == string(PhaseUncertain) || len(counts) == 0 || len(counts) > MaxPhaseSamples {
				return bad("samples", "expected one to five counts per specific phase")
			}
			for _, n := range counts {
				if n.(json.Number) == "0" {
					return bad("samples", "expected positive counts")
				}
			}
		}
	case reflect.TypeFor[AutoState]():
		if len(f) == 1 {
			return nil
		}
		for i := range t.NumField() {
			key, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
			if _, ok := f[key]; !ok && key != "horizon" {
				return bad(key, "required for full Auto state")
			}
		}
	case reflect.TypeFor[AutoPending]():
		if _, ok := f["tmp"]; ok {
			return variant(f, path, "tmp")
		}
		if len(f) == 0 {
			return invalid(path, "empty Auto pending entry")
		}
		group := [...]string{"n", "demand", "headroom", "demandCause"}
		for _, key := range group {
			if _, ok := f[key]; !ok {
				continue
			}
			for _, need := range group {
				if _, ok := f[need]; !ok {
					return bad(need, "required for a demand update")
				}
			}
			if f["headroom"] != false {
				return bad("headroom", "expected false for an ordinary update")
			}
			if f["demandCause"] != string(DemandClassifier) {
				return bad("demandCause", "expected classifier for an ordinary update")
			}
			break
		}
	}
	return nil
}

func checkCatalog(f map[string]any, path string) error {
	bad := func(key, message string) error { return invalid(member(path, key), message) }
	for _, key := range [...]string{"aliasDefaults", "models"} {
		fields := f[key].(map[string]any)
		if len(fields) == 0 {
			return bad(key, "expected at least one entry")
		}
		if key == "aliasDefaults" {
			for alias := range fields {
				if !catalogName(alias) {
					return bad(key, "keys must be non-empty names without whitespace")
				}
			}
		}
	}
	order := f["candidateOrder"].([]any)
	if len(order) == 0 {
		return bad("candidateOrder", "expected at least one model alias")
	}
	seen := make(map[string]bool, len(order))
	for i, entry := range order {
		name := entry.(string)
		if seen[name] {
			return invalid(index(member(path, "candidateOrder"), i), "duplicate model alias")
		}
		seen[name] = true
	}
	for _, tier := range [...]Tier{TierMicro, TierLow, TierMedium, TierHigh} {
		if _, ok := f["routes"].(map[string]any)[string(tier)]; !ok {
			return bad("routes."+string(tier), "required tier is missing")
		}
	}
	if !Tier(f["baselineTier"].(string)).IsRated() {
		return bad("baselineTier", "expected a rated tier")
	}
	if adaptive, ok := f["policy"].(map[string]any)["adaptiveEconomics"]; ok {
		if _, valid := adaptive.(bool); !valid {
			return bad("policy.adaptiveEconomics", "expected boolean")
		}
	}
	if pivot, ok := f["policy"].(map[string]any)["upgradePivotUsd"]; ok {
		n, numeric := pivot.(json.Number)
		value, _ := n.Float64()
		if !numeric || !(value > 0) {
			return bad("policy.upgradePivotUsd", "expected a positive number")
		}
	}
	return nil
}
