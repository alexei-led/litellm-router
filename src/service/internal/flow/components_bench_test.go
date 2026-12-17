package flow

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"sync/atomic"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/receipt"
	"github.com/alexei-led/litellm-model-router/service/internal/records"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

func BenchmarkHotPathComponents(b *testing.B) {
	row := loadCase(b, "new-ask")
	req := *row.Expect.Projection
	req.AttemptID = attemptID
	raw, err := json.Marshal(req)
	if err != nil {
		b.Fatal(err)
	}
	catalogs := fixtureCatalog(b, row)
	cfg, _ := catalogs.Get(tenant)
	view, err := protocol.View(req.Request)
	if err != nil {
		b.Fatal(err)
	}
	in := policy.Input{Catalog: cfg, View: view, Point: contract.ReasonNewAsk, RequestedModel: req.RequestedModel, AllowedModels: req.AllowedModels, Advice: row.Given.Classifier.Rating, Now: fixedClock()}
	signer := receipt.New([]byte(testKey), nil)
	claims := receipt.Claims{Tenant: tenant, ScopeHash: scopeOf(req), DecisionID: decisionID, AttemptID: req.AttemptID, Sequence: 1}
	record, err := records.NewOutcome(tenant, decisionID, attemptID, contract.Outcome{Kind: contract.OutcomeFailure}, false)
	if err != nil {
		b.Fatal(err)
	}
	mem := state.NewMemory(fixedClock)
	seed := *loadCase(b, "continuation").Given.State
	ttl := cfg.State()
	mem.Put(claims.ScopeHash, seed, ttl.ScopeTTL)

	b.Run("decode", func(b *testing.B) {
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if _, err := contract.Decode[contract.RouteRequest](raw); err != nil {
					b.Error(err)
					return
				}
			}
		})
	})
	b.Run("validate", func(b *testing.B) {
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if err := req.Validate(); err != nil {
					b.Error(err)
					return
				}
			}
		})
	})
	b.Run("policy", func(b *testing.B) {
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if _, err := policy.ChooseRoute(in); err != nil {
					b.Error(err)
					return
				}
			}
		})
	})
	b.Run("receipt-sign-verify", func(b *testing.B) {
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				token, err := signer.Sign(claims)
				if err != nil {
					b.Error(err)
					return
				}
				if _, err := signer.Verify(token); err != nil {
					b.Error(err)
					return
				}
			}
		})
	})
	b.Run("memory-read", func(b *testing.B) {
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if _, ok, err := mem.Read(b.Context(), claims.ScopeHash); err != nil || !ok {
					b.Errorf("read: present=%t, error=%v", ok, err)
					return
				}
			}
		})
	})
	b.Run("memory-read-commit", func(b *testing.B) {
		var workers atomic.Uint64
		b.RunParallel(func(pb *testing.PB) {
			var scope [32]byte
			binary.LittleEndian.PutUint64(scope[:], workers.Add(1))
			mem.Put(scope, seed, ttl.ScopeTTL)
			in := state.CommitInput{AttemptID: attemptID, Point: contract.ReasonNewAsk, PendingTTL: ttl.PendingTTL, ScopeTTL: ttl.ScopeTTL,
				Pending: contract.Pending{M: seed.Pin.M, E: seed.Pin.E, D: seed.Pin.D, Tier: seed.Pin.Tier}}
			for pb.Next() {
				rec, ok, err := mem.Read(b.Context(), scope)
				if err != nil || !ok || rec.Ver == nil {
					b.Errorf("read: present=%t, error=%v", ok, err)
					return
				}
				in.Ver = *rec.Ver
				out, err := mem.Commit(b.Context(), scope, in)
				if err != nil || out.Conflict {
					b.Errorf("commit: conflict=%t, error=%v", out.Conflict, err)
					return
				}
			}
		})
	})
	b.Run("record-jsonl", func(b *testing.B) {
		b.RunParallel(func(pb *testing.PB) {
			sink := records.JSONL(io.Discard)
			batch := []records.Record{record}
			for pb.Next() {
				if err := sink.Write(b.Context(), batch); err != nil {
					b.Error(err)
					return
				}
			}
		})
	})
}
