// Package contract defines the service data boundary in api/openapi.yaml,
// api/fixture-format.json, and docs/contract.md.
//
// Required nullable fields use pointers without omitzero. Optional non-null
// fields use pointers, slices, maps, or RawMessage with omitzero. Optional
// nullable fields use Nullable with omitzero. Patch.Value is RawMessage: nil
// is absence; the bytes "null" are an explicit null.
package contract

import "encoding/json"

type RouteRequest struct {
	AttemptID      string     `json:"attempt_id" wire:"uuid7"`
	CallID         *string    `json:"call_id" wire:"null"`
	Protocol       Protocol   `json:"protocol"`
	RequestedModel string     `json:"requested_model"`
	Identity       Identity   `json:"identity"`
	AllowedModels  []string   `json:"allowed_models"`
	Request        Projection `json:"request"`
}

type Identity struct {
	Tenant    string  `json:"tenant"`
	Group     string  `json:"group"`
	Principal string  `json:"principal"`
	Session   *string `json:"session" wire:"null"`
	Child     string  `json:"child"`
}

type Projection struct {
	System           []SystemBlock   `json:"system,omitzero"`
	Messages         []Message       `json:"messages"`
	Tools            []Tool          `json:"tools,omitzero"`
	ToolsChars       *uint64         `json:"tools_chars,omitzero"`
	SystemChars      *uint64         `json:"system_chars,omitzero"`
	ToolResultChars  *uint64         `json:"tool_result_chars,omitzero"`
	ToolUseChars     *uint64         `json:"tool_use_chars,omitzero"`
	ThinkingChars    *uint64         `json:"thinking_chars,omitzero"`
	Thinking         json.RawMessage `json:"thinking,omitzero" wire:"object"`
	OutputConfig     json.RawMessage `json:"output_config,omitzero" wire:"object"`
	MaxTokens        int64           `json:"max_tokens"`
	EffortBetaModels []string        `json:"effort_beta_models,omitzero"`
}

type SystemBlock struct {
	Type BlockType `json:"type"`
	Text string    `json:"text"`
}

type Message struct {
	Role    string  `json:"role"`
	Content []Block `json:"content"`
}

type Tool struct {
	Name string `json:"name"`
}

// Block is a tagged union. Only fields for Type may be set; pointers retain
// present empty text and false is_error even in variant-specific fields.
type Block struct {
	Type            BlockType     `json:"type"`
	Text            *string       `json:"text,omitzero"`
	ID              *string       `json:"id,omitzero"`
	Name            *string       `json:"name,omitzero"`
	Act             *ToolActivity `json:"act,omitzero"`
	ToolUseID       *string       `json:"tool_use_id,omitzero"`
	IsError         *bool         `json:"is_error,omitzero"`
	SignatureSHA256 *string       `json:"signature_sha256,omitzero" wire:"sha256"`
}

type RouteReply struct {
	DecisionID     string          `json:"decision_id" wire:"uuid7"`
	Model          *string         `json:"model" wire:"null"`
	Patch          []Patch         `json:"patch"`
	History        []History       `json:"history"`
	EffortMessages []EffortMessage `json:"effort_messages,omitzero"`
	Fallbacks      []Fallback      `json:"fallbacks"`
	Receipt        string          `json:"receipt" wire:"receipt"`
	Reason         Reason          `json:"reason"`
}

// EffortMessage inserts a system control before an original message ordinal.
type EffortMessage struct {
	Before int    `json:"before"`
	Effort Effort `json:"effort"`
}

// MaxEffortMessages bounds replay state and the operations sent in a reply.
const MaxEffortMessages = 256

type Patch struct {
	Op    PatchOp         `json:"op"`
	Path  PatchPath       `json:"path"`
	Value json.RawMessage `json:"value,omitzero" wire:"null"`
}

type History struct {
	Op       HistoryOp `json:"op"`
	Ordinals []uint64  `json:"ordinals,omitzero"`
	Ordinal  *uint64   `json:"ordinal,omitzero"`
	Keyword  *string   `json:"keyword,omitzero"`
}

type Fallback struct {
	Model string `json:"model"`
}

type Outcome struct {
	Receipt           string      `json:"receipt"`
	Kind              OutcomeKind `json:"kind"`
	Served            *Served     `json:"served" wire:"null"`
	Status            *int64      `json:"status" wire:"null"`
	ErrorClass        *string     `json:"error_class" wire:"null"`
	Usage             *Usage      `json:"usage" wire:"null"`
	TTFTMS            *int64      `json:"ttft_ms" wire:"null"`
	OutputFingerprint *string     `json:"output_fingerprint" wire:"null,sha256"`
	RejectCheck       *int        `json:"reject_check" wire:"null"`
}

type Served struct {
	ModelGroup string `json:"model_group"`
	ModelID    string `json:"model_id"`
	APIBase    string `json:"api_base"`
}

type Usage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
}

type Attempt struct {
	Receipt       string  `json:"receipt"`
	ModelGroup    string  `json:"model_group"`
	ModelID       string  `json:"model_id"`
	FallbackDepth *int    `json:"fallback_depth" wire:"null"`
	Status        *int64  `json:"status" wire:"null"`
	ErrorClass    *string `json:"error_class" wire:"null"`
}

type Error struct {
	Error ErrorCode `json:"error"`
}

type ClassifierRating struct {
	Tier         Tier                  `json:"tier"`
	Act          Activity              `json:"act"`
	Conf         Probability           `json:"conf"`
	P            TierProbabilities     `json:"p"`
	Continuation Nullable[Probability] `json:"continuation,omitzero"`
	Phase        Nullable[Phase]       `json:"phase,omitzero"`
}

type Probability float64

type TierProbabilities struct {
	Micro     Probability `json:"micro"`
	Low       Probability `json:"low"`
	Medium    Probability `json:"medium"`
	High      Probability `json:"high"`
	Uncertain Probability `json:"uncertain"`
}

type Phase struct {
	Choice PhaseChoice `json:"choice"`
	P      Probability `json:"p"`
}
