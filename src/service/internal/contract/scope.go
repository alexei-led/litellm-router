package contract

import "encoding/json"

// ScopeSnapshot may omit any top-level field. Each value also encodes on
// its own for the Redis hash in §7.2.
type ScopeSnapshot struct {
	Ver           *uint64                      `json:"ver,omitzero"`
	N             *uint64                      `json:"n,omitzero"`
	RD            *uint8                       `json:"rd,omitzero" wire:"bit"`
	Lin           *Lineage                     `json:"lin,omitzero"`
	Pin           *Pin                         `json:"pin,omitzero"`
	Run           *DomainRun                   `json:"run,omitzero"`
	Pend          map[string]Pending           `json:"pend,omitzero"`
	Lease         *Lease                       `json:"lease,omitzero"`
	Rate          *Rate                        `json:"rate,omitzero"`
	Vote          *Vote                        `json:"vote,omitzero"`
	Auto          *AutoState                   `json:"auto,omitzero"`
	Goal          *Goal                        `json:"goal,omitzero"`
	Prov          []Provenance                 `json:"prov,omitzero"`
	Cache         map[string]CacheObservation  `json:"cache,omitzero"`
	Output        map[string]OutputObservation `json:"output,omitzero"`
	Fail          *Failure                     `json:"fail,omitzero"`
	EffortTurn    int                          `json:"effort_turn,omitzero"`
	EffortChanges []EffortChange               `json:"effort_changes,omitzero"`
}

// EffortChange records a staged control independently of a terminal stream event.
type EffortChange struct {
	Message EffortMessage `json:"message"`
	Attempt string        `json:"attempt" wire:"uuid7"`
	Anchor  string        `json:"anchor" wire:"sha256"`
}

type Lineage struct {
	C       uint64         `json:"c"`
	H       string         `json:"h" wire:"sha256"`
	NA      bool           `json:"na,omitzero"` // Begin promoted this lineage to a new ask.
	Turn    string         `json:"turn,omitzero"`
	Recover bool           `json:"recover,omitzero"`
	Origin  *HistoryOrigin `json:"origin,omitzero"`
}

// SamePrefix compares transcript identity without the effective-turn marker.
func (l Lineage) SamePrefix(other Lineage) bool { return l.C == other.C && l.H == other.H }

// HistoryOrigin records the pre-staging evidence for a new ask's move gate.
type HistoryOrigin struct {
	P       string `json:"p"`
	Own     *bool  `json:"own" wire:"null"`
	Unknown bool   `json:"unknown,omitzero"`
}

// SameTurn rejects reuse if the request's original turn changed at the same
// prefix. Old records have no turn marker and cannot supply this evidence.
func (l Lineage) SameTurn(other Lineage) bool {
	return l.SamePrefix(other) && l.Turn == other.Turn
}

// StateEffort is empty when a thinking-off repair served no catalog effort.
type StateEffort string

func (e StateEffort) MarshalJSON() ([]byte, error) {
	if e == "" {
		return []byte("null"), nil
	}
	return json.Marshal(string(e))
}

// Proposal fences an unconfirmed Auto pin by selection and change sequence.
type Proposal struct {
	N  uint64 `json:"n"`
	CE uint64 `json:"ce"`
}

type Pin struct {
	M        string      `json:"m"`
	E        StateEffort `json:"e" wire:"null"`
	D        string      `json:"d"`
	Seq      uint64      `json:"seq"`
	Tier     *Tier       `json:"tier" wire:"null,rated-tier"`
	P        string      `json:"p,omitzero"`
	Own      *bool       `json:"own,omitzero"`
	Proposal *Proposal   `json:"proposal,omitzero"`
}

// DomainRun records the first assistant ordinal and last staged route in
// an uninterrupted run on one provider and signature domain.
type DomainRun struct {
	D   string      `json:"d"`
	O   uint64      `json:"o"`
	M   string      `json:"m"`
	E   StateEffort `json:"e" wire:"null"`
	P   string      `json:"p,omitzero"`
	Own *bool       `json:"own,omitzero"`
	Seq uint64      `json:"seq,omitzero"`
}

type Pending struct {
	AutoRecovery     bool             `json:"auto_recovery,omitzero"`
	AutoShadow       bool             `json:"auto_shadow,omitzero"`
	PT               bool             `json:"pt,omitzero"`
	M                string           `json:"m"`
	E                StateEffort      `json:"e" wire:"null"`
	D                string           `json:"d"`
	Seq              uint64           `json:"seq"`
	Exp              uint64           `json:"exp"`
	C                uint64           `json:"c"`
	Tier             *Tier            `json:"tier" wire:"null,rated-tier"`
	FB               *PendingFallback `json:"fb,omitzero"`
	R                *Rate            `json:"r,omitzero"`
	V                *VoteAdd         `json:"v,omitzero"`
	A                *AutoPending     `json:"a,omitzero"`
	P                string           `json:"p,omitzero"`
	Own              *bool            `json:"own,omitzero"`
	EffortTurnBefore *int             `json:"effort_turn_before,omitzero"`
	EffortBeta       bool             `json:"effort_beta,omitzero"`
}

// Unsettled reports whether this pending route still awaits confirmation.
// A proposal at the same sequence is not a served pin. Sequence zero is rating-only.
func (v Pending) Unsettled(pin *Pin) bool {
	return v.Seq != 0 && (pin == nil || v.Seq > pin.Seq || pin.Proposal != nil && v.Seq == pin.Proposal.N)
}

// ProvisionalPin preserves the proposal fence only for the same automatic route.
func (v Pending) ProvisionalPin(pin *Pin) *Pin {
	next := &Pin{M: v.M, E: v.E, D: v.D, P: v.P, Own: v.Own, Seq: v.Seq, Tier: v.Tier}
	if pin != nil && v.M == pin.M && v.E == pin.E && v.D == pin.D && v.P == pin.P {
		next.Proposal = pin.Proposal
	}
	return next
}

// SameRoute compares serving fields, not attempt metadata or staged changes.
func (v Pending) SameRoute(q Pending) bool {
	tier := func(t *Tier) Tier {
		if t == nil {
			return ""
		}
		return *t
	}
	fallback := func(f *PendingFallback) PendingFallback {
		if f == nil {
			return PendingFallback{}
		}
		return *f
	}
	a, b := fallback(v.FB), fallback(q.FB)
	own := func(p, q *bool) bool { return p == q || p != nil && q != nil && *p == *q }
	return v.EffortBeta == q.EffortBeta && v.PT == q.PT && v.M == q.M && v.E == q.E && v.D == q.D && v.P == q.P && own(v.Own, q.Own) && tier(v.Tier) == tier(q.Tier) &&
		a.M == b.M && a.E == b.E && a.P == b.P && own(a.Own, b.Own) && tier(a.Tier) == tier(b.Tier)
}

type PendingFallback struct {
	M    string      `json:"m"`
	E    StateEffort `json:"e" wire:"null"`
	Tier *Tier       `json:"tier" wire:"null,rated-tier"`
	P    string      `json:"p,omitzero"`
	Own  *bool       `json:"own,omitzero"`
}

type Lease struct {
	A   string `json:"a" wire:"uuid7"`
	Exp uint64 `json:"exp"`
	OK  *uint8 `json:"ok,omitzero" wire:"one"`
}

type Rate struct {
	N     uint64            `json:"n"`
	Tier  Tier              `json:"tier"`
	Act   Activity          `json:"act"`
	Conf  Probability       `json:"conf"`
	P     TierProbabilities `json:"p"`
	Cont  *Probability      `json:"cont" wire:"null"`
	Phase *Phase            `json:"phase" wire:"null"`
	Obs   *uint64           `json:"obs" wire:"null"`
	At    uint64            `json:"at"`
	Due   Due               `json:"due,omitzero"`
	T     *uint64           `json:"t" wire:"null"`
	K     uint64            `json:"k" wire:"positive"`
}

// Due is false for absence. A present value is always true.
type Due bool

func (d *Due) UnmarshalJSON(data []byte) error {
	if string(data) != "true" {
		return invalid("due", "must be true when present")
	}
	*d = true
	return nil
}

type Vote struct {
	L      []VoteEntry `json:"l"`
	ResetN uint64      `json:"reset_n"`
	T      uint64      `json:"t"`
	M      uint8       `json:"m" wire:"bit"`
	Dwell  uint64      `json:"dwell"`
	Route  *VoteRoute  `json:"route" wire:"null"`
	From   uint64      `json:"from"`
}

type VoteAdd struct {
	N   uint64 `json:"n"`
	Add Tier   `json:"add" wire:"rated-tier"`
	K   uint64 `json:"k" wire:"positive"`
}

type Goal struct {
	O uint64 `json:"o"`
	H string `json:"h" wire:"sha256"`
}

// OutputIdentity identifies a served provider, group and effort without cache scope.
func OutputIdentity(provider, group, effort string) string {
	key, _ := json.Marshal([3]string{provider, group, effort})
	return string(key)
}

type OutputObservation struct {
	At  uint64 `json:"at"`
	Out uint64 `json:"out"`
}

type CacheObservation struct {
	At    uint64 `json:"at"`
	Reads uint64 `json:"reads"`
	In    uint64 `json:"in"`
	Out   uint64 `json:"out"`
}

type Failure struct {
	Sig   string       `json:"sig" wire:"failure-sig"`
	Count uint64       `json:"count"`
	Esc   *string      `json:"esc" wire:"null,failure-sig"`
	Idx   *uint64      `json:"idx" wire:"null"`
	Seen  *FailureSeen `json:"seen" wire:"null"`
	Hold  uint64       `json:"hold"`
}

// AutoState is the complete policy record, or a partial engine marker with
// nil Demand until a policy decision. A lease or a pinned route can stage it;
// a lineage reset keeps only Act.
type AutoState struct {
	Demand       *uint8                       `json:"demand,omitzero" wire:"rank"`
	Headroom     *bool                        `json:"headroom,omitzero"`
	DemandCause  *DemandCause                 `json:"demandCause,omitzero"`
	RoutedDemand *float64                     `json:"routedDemand,omitzero" wire:"half-rank"`
	Seq          *uint64                      `json:"seq,omitzero"`
	Mode         Nullable[Mode]               `json:"mode,omitzero"`
	Cat          Nullable[string]             `json:"cat,omitzero" wire:"sha256"`
	CC           Nullable[ChangeCause]        `json:"cc,omitzero"`
	CE           Nullable[AutoChangeEvidence] `json:"ce,omitzero"`
	Act          *string                      `json:"act" wire:"null"`
	BE           *bool                        `json:"be,omitzero"`
	FB           Nullable[uint64]             `json:"fb,omitzero"`
	EP           Nullable[uint64]             `json:"ep,omitzero"`
	Obs          *uint64                      `json:"obs,omitzero"`
	Tmp          Nullable[AutoTemporary]      `json:"tmp,omitzero"`
	Horizon      *AutoHorizon                 `json:"horizon,omitzero"`
}

const MaxPhaseSamples = 5

// AutoHorizon counts demand in the open window separately from completed samples.
type AutoHorizon struct {
	Active  PhaseChoice              `json:"active,omitzero"`
	Count   uint32                   `json:"count"`
	Samples map[PhaseChoice][]uint32 `json:"samples"`
}

type AutoChangeEvidence struct {
	N    uint64 `json:"n"`
	Mode Mode   `json:"mode"`
	Cat  string `json:"cat" wire:"sha256"`
}

type AutoTemporary struct {
	N        uint64        `json:"n"`
	Tier     Tier          `json:"tier" wire:"rated-tier"`
	KW       *string       `json:"kw" wire:"null"`
	Discount float64       `json:"discount" wire:"discount"`
	Pin      *TemporaryPin `json:"pin" wire:"null"`
}

type TemporaryPin struct {
	M   string      `json:"m"`
	E   StateEffort `json:"e" wire:"null"`
	D   string      `json:"d"`
	Seq uint64      `json:"seq"`
	P   string      `json:"p,omitzero"`
	Own *bool       `json:"own,omitzero"`
}

// AutoPending stages an automatic decision or marks a temporary pin attempt.
type AutoPending struct {
	N           *uint64            `json:"n,omitzero"`
	Demand      *uint8             `json:"demand,omitzero" wire:"rank"`
	Headroom    *bool              `json:"headroom,omitzero"`
	DemandCause *DemandCause       `json:"demandCause,omitzero"`
	Accept      *float64           `json:"accept,omitzero" wire:"half-rank"`
	Change      *AutoPendingChange `json:"change,omitzero"`
	FB          *uint64            `json:"fb,omitzero"`
	Esc         *uint64            `json:"esc,omitzero"`
	Tmp         *uint64            `json:"tmp,omitzero"`
}

type AutoPendingChange struct {
	CE   uint64       `json:"ce"`
	Mode Mode         `json:"mode"`
	Cat  string       `json:"cat" wire:"sha256"`
	CC   *ChangeCause `json:"cc" wire:"null"`
}

type VoteEntry struct {
	Tier Tier
	N, K uint64
}

func (v VoteEntry) MarshalJSON() ([]byte, error) { return json.Marshal([3]any{v.Tier, v.N, v.K}) }
func (v *VoteEntry) UnmarshalJSON(data []byte) error {
	var next VoteEntry
	if err := unmarshalTuple(data, &next.Tier, &next.N, &next.K); err != nil {
		return err
	}
	if !next.Tier.IsRated() {
		return invalid("[0]", "expected a rated tier")
	}
	if next.K == 0 {
		return invalid("[2]", "expected a positive cap")
	}
	*v = next
	return nil
}

type VoteRoute struct{ Model, Effort string }

func (v VoteRoute) MarshalJSON() ([]byte, error) { return json.Marshal([2]string{v.Model, v.Effort}) }
func (v *VoteRoute) UnmarshalJSON(data []byte) error {
	var next VoteRoute
	if err := unmarshalTuple(data, &next.Model, &next.Effort); err != nil {
		return err
	}
	*v = next
	return nil
}

type Provenance struct {
	Ordinal                       uint64
	Provider, Domain, Fingerprint string
}

func (v Provenance) MarshalJSON() ([]byte, error) {
	return json.Marshal([4]any{v.Ordinal, v.Provider, v.Domain, v.Fingerprint})
}
func (v *Provenance) UnmarshalJSON(data []byte) error {
	var next Provenance
	if err := unmarshalTuple(data, &next.Ordinal, &next.Provider, &next.Domain, &next.Fingerprint); err != nil {
		return err
	}
	if !lowerHex(next.Fingerprint, 64, 64) {
		return invalid("[3]", "expected a SHA-256 digest")
	}
	*v = next
	return nil
}

type FailureSeen struct {
	Signature string
	Index     *uint64
}

func (v FailureSeen) MarshalJSON() ([]byte, error) { return json.Marshal([2]any{v.Signature, v.Index}) }
func (v *FailureSeen) UnmarshalJSON(data []byte) error {
	var next FailureSeen
	if err := unmarshalTuple(data, &next.Signature, &next.Index); err != nil {
		return err
	}
	if !lowerHex(next.Signature, 1, 16) {
		return invalid("[0]", "expected a failure signature")
	}
	*v = next
	return nil
}
