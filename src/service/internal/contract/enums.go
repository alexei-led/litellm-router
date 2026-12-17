package contract

import "slices"

func enum[T comparable](v T, choices ...T) bool { return slices.Contains(choices, v) }

type Tier string

const (
	TierMicro     Tier = "micro"
	TierLow       Tier = "low"
	TierMedium    Tier = "medium"
	TierHigh      Tier = "high"
	TierUncertain Tier = "uncertain"
)

func (v Tier) IsRated() bool { return enum(v, TierMicro, TierLow, TierMedium, TierHigh) }
func (v Tier) IsValid() bool { return v.IsRated() || v == TierUncertain }

type Activity string

const (
	ActivityCode      Activity = "code"
	ActivityDebug     Activity = "debug"
	ActivityExplore   Activity = "explore"
	ActivityPlan      Activity = "plan"
	ActivityReview    Activity = "review"
	ActivityOps       Activity = "ops"
	ActivityDocs      Activity = "docs"
	ActivityUncertain Activity = "uncertain"
)

func (v Activity) IsColumn() bool {
	return enum(v, ActivityCode, ActivityDebug, ActivityExplore, ActivityPlan, ActivityReview, ActivityOps, ActivityDocs)
}
func (v Activity) IsValid() bool { return v.IsColumn() || v == ActivityUncertain }

type PhaseChoice string

const (
	PhaseProduce   PhaseChoice = "produce"
	PhaseReason    PhaseChoice = "reason"
	PhaseVerify    PhaseChoice = "verify"
	PhaseExecute   PhaseChoice = "execute"
	PhaseReport    PhaseChoice = "report"
	PhaseUncertain PhaseChoice = "uncertain"
)

func (v PhaseChoice) IsValid() bool {
	return enum(v, PhaseProduce, PhaseReason, PhaseVerify, PhaseExecute, PhaseReport, PhaseUncertain)
}

type Effort string

const (
	EffortNone   Effort = "none"
	EffortLow    Effort = "low"
	EffortMedium Effort = "medium"
	EffortHigh   Effort = "high"
	EffortXHigh  Effort = "xhigh"
	EffortMax    Effort = "max"
)

func (v Effort) IsValid() bool {
	return enum(v, EffortNone, EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax)
}

type Protocol string

const ProtocolAnthropicMessages Protocol = "anthropic-messages"

func (v Protocol) IsValid() bool { return v == ProtocolAnthropicMessages }

type OutcomeKind string

const (
	OutcomeSuccess       OutcomeKind = "success"
	OutcomeFailure       OutcomeKind = "failure"
	OutcomeApplyRejected OutcomeKind = "apply_rejected"
)

func (v OutcomeKind) IsValid() bool {
	return enum(v, OutcomeSuccess, OutcomeFailure, OutcomeApplyRejected)
}

type PatchOp string

const (
	PatchSet    PatchOp = "set"
	PatchRemove PatchOp = "remove"
)

func (v PatchOp) IsValid() bool { return enum(v, PatchSet, PatchRemove) }

type PatchPath string

const (
	PathThinking             PatchPath = "/thinking"
	PathThinkingType         PatchPath = "/thinking/type"
	PathThinkingBudgetTokens PatchPath = "/thinking/budget_tokens"
	PathOutputConfigEffort   PatchPath = "/output_config/effort"
)

func (v PatchPath) IsValid() bool {
	return enum(v, PathThinking, PathThinkingType, PathThinkingBudgetTokens, PathOutputConfigEffort)
}

type HistoryOp string

const (
	HistoryStripThinking HistoryOp = "strip_thinking"
	HistoryStripKeyword  HistoryOp = "strip_keyword"
)

func (v HistoryOp) IsValid() bool { return enum(v, HistoryStripThinking, HistoryStripKeyword) }

type Reason string

const (
	ReasonPinned                Reason = "pinned"
	ReasonNewAsk                Reason = "new_ask"
	ReasonReview                Reason = "review"
	ReasonLateRating            Reason = "late_rating"
	ReasonEscalation            Reason = "escalation"
	ReasonLeaseBusy             Reason = "lease_busy"
	ReasonConflictReused        Reason = "conflict_reused"
	ReasonLineageReset          Reason = "lineage_reset"
	ReasonNoScope               Reason = "no_scope"
	ReasonClassifierUnavailable Reason = "classifier_unavailable"
	ReasonCostUnknown           Reason = "cost_unknown"
	ReasonGateRejected          Reason = "gate_rejected"
	ReasonHold                  Reason = "hold"
	ReasonKeyword               Reason = "keyword"
	ReasonPinModel              Reason = "pin_model"
	ReasonTmpRefit              Reason = "tmp_refit"
	ReasonShadow                Reason = "shadow"
)

func (v Reason) IsValid() bool {
	return enum(v, ReasonPinned, ReasonNewAsk, ReasonReview, ReasonLateRating, ReasonEscalation,
		ReasonLeaseBusy, ReasonConflictReused, ReasonLineageReset, ReasonNoScope, ReasonClassifierUnavailable,
		ReasonCostUnknown, ReasonGateRejected, ReasonHold, ReasonKeyword, ReasonPinModel, ReasonTmpRefit, ReasonShadow)
}

type ErrorCode string

const (
	ErrorInvalidRequest  ErrorCode = "invalid_request"
	ErrorBadSignature    ErrorCode = "bad_signature"
	ErrorContractVersion ErrorCode = "contract_version"
	ErrorTooLarge        ErrorCode = "too_large"
	ErrorUnavailable     ErrorCode = "unavailable"
)

func (v ErrorCode) IsValid() bool {
	return enum(v, ErrorInvalidRequest, ErrorBadSignature, ErrorContractVersion, ErrorTooLarge, ErrorUnavailable)
}

type RolloutState string

const (
	RolloutOff    RolloutState = "off"
	RolloutShadow RolloutState = "shadow"
	RolloutLive   RolloutState = "live"
)

func (v RolloutState) IsValid() bool { return enum(v, RolloutOff, RolloutShadow, RolloutLive) }

type RolloutEngine string

const (
	RolloutTable RolloutEngine = "table"
	RolloutAuto  RolloutEngine = "auto"
)

func (v RolloutEngine) IsValid() bool { return enum(v, RolloutTable, RolloutAuto) }

type RoutingEngine string

const (
	RoutingTable  RoutingEngine = "table"
	RoutingAuto   RoutingEngine = "auto"
	RoutingShadow RoutingEngine = "shadow"
)

func (v RoutingEngine) IsValid() bool { return enum(v, RoutingTable, RoutingAuto, RoutingShadow) }

type Mode string

const (
	ModeCost     Mode = "cost"
	ModeBalanced Mode = "balanced"
	ModeQuality  Mode = "quality"
)

func (v Mode) IsValid() bool { return enum(v, ModeCost, ModeBalanced, ModeQuality) }

type ActivityRouting string

const (
	ActivityRoutingOn  ActivityRouting = "on"
	ActivityRoutingOff ActivityRouting = "off"
)

func (v ActivityRouting) IsValid() bool { return enum(v, ActivityRoutingOn, ActivityRoutingOff) }

type BlockType string

const (
	BlockText             BlockType = "text"
	BlockImage            BlockType = "image"
	BlockToolUse          BlockType = "tool_use"
	BlockToolResult       BlockType = "tool_result"
	BlockThinking         BlockType = "thinking"
	BlockRedactedThinking BlockType = "redacted_thinking"
)

func (v BlockType) IsValid() bool {
	return enum(v, BlockText, BlockImage, BlockToolUse, BlockToolResult, BlockThinking, BlockRedactedThinking)
}

type ToolActivity string

const (
	ToolRead  ToolActivity = "read"
	ToolCode  ToolActivity = "code"
	ToolDocs  ToolActivity = "docs"
	ToolOps   ToolActivity = "ops"
	ToolOther ToolActivity = "other"
)

func (v ToolActivity) IsValid() bool {
	return enum(v, ToolRead, ToolCode, ToolDocs, ToolOps, ToolOther)
}

type DemandCause string

const (
	DemandClassifier DemandCause = "classifier"
	DemandEscalation DemandCause = "escalation"
)

func (v DemandCause) IsValid() bool { return enum(v, DemandClassifier, DemandEscalation) }

type ChangeCause string

const (
	ChangeMode    ChangeCause = "mode"
	ChangeCatalog ChangeCause = "catalog"
)

func (v ChangeCause) IsValid() bool { return enum(v, ChangeMode, ChangeCatalog) }
