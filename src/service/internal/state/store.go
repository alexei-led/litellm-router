package state

import (
	"context"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

// ErrUnavailable maps a failed scoped operation to §5.1's 503 unavailable.
var ErrUnavailable = contract.ErrUnavailable

// Record uses the same field payloads as §7.2 and the shared snapshots.
type Record = contract.ScopeSnapshot

// DecodeRecord validates a stored scope snapshot before a transition reads it.
func DecodeRecord(data []byte) (Record, error) { return contract.Decode[Record](data) }

// Store atomically applies the scope transitions §7.3 describes. A read or
// no-op does not refresh expiry. The caller supplies positive scope and pending
// TTLs from the catalog and an attempt ID unique to the route call.
type Store interface {
	Begin(ctx context.Context, scope [32]byte, in BeginInput) (BeginResult, error)
	Commit(ctx context.Context, scope [32]byte, in CommitInput) (CommitResult, error)
	Rate(ctx context.Context, scope [32]byte, in RateInput) (RateResult, error)
	Settle(ctx context.Context, scope [32]byte, in SettleInput) (SettleResult, error)
	Read(ctx context.Context, scope [32]byte) (Record, bool, error)
	Claim(ctx context.Context, key string, ttl time.Duration) (bool, error)
	SetHold(ctx context.Context, key string, ttl time.Duration) error
	Holds(ctx context.Context, keys []string) (map[string]time.Duration, error)
}

// BeginInput contains turn facts and catalog settings, not the projection.
type BeginInput struct {
	AttemptID           string
	Lineage             contract.Lineage
	PrefixHash          func(count int) (string, bool) // Pure; called with the stored message count.
	NewAsk              bool
	Continuation        bool
	HasAssistant        bool
	Child               bool // An absent record for a child is a spawn.
	Engine              contract.RolloutEngine
	RepeatedFailure     *contract.FailureSeen
	ReviewEveryRequests uint64
	ConflictRetry       bool
	ConflictPending     map[string]contract.Pending // Pending snapshot from the Begin whose Commit conflicted.
	LateAskRetry        bool                        // Conflict retry for a new ask whose classifier wait expired.
	Shadow              bool                        // A conflict stages the alias default instead of the policy route.
	TablePin            bool
	TableKeyword        bool
	RunCompatible       func(contract.DomainRun, contract.Pending) bool                // Pure; checks a pin or alias against the open loop.
	PinnedFallback      func(Record, contract.Pending, bool) *contract.PendingFallback // Pure; resolves a rebuilt route's fallback using the effective new-ask flag.
	AliasDefault        contract.Pending                                               // Route fields only; used when no pin is available.
	LeaseTTL            time.Duration
	PendingTTL          time.Duration
	ScopeTTL            time.Duration
	Auto                AutoBeginInput // Used only by the serving Auto engine.
}

// AutoBeginInput carries override facts and a pure check of a saved temporary
// route against this request's domain and eligibility gates.
type AutoBeginInput struct {
	AdaptiveEconomics bool
	ExplicitTierPin   *contract.Tier
	Keyword           bool
	TemporaryEligible func(Record, contract.Pending) bool
	ToolActivity      func(Record) contract.Activity // Pure; aggregates since the turn or last applied review.
}

type BeginMode string

const (
	ModeDecide BeginMode = "decide"
	ModePinned BeginMode = "pinned"
)

// BeginResult is the post-begin snapshot and the selected decision point. A
// pinned begin normally supplies Pending. A decide begin or a pinned
// opening-recovery conflict needs a Commit with Ver before it can settle.
type BeginResult struct {
	CountDwell      bool   // A distinct pinned Auto request can count its final eligible pair.
	PriorAttemptSeq uint64 // Live sequence for this attempt before a conflict retry restages it.
	Record          Record
	Ver             uint64
	Seq             uint64
	Mode            BeginMode
	Reason          contract.Reason
	AcquiredLease   bool
	RetainedLateAsk bool // This retry still owns a live lease retained after conflict.
	NewAsk          bool // Effective turn, including spawn, reset and engine switch.
	Retry           bool
	ReusedPending   bool // Copied a pending reply, not rebuilt from a settled pin.
	Pending         *contract.Pending
	OpeningRecovery bool                // The alias-default route is constrained to the opening repair.
	PrevRun         *contract.DomainRun // Open-loop anchor before this begin stages a route.
	ProvisionalPin  *contract.Pin       // Reply-only pin from the preceding unsettled route.
	LateRating      *contract.Rate      // Decision view; Auto review phase is omitted if its snapshot differs.
}

// Escalation records a policy evaluation of a fresh repeat. For a consumed
// escalation, Hold is the inclusive endpoint resolved by policy. The table
// engine passes a nil index even when the turn exposes an occurrence index.
type Escalation struct {
	Failure  contract.FailureSeen
	Consumed bool
	Hold     uint64
}

// CommitInput stages the resolved route (including any fallback tier), rating
// and eligible vote. The store fills the pending sequence, count and expiry.
// Point is the reason returned by a decide Begin, not the final reply reason.
// SuppressPolicy is for table keyword, tier-pin or held-model overrides: they
// count new asks but do not vote or consume an escalation. A stand-in may
// still provide an unconsumed escalation to mark it seen.
type CommitInput struct {
	CountDwell          bool // Count the final pair on a version-matched pinned restage.
	DwellOnly           bool // Write selection history without restaging the route, effort or run.
	CountAsk            bool // Record an eligible pinned Auto ask, even if its checkpoint already exists.
	Restage             bool // Update the staged route, count its selection, or both.
	AttemptID           string
	Ver                 uint64
	Point               contract.Reason
	Pending             contract.Pending
	EffortChange        *contract.EffortChange
	EffortTurn          *int
	KeepLease           bool
	KeepLeaseOnConflict bool // Only a late new ask with an ordinary settleable retry.
	SuppressPolicy      bool
	Escalation          *Escalation
	PendingTTL          time.Duration
	ScopeTTL            time.Duration
	Auto                *AutoCommitInput // Supply for non-recovery Auto policy decisions, not pinned restages.
}

// AutoCommitInput supplies the policy facts state cannot obtain from the
// catalog. IncumbentCapability is for the automatic incumbent (or
// alias default), at its actual effort and applicable activity; nil is unknown.
// Pending.A carries any ordinary demand, acceptance and change proposal.
type AutoCommitInput struct {
	AdaptiveEconomics   bool
	Retry               bool // An exact retry can refit an override but cannot count dwell again.
	Shadow              bool // Shadow keeps override metadata but cannot settle a temporary pin.
	BaselineDemand      uint8
	IncumbentCapability *float64
	Advice              *AutoAdvice             // nil means no new advice, not uncertain advice.
	ToolActivity        contract.Activity       // For an unpinned continuing decision only.
	Temporary           *contract.AutoTemporary // Opening inputs; state supplies N and Pin.
	EscalationSelection AutoEscalationSelection
	EscalationHoldTurns uint64 // Base Auto policy, not a mode override.
}

// AutoAdvice is already accepted by policy. An empty Activity keeps the
// retained column but clears bounded execute.
type AutoAdvice struct {
	Activity contract.Activity
	Phase    contract.PhaseChoice
}

type AutoEscalationSelection string

const (
	AutoStronger  AutoEscalationSelection = "stronger"
	AutoExhausted AutoEscalationSelection = "escalation-exhausted"
)

type CommitResult struct {
	Conflict      bool
	RetainedLease bool
	Run           *contract.DomainRun
}

// RateInput supplies the completed advice and any eligible vote computed by
// policy. A nil Rating reports a failed call. Review advice has a nil T and
// the review snapshot count in Obs.
type RateInput struct {
	AttemptID string
	Rating    *contract.Rate
	Vote      *contract.VoteAdd
	ScopeTTL  time.Duration
}

type RateResult struct{ Stale bool }

// ServedRoute supplies the served model resolved by the caller. Provider and
// CacheIdentity come from the catalog and deployment, not the proposed route.
// Known indicates that the served model is known to the catalog.
type ServedRoute struct {
	Model, Domain, Provider, CacheIdentity string
	Own                                    *bool
	Known                                  bool
}

// SettleInput carries the normalized success evidence or the terminal kind.
// The effective effort and assistant ordinal come from the pending entry.
type SettleInput struct {
	AttemptID         string
	Kind              contract.OutcomeKind
	Served            *ServedRoute
	Usage             *contract.Usage
	OutputFingerprint *string
	ScopeTTL          time.Duration
}

type SettleResult struct{ Applied bool }
