// Package records defines the decision, outcome and attempt records that flow
// writes to a sink (plan row 1.8), the sinks, and the background writer.
//
// # No prompt text
//
// A record has no free-form text field. Every string field is a closed enum or
// an identifier with a checked shape (the named types below); the constructors
// reject anything else, so prompt text cannot reach a sink. The rule is
// enforced by reflection over every record type in record_test.go.
//
// # Sinks
//
// Sink is the port (AD-48). Memory and JSONL are the v1 sinks; opening and
// rotating files belongs to cmd/router. Writer owns one goroutine and keeps
// the request path off the sink: Enqueue never blocks and counts a dropped
// record when its queue is full.
package records

import (
	"encoding/json"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

// recordType is the JSONL line discriminator.
type recordType string

const (
	recordDecision recordType = "decision"
	recordOutcome  recordType = "outcome"
	recordAttempt  recordType = "attempt"
)

// Record is an immutable decision, outcome or attempt. Its zero value is
// invalid; only the constructors can populate it.
type Record struct {
	decision *Decision
	outcome  *Outcome
	attempt  *Attempt
}

func (r Record) valid() bool {
	return r.decision != nil || r.outcome != nil || r.attempt != nil
}

type header struct {
	Type recordType `json:"type"`
	V    int        `json:"v"`
}

const schemaVersion = 1

func (r Record) MarshalJSON() ([]byte, error) {
	switch {
	case r.decision != nil:
		return json.Marshal(struct {
			header
			*Decision
		}{header{recordDecision, schemaVersion}, r.decision})
	case r.outcome != nil:
		return json.Marshal(struct {
			header
			*Outcome
		}{header{recordOutcome, schemaVersion}, r.outcome})
	case r.attempt != nil:
		return json.Marshal(struct {
			header
			*Attempt
		}{header{recordAttempt, schemaVersion}, r.attempt})
	default:
		return nil, invalid("record", "expected a constructed record")
	}
}

// Identifiers are bounded by the constructors. Tenant, Alias, ModelGroup,
// ModelID and CallID accept 1–128 ASCII letters, digits or . _ : @ / - +.
type (
	// Tenant is the tenant id (contract §3). It is in every record.
	Tenant string
	// Alias is a catalog alias, for example router/auto (contract §8).
	Alias string
	// ModelGroup is the LiteLLM model group of a served deployment (contract §5.2).
	ModelGroup string
	// ModelID is the LiteLLM deployment id of a served deployment (contract §5.2).
	ModelID string
	// CallID is the optional litellm_call_id correlation id (contract §5.1).
	CallID string
	// ScopeHash is the lowercase hex SHA-256 scope key (contract §3).
	ScopeHash string
	// FingerprintHash is a lowercase hex SHA-256 output fingerprint (contract §7.4).
	FingerprintHash string
	// DecisionID is the UUIDv7 decision id (contract §5.1).
	DecisionID string
	// AttemptID is the UUIDv7 attempt id (contract §5.1).
	AttemptID string
)

// Point is the turn point of contract §6. contract has no Point enum yet; the
// values are the row names of §6 in snake case.
type Point string

const (
	PointNewAsk       Point = "new_ask"
	PointContinuation Point = "continuation"
	PointSpawn        Point = "spawn"
	PointReview       Point = "review"
	PointEscalation   Point = "escalation"
)

// IsValid reports whether p is a contract §6 point.
func (p Point) IsValid() bool {
	switch p {
	case PointNewAsk, PointContinuation, PointSpawn, PointReview, PointEscalation:
		return true
	}
	return false
}

// ClassifierOutcome is the result of the classifier call behind a decision.
type ClassifierOutcome string

const (
	ClassifierOK          ClassifierOutcome = "ok"
	ClassifierDeadline    ClassifierOutcome = "deadline"
	ClassifierError       ClassifierOutcome = "error"
	ClassifierTimeout     ClassifierOutcome = "timeout"
	ClassifierInvalid     ClassifierOutcome = "invalid"
	ClassifierBreakerOpen ClassifierOutcome = "breaker_open"
	ClassifierInactive    ClassifierOutcome = "inactive"
)

// IsValid reports whether o is a known classifier call outcome.
func (o ClassifierOutcome) IsValid() bool {
	switch o {
	case ClassifierOK, ClassifierDeadline, ClassifierError, ClassifierTimeout,
		ClassifierInvalid, ClassifierBreakerOpen, ClassifierInactive:
		return true
	}
	return false
}

// ErrorClass is the contract §5.2 error class. contract has no enum for it;
// NewOutcome and NewAttempt map every unrecognized value to ErrorOther.
type ErrorClass string

const (
	ErrorOverload         ErrorClass = "overload"
	ErrorRateLimit        ErrorClass = "rate_limit"
	ErrorServer           ErrorClass = "server"
	ErrorNotFound         ErrorClass = "not_found"
	ErrorAuthentication   ErrorClass = "authentication"
	ErrorPermissionDenied ErrorClass = "permission_denied"
	ErrorInvalidRequest   ErrorClass = "invalid_request"
	ErrorOther            ErrorClass = "other"
)

// IsValid reports whether c is one of the contract §5.2 error classes.
func (c ErrorClass) IsValid() bool {
	switch c {
	case ErrorOverload, ErrorRateLimit, ErrorServer, ErrorNotFound, ErrorAuthentication,
		ErrorPermissionDenied, ErrorInvalidRequest, ErrorOther:
		return true
	}
	return false
}

// Route names a catalog alias and its neutral effort, if known. A recovered
// selection has no proven effort; it is recorded as null.
type Route struct {
	Alias  Alias                `json:"alias"`
	Effort contract.StateEffort `json:"effort"`
}

// Rating is the classifier advice behind a decision (contract §6): enums and
// numbers only, never the texts sent to the classifier.
type Rating struct {
	Tier         contract.Tier              `json:"tier"`
	Conf         contract.Probability       `json:"conf"`
	Act          contract.Activity          `json:"act"`
	P            contract.TierProbabilities `json:"p"`
	Continuation *contract.Probability      `json:"continuation"`
	Phase        *contract.Phase            `json:"phase"`
}

// CostArms is the two cost estimates of contract §10, in USD. An unknown
// price sets Unknown; the numbers are then not evidence of a cheaper arm.
type CostArms struct {
	StayUSD   float64 `json:"stay_usd"`
	MoveUSD   float64 `json:"move_usd"`
	Unknown   bool    `json:"cost_unknown"`
	Estimated bool    `json:"estimated,omitzero"`
}

// ClassifierCall records how the classifier call ended and how long it ran.
type ClassifierCall struct {
	LatencyMS int64             `json:"latency_ms"`
	Outcome   ClassifierOutcome `json:"outcome"`
}

// Decision is one routing decision. It never stores the raw session, the
// principal or any request text: ScopeHash identifies the scope instead.
type Decision struct {
	Tenant           Tenant                     `json:"tenant"`
	ScopeHash        ScopeHash                  `json:"scope_hash"`
	DecisionID       DecisionID                 `json:"decision_id"`
	AttemptID        AttemptID                  `json:"attempt_id"`
	CallID           *CallID                    `json:"call_id"`
	Point            Point                      `json:"point"`
	Rating           *Rating                    `json:"rating"`
	Engine           contract.RolloutEngine     `json:"engine"`
	Rollout          contract.RolloutState      `json:"rollout"`
	Table            *Route                     `json:"table"`
	Auto             *Route                     `json:"auto"`
	Selected         *Route                     `json:"selected"`
	PT               bool                       `json:"pt,omitzero"`
	PrimaryReason    contract.Reason            `json:"primary_reason"`
	SecondaryReasons map[contract.Reason]uint32 `json:"secondary_reasons"`
	Cost             CostArms                   `json:"cost"`
	Classifier       *ClassifierCall            `json:"classifier"`
	TimeMS           int64                      `json:"time_ms"`
}

// Served is the deployment that served a request (contract §5.2).
type Served struct {
	ModelGroup ModelGroup `json:"model_group"`
	ModelID    ModelID    `json:"model_id"`
}

// Outcome is the terminal event for one attempt (contract §5.2).
type Outcome struct {
	Tenant            Tenant               `json:"tenant"`
	DecisionID        DecisionID           `json:"decision_id"`
	AttemptID         AttemptID            `json:"attempt_id"`
	Kind              contract.OutcomeKind `json:"kind"`
	Served            *Served              `json:"served"`
	Status            *int64               `json:"status"`
	ErrorClass        *ErrorClass          `json:"error_class"`
	Usage             *contract.Usage      `json:"usage"`
	TTFTMS            *int64               `json:"ttft_ms"`
	OutputFingerprint *FingerprintHash     `json:"output_fingerprint"`
	RejectCheck       *int                 `json:"reject_check"`
	Duplicate         bool                 `json:"duplicate"`
}

// Attempt is one failed deployment attempt (contract §5.2).
type Attempt struct {
	Tenant        Tenant      `json:"tenant"`
	DecisionID    DecisionID  `json:"decision_id"`
	AttemptID     AttemptID   `json:"attempt_id"`
	ModelGroup    ModelGroup  `json:"model_group"`
	ModelID       ModelID     `json:"model_id"`
	FallbackDepth *int        `json:"fallback_depth"`
	Status        *int64      `json:"status"`
	ErrorClass    *ErrorClass `json:"error_class"`
	Duplicate     bool        `json:"duplicate"`
}
