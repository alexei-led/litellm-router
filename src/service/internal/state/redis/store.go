// Package redis implements the state store using Redis server time and CAS.
package redis

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	redisclient "github.com/redis/go-redis/v9"

	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

const readScript = `local fields = redis.call('HGETALL', KEYS[1])
local clock = redis.call('TIME')
return {fields, clock, redis.call('PEXPIRETIME', KEYS[1])}`

// The absolute expiry fences a record recreated at the same version after the read.
const writeScript = `local expiry = redis.call('PEXPIRETIME', KEYS[1])
if expiry ~= tonumber(ARGV[2]) then return 0 end
if expiry ~= -2 and redis.call('HGET', KEYS[1], 'ver') ~= ARGV[1] then return 0 end
local sets = tonumber(ARGV[4])
local i = 5
for n = 1, sets do
  redis.call('HSET', KEYS[1], ARGV[i], ARGV[i+1])
  i = i + 2
end
while i <= #ARGV do redis.call('HDEL', KEYS[1], ARGV[i]); i = i + 1 end
redis.call('PEXPIRE', KEYS[1], ARGV[3])
return 1`

// Store uses a caller-owned client.
type Store struct {
	client            redisclient.UniversalClient
	readLua, writeLua *redisclient.Script
	beforeCAS         func()
}

// New requires ContextTimeoutEnabled and disabled command retries on client.
// The caller configures the §4 command timeout on the client.
// An ambiguous transport failure must not replay a CAS write.
func New(client redisclient.UniversalClient) *Store {
	return &Store{client: client, readLua: redisclient.NewScript(readScript), writeLua: redisclient.NewScript(writeScript)}
}

func (s *Store) eval(ctx context.Context, script *redisclient.Script, key string, args ...any) *redisclient.Cmd {
	keys := []string{key}
	if _, cluster := s.client.(*redisclient.ClusterClient); cluster {
		// On NOSCRIPT, EVAL follows the key instead of loading on every shard.
		return script.Run(ctx, s.client, keys, args...)
	}
	// Keep compatibility with standalone ACLs that allow SCRIPT LOAD but not EVAL.
	result := script.EvalSha(ctx, s.client, keys, args...)
	if !redisclient.HasErrorPrefix(result.Err(), "NOSCRIPT") {
		return result
	}
	if err := script.Load(ctx, s.client).Err(); err != nil {
		result.SetErr(err)
		return result
	}
	return script.EvalSha(ctx, s.client, keys, args...)
}

func unavailable(err error) error { return fmt.Errorf("%w: %w", state.ErrUnavailable, err) }

type snapshot struct {
	record state.Record
	raw    map[string]string
	now    time.Time
	expiry int64
}

func (s *Store) read(ctx context.Context, key string) (snapshot, error) {
	result, err := s.eval(ctx, s.readLua, key).Slice()
	if err != nil {
		return snapshot{}, unavailable(err)
	}
	if len(result) != 3 {
		return snapshot{}, unavailable(fmt.Errorf("invalid read response"))
	}
	fields, ok := result[0].([]any)
	if !ok || len(fields)%2 != 0 {
		return snapshot{}, unavailable(fmt.Errorf("invalid hash response"))
	}
	clock, ok := result[1].([]any)
	if !ok || len(clock) != 2 {
		return snapshot{}, unavailable(fmt.Errorf("invalid time response"))
	}
	seconds, okSec := clock[0].(string)
	micros, okMicro := clock[1].(string)
	if !okSec || !okMicro {
		return snapshot{}, unavailable(fmt.Errorf("invalid server time"))
	}
	sec, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil {
		return snapshot{}, unavailable(err)
	}
	micro, err := strconv.ParseInt(micros, 10, 64)
	if err != nil || micro < 0 || micro >= 1000000 {
		return snapshot{}, unavailable(fmt.Errorf("invalid server time"))
	}
	expiry, ok := result[2].(int64)
	if !ok {
		return snapshot{}, unavailable(fmt.Errorf("invalid expiration response"))
	}
	seen := snapshot{now: time.Unix(sec, micro*1000), expiry: expiry}
	if len(fields) == 0 {
		return seen, nil
	}
	raw := make(map[string]string, len(fields)/2)
	var data bytes.Buffer
	data.WriteByte('{')
	for i := 0; i < len(fields); i += 2 {
		k, ok := fields[i].(string)
		if !ok {
			return snapshot{}, unavailable(fmt.Errorf("invalid hash field"))
		}
		v, ok := fields[i+1].(string)
		if !ok {
			return snapshot{}, unavailable(fmt.Errorf("invalid hash value"))
		}
		if i > 0 {
			data.WriteByte(',')
		}
		name, _ := json.Marshal(k)
		if !json.Valid([]byte(v)) {
			return snapshot{}, unavailable(fmt.Errorf("invalid hash field JSON"))
		}
		data.Write(name)
		data.WriteByte(':')
		data.WriteString(v)
		raw[k] = v
	}
	data.WriteByte('}')
	rec, err := state.DecodeRecord(data.Bytes())
	if err != nil {
		return snapshot{}, unavailable(err)
	}
	if rec.Ver == nil {
		return snapshot{}, unavailable(fmt.Errorf("missing version"))
	}
	seen.record, seen.raw = rec, raw
	return seen, nil
}

func change[T any](ctx context.Context, s *Store, scope [32]byte, ttl time.Duration, apply func(*state.Record, time.Time) (state.Record, T)) (T, error) {
	var zero T
	key := state.ScopeKey(scope)
	for range 3 {
		seen, err := s.read(ctx, key)
		if err != nil {
			return zero, err
		}
		old := seen.raw
		var previous *state.Record
		var ver uint64
		if old != nil {
			previous = &seen.record
			ver = *previous.Ver
		}
		next, result := apply(previous, seen.now)
		if next.Ver == nil || *next.Ver == ver {
			return result, nil
		}
		data, err := json.Marshal(next)
		if err != nil {
			return zero, unavailable(err)
		}
		var fields map[string]json.RawMessage
		if err = json.Unmarshal(data, &fields); err != nil {
			return zero, unavailable(err)
		}
		expected := ""
		if old != nil {
			expected = old["ver"]
		}
		args := []any{expected, seen.expiry, ttl.Milliseconds(), 0}
		count := 0
		for k, v := range fields {
			if k == "ver" || string(v) != old[k] {
				args = append(args, k, string(v))
				count++
			}
		}
		args[3] = count
		for k := range old {
			if _, ok := fields[k]; !ok {
				args = append(args, k)
			}
		}
		if ttl.Milliseconds() <= 0 {
			return zero, unavailable(fmt.Errorf("scope TTL must be at least one millisecond"))
		}
		if s.beforeCAS != nil {
			s.beforeCAS()
		}
		if err := ctx.Err(); err != nil {
			return zero, unavailable(err)
		}
		written, err := s.eval(ctx, s.writeLua, key, args...).Int()
		if err != nil {
			return zero, unavailable(err)
		}
		if written == 1 {
			return result, nil
		}
		if written != 0 {
			return zero, unavailable(fmt.Errorf("invalid CAS response"))
		}
	}
	return zero, unavailable(fmt.Errorf("CAS conflict after three attempts"))
}
func record(r *state.Record) state.Record {
	if r == nil {
		return state.Record{}
	}
	return *r
}
func (s *Store) Begin(ctx context.Context, k [32]byte, in state.BeginInput) (state.BeginResult, error) {
	return change(ctx, s, k, in.ScopeTTL, func(r *state.Record, now time.Time) (state.Record, state.BeginResult) { return state.Begin(r, in, now) })
}
func (s *Store) Commit(ctx context.Context, k [32]byte, in state.CommitInput) (state.CommitResult, error) {
	return change(ctx, s, k, in.ScopeTTL, func(r *state.Record, now time.Time) (state.Record, state.CommitResult) {
		return state.Commit(record(r), in, now)
	})
}
func (s *Store) Rate(ctx context.Context, k [32]byte, in state.RateInput) (state.RateResult, error) {
	return change(ctx, s, k, in.ScopeTTL, func(r *state.Record, now time.Time) (state.Record, state.RateResult) {
		return state.Rate(record(r), in, now)
	})
}
func (s *Store) Settle(ctx context.Context, k [32]byte, in state.SettleInput) (state.SettleResult, error) {
	return change(ctx, s, k, in.ScopeTTL, func(r *state.Record, now time.Time) (state.Record, state.SettleResult) {
		return state.Settle(record(r), in, now)
	})
}
func (s *Store) Read(ctx context.Context, k [32]byte) (state.Record, bool, error) {
	seen, err := s.read(ctx, state.ScopeKey(k))
	return seen.record, seen.raw != nil, err
}
func (s *Store) Claim(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if ttl.Milliseconds() <= 0 {
		return false, unavailable(fmt.Errorf("claim TTL must be at least one millisecond"))
	}
	err := s.client.Do(ctx, "SET", key, "1", "NX", "PX", ttl.Milliseconds()).Err()
	if err == redisclient.Nil { //nolint:errorlint // This branch recognizes the exact go-redis nil reply.
		return false, nil
	}
	if err != nil {
		return false, unavailable(err)
	}
	return true, nil
}

func (s *Store) SetHold(ctx context.Context, key string, ttl time.Duration) error {
	if ttl.Milliseconds() <= 0 {
		return unavailable(fmt.Errorf("hold TTL must be at least one millisecond"))
	}
	if err := s.client.Do(ctx, "SET", key, "1", "PX", ttl.Milliseconds()).Err(); err != nil {
		return unavailable(err)
	}
	return nil
}
func (s *Store) Holds(ctx context.Context, keys []string) (map[string]time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return nil, unavailable(err)
	}
	p := s.client.Pipeline()
	cmds := make([]*redisclient.DurationCmd, len(keys))
	for i, k := range keys {
		cmds[i] = p.PTTL(ctx, k)
	}
	_, err := p.Exec(ctx)
	if err != nil {
		return nil, unavailable(err)
	}
	result := make(map[string]time.Duration)
	for i, c := range cmds {
		if c.Val() == -1 {
			return nil, unavailable(fmt.Errorf("hold has no expiry"))
		}
		if c.Val() >= 0 {
			result[keys[i]] = c.Val() // #nosec G602 -- The Redis pipeline queues one command for each key, in the same order.
		}
	}
	return result, nil
}

var _ state.Store = (*Store)(nil)
