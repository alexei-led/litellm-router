// Package policy selects and stages routing decisions.
//
// Auto handoff (contract §7.3)
//
// Before Begin, copy PrepareAutoBegin's ExplicitTierPin, Keyword,
// TemporaryEligible and ToolActivity directly into state.AutoBeginInput.
// ObservationStart is the first projected message after the ask or last
// applied review. DefaultEffort is the alias default's effective neutral
// effort, when known; an absent or unsupported effort is not inferred.
//
// After Begin, use its record and reason. For an exact lineage retry or conflict
// reuse, pass its Pending as Auto.Reused to preserve the
// exact route, fallback and pending Auto payload. An unchanged alias-default
// passthrough remains unpatched. On ordinary pinned calls,
// ContinueRoute rechecks the pin without updating Auto demand. A tmp_refit is a ChooseRoute
// call, not a pinned reuse. On late_rating the decision reads the stored Rate
// and keeps its phase only when the request matches the review snapshot (or no cursor was recorded).
//
// For a version-matched Auto commit, flow maps the fields as follows:
//
//   - Auto.BaselineDemand and Auto.IncumbentCapability -> same-named inputs.
//   - Auto.Advice -> AutoCommitInput.Advice (Activity and Phase as-is).
//   - Auto.ToolActivity and Auto.Temporary -> same-named inputs.
//   - Auto.EscalationSelection and Auto.EscalationHoldTurns -> same-named inputs.
//   - Auto.Pending -> Pending.A; the store stamps change epochs, opening tags,
//     and newly proposed escalation sequences.
//   - Decision.Vote -> Pending.V; Escalation carries its occurrence index and
//     inclusive hold endpoint. Pass Begin's reason as CommitInput.Point,
//     not the chosen wire reason. No Auto payload is supplied for Table.
//
// Policy produces proposals only. Commit acknowledges eligible live Auto
// selections and consumes escalations. Settle reconciles served routes,
// records observations and applies shadow demand on alias success.
package policy
