package records

import (
	"errors"
	"maps"
	"math"
	"strings"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

// ErrInvalidRecord is returned for an invalid record. Errors never echo input values.
var ErrInvalidRecord = errors.New("invalid record")

type ValidationError struct{ Field, Problem string }

func (e *ValidationError) Error() string { return e.Field + ": " + e.Problem }
func (e *ValidationError) Unwrap() error { return ErrInvalidRecord }

func invalid(field, problem string) error { return &ValidationError{Field: field, Problem: problem} }

const maxIdentifierBytes = 128

func identifier(field, s string) error {
	if len(s) == 0 || len(s) > maxIdentifierBytes || strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._:@/-+", r))
	}) {
		return invalid(field, "expected a 1–128 byte ASCII identifier")
	}
	return nil
}

func lowerHex(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') })
}

func validUUID7(s string) bool {
	return len(s) == 36 && s[8] == '-' && s[13] == '-' && s[14] == '7' && s[18] == '-' &&
		strings.ContainsRune("89aAbB", rune(s[19])) && s[23] == '-' &&
		lowerHex(strings.ToLower(s[:8]+s[9:13]+s[14:18]+s[19:23]+s[24:]))
}

func validateIDs(tenant Tenant, decision DecisionID, attempt AttemptID) error {
	if err := identifier("tenant", string(tenant)); err != nil {
		return err
	}
	if !validUUID7(string(decision)) {
		return invalid("decision_id", "expected UUIDv7")
	}
	if !validUUID7(string(attempt)) {
		return invalid("attempt_id", "expected UUIDv7")
	}
	return nil
}

// NewDecision validates and copies the decision. now supplies the record time;
// any TimeMS in d is ignored. Nil rating, proposals and classifier call mean
// that the corresponding observation is absent.
func NewDecision(d Decision, now func() time.Time) (Record, error) {
	if err := validateIDs(d.Tenant, d.DecisionID, d.AttemptID); err != nil {
		return Record{}, err
	}
	if len(d.ScopeHash) != 64 || !lowerHex(string(d.ScopeHash)) {
		return Record{}, invalid("scope_hash", "expected lowercase hex SHA-256")
	}
	if d.CallID != nil {
		if err := identifier("call_id", string(*d.CallID)); err != nil {
			return Record{}, err
		}
	}
	if !d.Point.IsValid() {
		return Record{}, invalid("point", "unknown turn point")
	}
	if d.Rating != nil {
		r := d.Rating
		advice := contract.ClassifierRating{
			Tier: r.Tier, Conf: r.Conf, Act: r.Act, P: r.P,
			Continuation: contract.Nullable[contract.Probability]{Present: true, Value: r.Continuation},
			Phase:        contract.Nullable[contract.Phase]{Present: true, Value: r.Phase},
		}
		if err := advice.Validate(); err != nil {
			return Record{}, invalid("rating", "invalid classifier advice")
		}
	}
	if !d.Engine.IsValid() {
		return Record{}, invalid("engine", "unknown engine")
	}
	if !d.Rollout.IsValid() {
		return Record{}, invalid("rollout", "unknown rollout state")
	}
	for _, proposal := range [...]struct {
		field string
		route *Route
	}{{"table", d.Table}, {"auto", d.Auto}, {"selected", d.Selected}} {
		if proposal.route == nil {
			continue
		}
		if err := identifier(proposal.field+".alias", string(proposal.route.Alias)); err != nil {
			return Record{}, err
		}
		if !(proposal.field == "selected" && proposal.route.Effort == "") && !contract.Effort(proposal.route.Effort).IsValid() {
			return Record{}, invalid(proposal.field+".effort", "unknown effort")
		}
	}
	if !d.PrimaryReason.IsValid() {
		return Record{}, invalid("primary_reason", "unknown reason")
	}
	for reason := range d.SecondaryReasons {
		if !reason.IsValid() {
			return Record{}, invalid("secondary_reasons", "unknown reason")
		}
	}
	if !validUSD(d.Cost.StayUSD) || !validUSD(d.Cost.MoveUSD) {
		return Record{}, invalid("cost", "expected finite nonnegative USD amounts")
	}
	if d.Classifier != nil {
		if !d.Classifier.Outcome.IsValid() {
			return Record{}, invalid("classifier.outcome", "unknown classifier outcome")
		}
		if d.Classifier.LatencyMS < 0 {
			return Record{}, invalid("classifier.latency_ms", "expected a nonnegative number")
		}
	}
	if now == nil {
		return Record{}, invalid("time_ms", "clock is required")
	}
	d.CallID = copyPtr(d.CallID)
	d.Table, d.Auto, d.Selected = copyPtr(d.Table), copyPtr(d.Auto), copyPtr(d.Selected)
	d.SecondaryReasons = maps.Clone(d.SecondaryReasons)
	d.Classifier = copyPtr(d.Classifier)
	if d.Rating != nil {
		rating := *d.Rating
		rating.Continuation, rating.Phase = copyPtr(rating.Continuation), copyPtr(rating.Phase)
		d.Rating = &rating
	}
	d.TimeMS = now().UnixMilli()
	return Record{decision: &d}, nil
}

func validUSD(v float64) bool { return v >= 0 && !math.IsInf(v, 1) }

// NewOutcome records the wire outcome without its receipt or API base. It
// retains only an already-hashed §7.4 fingerprint, never clipped output text.
func NewOutcome(tenant Tenant, decision DecisionID, attempt AttemptID, event contract.Outcome, duplicate bool) (Record, error) {
	if err := validateIDs(tenant, decision, attempt); err != nil {
		return Record{}, err
	}
	if !event.Kind.IsValid() {
		return Record{}, invalid("kind", "unknown outcome kind")
	}
	var served *Served
	if s := event.Served; s != nil {
		if err := identifier("served.model_group", s.ModelGroup); err != nil {
			return Record{}, err
		}
		if err := identifier("served.model_id", s.ModelID); err != nil {
			return Record{}, err
		}
		served = &Served{ModelGroup: ModelGroup(s.ModelGroup), ModelID: ModelID(s.ModelID)}
	}
	var fingerprint *FingerprintHash
	if event.OutputFingerprint != nil {
		s := *event.OutputFingerprint
		if len(s) != 64 || !lowerHex(s) {
			return Record{}, invalid("output_fingerprint", "expected lowercase hex SHA-256")
		}
		value := FingerprintHash(s)
		fingerprint = &value
	}
	if c := event.RejectCheck; c != nil && (*c < 1 || *c > 7) {
		return Record{}, invalid("reject_check", "expected 1 through 7")
	}
	return Record{outcome: &Outcome{
		Tenant: tenant, DecisionID: decision, AttemptID: attempt, Kind: event.Kind,
		Served: served, Status: copyPtr(event.Status), ErrorClass: errorClass(event.ErrorClass),
		Usage: copyPtr(event.Usage), TTFTMS: copyPtr(event.TTFTMS), OutputFingerprint: fingerprint,
		RejectCheck: copyPtr(event.RejectCheck), Duplicate: duplicate,
	}}, nil
}

// NewAttempt records a failed hop without its receipt. State, not records,
// determines whether the event is a duplicate.
func NewAttempt(tenant Tenant, decision DecisionID, attempt AttemptID, event contract.Attempt, duplicate bool) (Record, error) {
	if err := validateIDs(tenant, decision, attempt); err != nil {
		return Record{}, err
	}
	if err := identifier("model_group", event.ModelGroup); err != nil {
		return Record{}, err
	}
	if err := identifier("model_id", event.ModelID); err != nil {
		return Record{}, err
	}
	if d := event.FallbackDepth; d != nil && *d != 1 {
		return Record{}, invalid("fallback_depth", "expected null or 1")
	}
	return Record{attempt: &Attempt{
		Tenant: tenant, DecisionID: decision, AttemptID: attempt, ModelGroup: ModelGroup(event.ModelGroup),
		ModelID: ModelID(event.ModelID), FallbackDepth: copyPtr(event.FallbackDepth), Status: copyPtr(event.Status),
		ErrorClass: errorClass(event.ErrorClass), Duplicate: duplicate,
	}}, nil
}

func errorClass(raw *string) *ErrorClass {
	if raw == nil {
		return nil
	}
	class := ErrorClass(*raw)
	if !class.IsValid() {
		class = ErrorOther
	}
	return &class
}

func copyPtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
