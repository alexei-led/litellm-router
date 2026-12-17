// Package fixture loads and compares the shared contract fixtures in tests.
package fixture

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

// Root finds api/ by walking up from the test process's working directory.
func Root(ctx context.Context) (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		root := filepath.Join(dir, "api")
		if info, err := os.Stat(filepath.Join(root, "openapi.yaml")); err == nil && info.Mode().IsRegular() {
			return root, nil
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("api/openapi.yaml not found above working directory")
		}
		dir = parent
	}
}

// LateAskConflictVector describes a classifier lease race at commit and retry.
type LateAskConflictVector struct {
	Name       string          `json:"name"`
	Point      contract.Reason `json:"point"`
	KeepLease  bool            `json:"keep_lease"`
	Interleave string          `json:"interleave"`
	Retain     bool            `json:"retain"`
}

// Load selects a typed case, vector slice, or reply-vector envelope by its fixtures-relative path.
func Load(ctx context.Context, path string) (any, error) {
	root, err := Root(ctx)
	if err != nil {
		return nil, err
	}
	fixtureRoot := filepath.Join(root, "fixtures")
	path = filepath.ToSlash(filepath.Clean(path))
	full, err := fixturePath(ctx, fixtureRoot, filepath.Join(fixtureRoot, path))
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(full) // #nosec G304 -- The test harness supplies this fixture path.
	if err != nil {
		return nil, err
	}
	var dst any
	switch path {
	case "catalog.json":
		dst = new(contract.Catalog)
	case "auto-snapshot.json":
		dst = new(contract.ScopeSnapshot)
	case "vectors/scope.json":
		dst = new([]ScopeVector)
	case "vectors/fingerprint.json":
		dst = new([]FingerprintVector)
	case "vectors/projection.json":
		dst = new([]ProjectionVector)
	case "vectors/receipt.json":
		dst = new([]ReceiptVector)
	case "vectors/patch.json":
		dst = new([]PatchVector)
	case "vectors/route-reply.json":
		dst = new(RouteReplyVectors)
	case "vectors/late-ask-conflict.json":
		dst = new([]LateAskConflictVector)
	default:
		switch filepath.Dir(path) {
		case "route":
			dst = new(RouteCase)
		case "http":
			dst = new(HTTPCase)
		default:
			return nil, fmt.Errorf("unknown fixture kind: %s", path)
		}
	}
	// Expectations intentionally contain matchers and negative wire cases.
	// Decode here retains them. The schema differential uses contract.Decode.
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if !json.Valid(data) {
		return nil, fmt.Errorf("%s: invalid JSON", path)
	}
	if err := d.Decode(dst); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if route, ok := dst.(*RouteCase); ok {
		ref := &route.Given.Catalog
		if ref.Path != nil {
			catalogPath, err := fixturePath(ctx, fixtureRoot, filepath.Join(filepath.Dir(full), *ref.Path))
			if err != nil {
				return nil, fmt.Errorf("%s: given.catalog: %w", path, err)
			}
			catalog, err := os.ReadFile(catalogPath) // #nosec G304 -- The test harness supplies this fixture path.
			if err != nil {
				return nil, fmt.Errorf("%s: given.catalog: %w", path, err)
			}
			ref.Value, err = contract.Decode[contract.Catalog](catalog)
			if err != nil {
				return nil, fmt.Errorf("%s: given.catalog: %w", path, err)
			}
		}
		if err := checkMatchers(route.Expect); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	switch rows := dst.(type) {
	case *HTTPCase:
		err = checkMatchers(rows.Expect)
	case *[]ScopeVector:
		err = checkVectorMatchers(*rows)
	case *[]FingerprintVector:
		err = checkVectorMatchers(*rows)
	case *[]ProjectionVector:
		err = checkVectorMatchers(*rows)
	case *[]ReceiptVector:
		err = checkVectorMatchers(*rows)
	case *[]PatchVector:
		err = checkVectorMatchers(*rows)
	case *RouteReplyVectors:
		err = checkMatchers(rows)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return dst, nil
}

func checkVectorMatchers[I, E any](rows []Vector[I, E]) error {
	for _, row := range rows {
		if err := checkMatchers(row.Expect); err != nil {
			return fmt.Errorf("%s: %w", row.Name, err)
		}
	}
	return nil
}

func fixturePath(ctx context.Context, root, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if filepath.Ext(path) != ".json" {
		return "", errors.New("expected a JSON fixture path")
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	full, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, full)
	if err != nil || !filepath.IsLocal(rel) {
		return "", errors.New("path is outside contract fixtures")
	}
	return full, nil
}

// LoadAs returns a fixture of type T, including RouteReplyVectors for the reply corpus.
func LoadAs[T any](ctx context.Context, path string) (T, error) {
	var zero T
	value, err := Load(ctx, path)
	if err != nil {
		return zero, err
	}
	typed, ok := value.(*T)
	if !ok {
		return zero, fmt.Errorf("%s: fixture type is %T, not %T", path, value, &zero)
	}
	return *typed, nil
}

// RouteReplyVectors keeps the fixture placeholders and invalid replies unbound.
type RouteReplyVectors struct {
	Base  map[string]json.RawMessage `json:"base"`
	Cases []RouteReplyMutation       `json:"cases"`
}

// RouteReplyMutation changes one field. A nil RejectCheck requires rejection
// during reply validation; otherwise it names the adapter guard that rejects it.
type RouteReplyMutation struct {
	Name        string                     `json:"name"`
	Changes     map[string]json.RawMessage `json:"changes"`
	RejectCheck *int                       `json:"reject_check"`
}

type RouteCase struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Refs        []string    `json:"refs"`
	Given       RouteGiven  `json:"given"`
	Input       RouteInput  `json:"input"`
	Expect      RouteExpect `json:"expect"`
	Status      *string     `json:"status,omitzero"`
	BlockedBy   *string     `json:"blocked_by,omitzero"`
}

type RouteGiven struct {
	Catalog        CatalogRef              `json:"catalog"`
	State          *contract.ScopeSnapshot `json:"state"`
	Classifier     ClassifierStub          `json:"classifier"`
	Adapter        *AdapterConfig          `json:"adapter,omitzero"`
	MoveCost       *MoveCost               `json:"move_cost,omitzero"`
	Holds          json.RawMessage         `json:"holds,omitzero"`
	Guard          json.RawMessage         `json:"guard,omitzero"`
	ReplyStub      *bool                   `json:"reply_stub,omitzero"`
	CommitConflict *contract.ScopeSnapshot `json:"commit_conflict,omitzero"`
	NowMS          *int64                  `json:"now_ms,omitzero"`
	ApplyFault     *string                 `json:"apply_fault,omitzero"`
}

// AdapterConfig is the adapter configuration a route fixture runs under.
type AdapterConfig struct {
	DefaultGroup  *string  `json:"default_group,omitzero"`
	RoutedAliases []string `json:"routed_aliases,omitzero"`
}

type CatalogRef struct {
	Path  *string
	Value contract.Catalog
}

func (c *CatalogRef) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var path string
		if err := json.Unmarshal(data, &path); err != nil {
			return err
		}
		if filepath.IsAbs(path) || filepath.Ext(path) != ".json" {
			return errors.New("catalog must be a relative JSON path")
		}
		*c = CatalogRef{Path: &path}
		return nil
	}
	catalog, err := contract.Decode[contract.Catalog](data)
	if err != nil {
		return err
	}
	*c = CatalogRef{Value: catalog}
	return nil
}
func (c CatalogRef) MarshalJSON() ([]byte, error) {
	if c.Path != nil {
		return json.Marshal(c.Path)
	}
	return json.Marshal(c.Value)
}

type ClassifierStub struct {
	Failure string
	Rating  *contract.ClassifierRating
}

func (c *ClassifierStub) UnmarshalJSON(data []byte) error {
	var next ClassifierStub
	switch {
	case string(data) == "null":
	case len(data) > 0 && data[0] == '"':
		if err := json.Unmarshal(data, &next.Failure); err != nil {
			return err
		}
		if next.Failure != "timeout" && next.Failure != "error" {
			return errors.New("unknown classifier stub")
		}
	default:
		var wrapper struct {
			Rating *contract.ClassifierRating `json:"rating"`
		}
		if err := json.Unmarshal(data, &wrapper); err != nil {
			return err
		}
		if wrapper.Rating == nil {
			return errors.New("missing stub rating")
		}
		next.Rating = wrapper.Rating
	}
	*c = next
	return nil
}
func (c ClassifierStub) MarshalJSON() ([]byte, error) {
	if c.Failure != "" {
		return json.Marshal(c.Failure)
	}
	if c.Rating != nil {
		return json.Marshal(struct {
			Rating *contract.ClassifierRating `json:"rating"`
		}{c.Rating})
	}
	return []byte("null"), nil
}

type MoveCost struct {
	Stay        float64  `json:"stay"`
	Move        float64  `json:"move"`
	Margin      *float64 `json:"margin,omitzero"`
	DeniedPair  bool     `json:"denied_pair"`
	InputTokens uint64   `json:"input_tokens"`
	FirstStay   float64  `json:"first_stay"`
	FirstMove   float64  `json:"first_move"`
}

// RouteIdentity is the hook input before the adapter resolves the scope group.
type RouteIdentity struct {
	Tenant    string  `json:"tenant"`
	Group     *string `json:"group"`
	Principal string  `json:"principal"`
	Session   *string `json:"session"`
	Child     string  `json:"child"`
}

type RouteInput struct {
	Identity       RouteIdentity     `json:"identity"`
	RequestedModel string            `json:"requested_model"`
	AllowedModels  []string          `json:"allowed_models"`
	Body           json.RawMessage   `json:"body"`
	Headers        map[string]string `json:"headers"`
	CallType       *string           `json:"call_type,omitzero"`
}

type RouteExpect struct {
	ClassifierPrompt contract.Nullable[string] `json:"classifier_prompt,omitzero"`
	Projection       *contract.RouteRequest    `json:"projection"`
	Reply            *RouteReplyExpectation    `json:"reply"`
	Applied          json.RawMessage           `json:"applied"`
	RejectCheck      *int                      `json:"reject_check"`
	StateAfter       *contract.ScopeSnapshot   `json:"state_after"`
	Outcome          *contract.Outcome         `json:"outcome,omitzero"`
	OutcomeCount     *int                      `json:"outcome_count,omitzero"`
}

type RouteReplyExpectation struct {
	Decision  *contract.RouteReply
	HTTPError *HTTPExpect
}

func (r *RouteReplyExpectation) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if _, ok := fields["status"]; ok {
		var reply HTTPExpect
		if err := d.Decode(&reply); err != nil {
			return err
		}
		*r = RouteReplyExpectation{HTTPError: &reply}
	} else {
		var reply contract.RouteReply
		if err := d.Decode(&reply); err != nil {
			return err
		}
		*r = RouteReplyExpectation{Decision: &reply}
	}
	return nil
}
func (r RouteReplyExpectation) MarshalJSON() ([]byte, error) {
	if r.HTTPError != nil {
		return json.Marshal(r.HTTPError)
	}
	return json.Marshal(r.Decision)
}

type HTTPCase struct {
	Name        string      `json:"name"`
	Request     HTTPRequest `json:"request"`
	Key         string      `json:"key"`
	NowMS       int64       `json:"now_ms"`
	Expect      HTTPExpect  `json:"expect"`
	PreviousKey *string     `json:"previous_key,omitzero"`
	Replay      *bool       `json:"replay,omitzero"`
	Redis       *string     `json:"redis,omitzero"`
	Status      *string     `json:"status,omitzero"`
	BlockedBy   *string     `json:"blocked_by,omitzero"`
}

type HTTPRequest struct {
	Method   string            `json:"method"`
	Path     string            `json:"path"`
	Headers  map[string]string `json:"headers"`
	Body     *string           `json:"body,omitzero"`
	BodySize *int              `json:"body_size,omitzero"`
}

// DecodeBody returns the typed endpoint request without changing the original
// signed body bytes. Negative fixtures can intentionally return an error.
func (r HTTPRequest) DecodeBody() (any, error) {
	if r.Body == nil {
		return nil, errors.New("fixture specifies a body size instead of a body")
	}
	body := []byte(*r.Body)
	switch r.Path {
	case "/v1/route":
		return contract.Decode[contract.RouteRequest](body)
	case "/v1/outcome":
		return contract.Decode[contract.Outcome](body)
	case "/v1/attempt":
		return contract.Decode[contract.Attempt](body)
	default:
		return nil, fmt.Errorf("unknown HTTP fixture path: %s", r.Path)
	}
}

type HTTPExpect struct {
	Status int                 `json:"status"`
	Error  *contract.ErrorCode `json:"error"`
}

type Vector[I, E any] struct {
	Name   string `json:"name"`
	Input  I      `json:"input"`
	Expect E      `json:"expect"`
}
type ScopeVector = Vector[ScopeInput, *string]
type FingerprintVector = Vector[[]json.RawMessage, string]
type ProjectionVector = Vector[json.RawMessage, *contract.Projection]
type ReceiptVector = Vector[ReceiptInput, *ReceiptExpect]
type PatchVector = Vector[contract.Patch, bool]

type ScopeInput struct {
	Tenant    string  `json:"tenant"`
	Group     string  `json:"group"`
	Principal string  `json:"principal"`
	Session   *string `json:"session"`
	Child     *string `json:"child,omitzero"`
}
type ReceiptInput struct {
	Receipt     string  `json:"receipt"`
	CurrentKey  string  `json:"current_key"`
	PreviousKey *string `json:"previous_key,omitzero"`
}
type ReceiptExpect struct {
	DecisionID string `json:"decision_id"`
	Tenant     string `json:"tenant"`
	ScopeHash  string `json:"scope_hash"`
	AttemptID  string `json:"attempt_id"`
	Seq        string `json:"seq"`
}

// BodyBytes returns the exact bytes for signing and transport tests.
func (r HTTPRequest) BodyBytes() []byte {
	if r.Body != nil {
		return []byte(*r.Body)
	}
	if r.BodySize == nil || *r.BodySize < 0 {
		return nil
	}
	return []byte(strings.Repeat(" ", *r.BodySize))
}
