package rating

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

const valid = `{"answers":{"route":{"type":"choice","choice":"uncertain","confidence":0.8,"probabilities":{"micro":0,"low":0,"medium":0,"high":0.1,"uncertain":0.9}}}}`
const stubKey = "test-credential"

type doFunc func(*http.Request) (*http.Response, error)

func (f doFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func config(api string) catalog.ClientConfig {
	name := "STUB_KEY"
	return catalog.ClientConfig{API: api, Endpoint: "http://127.0.0.1/classify", Model: "stub-model", Key: &name, TimeoutMS: 5000}
}

func newClient(t *testing.T, cfg catalog.ClientConfig, doer Doer, now func() time.Time) Client {
	t.Helper()
	c, err := New(cfg, Deps{HTTP: doer, Now: now, Secret: func(name string) (string, bool) { return stubKey, name == "STUB_KEY" }})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func data(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + file + ".json") // #nosec G304 -- The test harness supplies this fixture path.
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRequestBodies(t *testing.T) {
	t.Parallel()
	in := Input{
		Current:  []string{"check<system-reminder>hidden reminder</system-reminder>", "<command-name>hidden hook", "password=TEST_VALUE"},
		Dialogue: []Message{{"user", []string{"too old"}}, {"assistant", []string{"abcdefghijklmnopqrstuvwx"}}, {"system", []string{"planted system prompt"}}, {"user", []string{"abcdefghijklmnopqrstuvwxyz0123"}}, {"assistant", []string{"<command-name>hidden hook"}}},
		Goal:     "ship", Step: "verify", Activity: true,
		Routes: contract.CatalogRouteTable{},
	}
	for _, tier := range []contract.Tier{contract.TierMicro, contract.TierLow, contract.TierMedium, contract.TierHigh} {
		in.Routes[tier] = contract.CatalogRoute{Model: contract.CatalogName("alias-" + tier), Effort: contract.Effort("low")}
	}
	req := Prepare(in, Limits{2, 24}, []string{"<command-name>", "<system-reminder>"})
	for _, tc := range []struct {
		api             string
		inputs, outputs []string
		tier            contract.Tier
		act             contract.Activity
	}{
		{systemOneAPI, []string{"system-request"}, []string{"jev-activity-response"}, contract.TierLow, contract.ActivityOps},
		{ollamaAPI, []string{"ollama-request", "activity-request"}, []string{"ollama-route-response", "ollama-activity-response"}, contract.TierMedium, contract.ActivityCode},
	} {
		t.Run(tc.api, func(t *testing.T) {
			calls := 0
			c := newClient(t, config(tc.api), doFunc(func(r *http.Request) (*http.Response, error) {
				if calls >= len(tc.inputs) {
					t.Fatal("extra request")
				}
				b, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				var got, want any
				if json.Unmarshal(b, &got) != nil || json.Unmarshal([]byte(data(t, tc.inputs[calls])), &want) != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("body %d differs from %s: %s", calls, tc.inputs[calls], b)
				}
				auth := ""
				if tc.api == systemOneAPI {
					auth = "Bearer " + stubKey
				}
				if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Authorization") != auth {
					t.Fatal("unexpected request metadata")
				}
				response := data(t, tc.outputs[calls])
				calls++
				return reply(200, response), nil
			}), time.Now)
			a, err := c.Rate(t.Context(), req)
			if err != nil || a.Tier != tc.tier || a.Act != tc.act || calls != len(tc.inputs) {
				t.Fatalf("advice = %+v, %v; calls = %d", a, err, calls)
			}
			if tc.api == ollamaAPI && (a.Continuation.Value != nil || a.Conf < 0.9) {
				t.Fatalf("unexpected Ollama advice: %+v", a)
			}
		})
	}
}

func TestWarmupUsesAuthenticatedRatingConnection(t *testing.T) {
	t.Parallel()
	type call struct{ peer, text string }
	calls := make(chan call, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+stubKey {
			t.Error("wrong classifier method or authentication")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct {
			State     wireState
			Questions map[string]json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if req.State.CurrentRequest.Text == "Router startup check." && (len(req.State.RecentDialogue) != 0 || len(req.Questions) != 2) {
			t.Error("warm-up sent more than synthetic request text and required questions")
		}
		calls <- call{r.RemoteAddr, req.State.CurrentRequest.Text}
		_, _ = io.WriteString(w, valid)
	}))
	defer srv.Close()
	cfg := config(systemOneAPI)
	cfg.Endpoint = srv.URL
	client := newClient(t, cfg, srv.Client(), time.Now)
	if err := Warmup(t.Context(), client, 1200); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("startup made %d requests, want 1", len(calls))
	}
	startup := <-calls
	if _, err := client.Rate(t.Context(), Request{CurrentRequest: "First real fixture ask."}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("first rating made %d requests, want 1", len(calls))
	}
	first := <-calls
	if startup.text != "Router startup check." || first.text != "First real fixture ask." || startup.peer != first.peer {
		t.Fatalf("first rating did not reuse the startup connection: startup=%+v first=%+v", startup, first)
	}
}

func TestPrepare(t *testing.T) {
	t.Parallel()
	unclosed := "PASSWORD='" + strings.Repeat("x", 4095) + "past bound"
	for _, tc := range []struct {
		fn, want string
		max      int
	}{
		{"Bearer ABC.def+ghi=", "[secret]", 1200},
		{"authorization: bearer ABC123", "authorization: [secret]", 1200},
		{"Authorization: ApiKey TEST_CREDENTIAL", "Authorization: [secret]", 1200},
		{"DB_PASSWORD=example", "DB_PASSWORD=[secret]", 1200},
		{"GITHUB_TOKEN=ghp_example", "GITHUB_TOKEN=[secret]", 1200},
		{"client_secret: x", "client_secret: [secret]", 1200},
		{"auth_token=example", "auth_token=[secret]", 1200},
		{`{"access_token": "example"}`, `{"access_token": [secret]}`, 1200},
		{"max_tokens=1024 tokenizer=example", "max_tokens=1024 tokenizer=example", 1200},
		{"token:\npassword: \"example passphrase\"", "token:\npassword: [secret]", 1200},
		{"PASSWORD=,example-value", "PASSWORD=[secret]", 1200},
		{"PASSWORD=ab,cd", "PASSWORD=[secret]", 1200},
		{"{api-key: example,next: visible}", "{api-key: [secret]", 1200},
		{"CACHE_APIKEY: example", "CACHE_APIKEY: [secret]", 1200},
		{"Bearer token: example-value", "Bearer token: [secret]", 1200},
		{"Bearer keep: visible", "[secret]: visible", 1200},
		{"Bearer keep=visible", "[secret]=visible", 1200},
		{"Bearer abc123def: expired", "[secret]: expired", 1200},
		{"Bearer TEST_CREDENTIAL==", "[secret]", 1200},
		{"Bearer token = example-value", "Bearer token = [secret]", 1200},
		{"Bearer token=example-value", "Bearer token=[secret]", 1200},
		{"token: Bearer example-value", "token: [secret]", 1200},
		{"Authorization: Bearer\r\n example-token", "Authorization: [secret]", 1200},
		{"Authorization: ApIkEy\n\texample-token", "Authorization: [secret]", 1200},
		{"{\"password\":\n  \"example passphrase\"}", "{\"password\":\n[secret]", 1200},
		{"token:\npassword: \"x\"", "token:\npassword: [secret]", 1200},
		{"  token: \r\n  next_key: hello\r\nkeep", "token: \r\n  next_key: hello\r\nkeep", 1200},
		{"token:\r\noption=value", "token:\r\noption=value", 1200},
		{"{\n  \"password\":\n  \"next_key\": \"visible\"\n}", "{\n  \"password\":\n  \"next_key\": \"visible\"\n}", 1200},
		{"secret:\n  c2VjcmV0dmFsdWU=", "secret:\n[secret]", 1200},
		{"password:\n  YWJjZA==", "password:\n[secret]", 1200},
		{"password:\nYWJjZA==", "password:\n[secret]", 1200},
		{"password:\n  admin:hunter2", "password:\n[secret]", 1200},
		{"token:\n  https://user:pw@host/x", "token:\n[secret]", 1200},
		{"password:\nadmin:hunter2", "password:\n[secret]", 1200},
		{"token:\r\n  folded secret\r\nkeep", "token:\r\n[secret]\r\nkeep", 1200},
		{`PASSWORD=first;TOKEN="second phrase"`, `PASSWORD=[secret]`, 1200},
		{`?token=a","password":"two words"`, `?token=[secret]`, 1200},
		{"PASSWORD='first line\nsecond line' keep", "PASSWORD=[secret] keep", 1200},
		{"password: first]second\r\nvisible", "password: [secret]\r\nvisible", 1200},
		{unclosed, "PASSWORD=[secret]past bound", 5000},
		{"tokens: 5", "tokens: 5", 1200},
		{"token: [secret]example", "token: [secret]", 1200},
		{"use sk-test_synthetic_value and api_123456789012", "use [secret] and [secret]", 1200},
		{"use AKIA0000000000000000 and ASIA1111111111111111", "use [secret] and [secret]", 1200},
		{"-----BEGIN RSA " + "PRIVATE KEY-----\nTEST\n-----END RSA PRIVATE KEY-----\nnext", "[secret]\nnext", 1200},
		{"before -----BEGIN " + "PRIVATE KEY-----\nTEST\nrest", "before [secret]", 1200},
		{`{"PASSWORD":"fake\"still fake","secret":"fake two"}`, `{"PASSWORD":[secret],"secret":[secret]}`, 1200},
		{"ToKeN = 'fake one'; api_key: fake_two", "ToKeN = [secret]; api_key: [secret]", 1200},
		{"the token budget and password reset flow", "the token budget and password reset flow", 1200},
		{"prefix password=TEST_VALUE_THAT_MUST_NOT_LEAK suffix", "prefix password=[secret]", 35},
		{"a<system-reminder>drop\nme</system-reminder>b<system-reminder>also drop</system-reminder>c", "abc", 1200},
		{"a<system-reminder>unclosed", "a<system-reminder>unclosed", 1200},
		{"é🧪界", "é🧪界", 3},
		{"é🧪界", "é🧪", 2},
	} {
		got := Prepare(Input{Current: []string{tc.fn}}, Limits{MaxTextChars: tc.max}, nil).CurrentRequest
		if got != tc.want {
			t.Errorf("Prepare(%q, %d) = %q, want %q", tc.fn, tc.max, got, tc.want)
		}
	}
	req := Prepare(Input{Dialogue: []Message{{"user", []string{"earlier"}}}, Goal: "hidden goal", Step: "hidden step"}, Limits{0, 24}, nil)
	if req.CurrentRequest != "" || len(req.RecentDialogue) != 0 || req.ActiveGoal != "" || req.CurrentStep != "" {
		t.Fatalf("unexpected egress: %+v", req)
	}
}

func TestPrepareLargeAssignmentInput(t *testing.T) {
	const size = 1 << 20
	const repeated = "password=    x \n"
	const max = 1200
	inputs := []Input{
		{Current: []string{strings.Repeat(repeated, size/len(repeated))}},
		{Current: []string{strings.Repeat(repeated, 4*size/len(repeated))}},
	}
	var times [2][3]time.Duration
	var small string
	for i := range 3 {
		for j, input := range inputs {
			start := time.Now()
			got := Prepare(input, Limits{MaxTextChars: max}, nil).CurrentRequest
			times[j][i] = time.Since(start)
			if j == 0 {
				small = got
			}
		}
	}
	for i := range times {
		slices.Sort(times[i][:])
	}
	n, fourN := times[0][1], times[1][1]
	t.Logf("median: 1 MiB %v, 4 MiB %v", n, fourN)
	if fourN > 8*n {
		t.Errorf("4 MiB median %v exceeds 8× 1 MiB median %v", fourN, n)
	}
	want := clip(strings.TrimSuffix(strings.Repeat("password=    [secret]\n", size/len(repeated)), "\n"), max)
	if small != want || len([]rune(small)) != max {
		t.Fatal("1 MiB input was not masked and clipped")
	}
}

func TestSystemReply(t *testing.T) {
	t.Parallel()
	base := strings.TrimSuffix(valid, "}}")
	for _, tc := range []struct {
		name, body string
		err        error
		tier       contract.Tier
	}{
		{"uncertain", valid, nil, contract.TierUncertain},
		{"wrapper", data(t, "clef-flash-response"), nil, contract.TierMicro},
		{"non-JSON", `not advice`, ErrMalformed, ""},
		{"missing route", `{"answers":{}}`, ErrMalformed, ""},
		{"unknown tier", strings.Replace(valid, `"choice":"uncertain"`, `"choice":"hidden-data"`, 1), ErrMalformed, ""},
		{"confidence out of range", strings.Replace(valid, `0.8`, `1.5`, 1), ErrMalformed, ""},
		{"confidence null", strings.Replace(valid, `0.8`, `null`, 1), ErrMalformed, ""},
		{"distribution sum", strings.Replace(valid, `0.9`, `0.8`, 1), ErrMalformed, ""},
		{"missing tier", strings.Replace(valid, `"low":0,`, ``, 1), ErrMalformed, ""},
		{"wrong continuation", base + `,"continuation":{"type":"noul","noul":1.2}}}`, ErrMalformed, ""},
		{"null continuation", base + `,"continuation":{"type":"noul","noul":null}}}`, nil, contract.TierUncertain},
		{"bad phase", base + `,"phase":{"type":"choice","choice":"hidden-data","probabilities":{}}}}`, ErrMalformed, ""},
		{"phase", base + `,"phase":{"type":"choice","choice":"verify","probabilities":{"produce":0.2,"reason":0,"verify":0.8,"execute":0,"report":0,"uncertain":0}}}}`, nil, contract.TierUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := newClient(t, config(systemOneAPI), doFunc(func(*http.Request) (*http.Response, error) { calls++; return reply(200, tc.body), nil }), time.Now)
			got, err := c.Rate(t.Context(), Request{CurrentRequest: "private prompt", Activity: true})
			if !errors.Is(err, tc.err) || got.Tier != tc.tier || calls != 1 {
				t.Fatalf("got %+v, %v, calls=%d", got, err, calls)
			}
			if err != nil && (strings.Contains(err.Error(), "private prompt") || strings.Contains(err.Error(), "hidden-data") || strings.Contains(err.Error(), stubKey)) {
				t.Fatal("error leaks input")
			}
			if tc.name == "phase" && (got.Phase.Value == nil || got.Phase.Value.Choice != contract.PhaseVerify || got.Phase.Value.P != 0.8) {
				t.Fatalf("wrong phase: %+v", got.Phase)
			}
		})
	}
}

func TestRetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		statuses []int
		calls    int
		want     error
	}{
		{[]int{408, 200}, 2, nil}, {[]int{429, 200}, 2, nil}, {[]int{500, 200}, 2, nil}, {[]int{503, 200}, 2, nil}, {[]int{599, 200}, 2, nil},
		{[]int{400}, 1, ErrUnavailable}, {[]int{401}, 1, ErrUnavailable}, {[]int{404}, 1, ErrUnavailable}, {[]int{500, 503}, 2, ErrUnavailable},
	} {
		t.Run(fmt.Sprint(tc.statuses), func(t *testing.T) {
			calls := 0
			c := newClient(t, config(systemOneAPI), doFunc(func(*http.Request) (*http.Response, error) {
				if calls == len(tc.statuses) {
					t.Fatal("extra call")
				}
				status := tc.statuses[calls]
				calls++
				return reply(status, valid), nil
			}), time.Now)
			got, err := c.Rate(t.Context(), Request{})
			if !errors.Is(err, tc.want) || calls != tc.calls {
				t.Fatalf("advice = %+v, error = %v, calls = %d", got, err, calls)
			}
			if err == nil && got.Tier != contract.TierUncertain {
				t.Fatalf("tier = %q, want %q", got.Tier, contract.TierUncertain)
			}
		})
	}
	calls := 0
	c := newClient(t, config(systemOneAPI), doFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New(stubKey + " private prompt")
	}), time.Now)
	_, err := c.Rate(t.Context(), Request{CurrentRequest: "private prompt"})
	if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), stubKey) || strings.Contains(err.Error(), "private prompt") || calls != 1 {
		t.Fatalf("error = %v, calls = %d", err, calls)
	}
}

func TestContext(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		cancel         bool
		parentDeadline bool
	}{
		{"client timeout", false, false}, {"parent deadline", false, true}, {"parent cancel", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cfg := config(systemOneAPI)
				parent, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tc.parentDeadline {
					var stop context.CancelFunc
					parent, stop = context.WithTimeout(parent, 80*time.Millisecond)
					defer stop()
				} else if !tc.cancel {
					cfg.TimeoutMS = 80
				}
				calls := 0
				c := newClient(t, cfg, doFunc(func(r *http.Request) (*http.Response, error) {
					calls++
					if tc.cancel {
						cancel()
					}
					<-r.Context().Done()
					return reply(503, ""), nil
				}), time.Now)
				start := time.Now()
				wantElapsed := 80 * time.Millisecond
				_, err := c.Rate(parent, Request{})
				cause := context.DeadlineExceeded
				if tc.cancel {
					cause = context.Canceled
					wantElapsed = 0
				}
				if !errors.Is(err, ErrUnavailable) || !errors.Is(err, cause) || calls != 1 || time.Since(start) != wantElapsed {
					t.Fatalf("error = %v, calls = %d, elapsed = %v", err, calls, time.Since(start))
				}
			})
		})
	}
}

func TestBreaker(t *testing.T) {
	var seconds atomic.Int64
	now := func() time.Time { return time.Unix(seconds.Load(), 0) }
	var calls atomic.Int64
	var mode atomic.Int64
	entered, release := make(chan struct{}), make(chan struct{})
	c := newClient(t, config(systemOneAPI), doFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		switch mode.Load() {
		case 1:
			return reply(200, "malformed"), nil
		case 2:
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
			return reply(200, valid), nil
		case 3:
			return reply(200, valid), nil
		default:
			return reply(401, ""), nil
		}
	}), now)
	call := func(want error) {
		t.Helper()
		_, err := c.Rate(t.Context(), Request{})
		if !errors.Is(err, want) {
			t.Fatalf("error=%v want %v", err, want)
		}
	}
	for range 5 {
		call(ErrUnavailable)
		seconds.Add(11)
	}
	for range 4 {
		call(ErrUnavailable)
	}
	mode.Store(1)
	call(ErrMalformed)
	call(ErrUnavailable)
	if n := calls.Load(); n != 10 {
		t.Fatalf("calls after opening = %d", n)
	}
	seconds.Add(5)
	call(ErrMalformed)
	call(ErrUnavailable)
	if n := calls.Load(); n != 11 {
		t.Fatalf("calls after failed probe = %d", n)
	}
	seconds.Add(5)
	mode.Store(2)
	done := make(chan error, 1)
	go func() { _, err := c.Rate(t.Context(), Request{}); done <- err }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("probe did not start")
	}
	for range 5 {
		call(ErrUnavailable)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mode.Store(3)
	call(nil)
	if n := calls.Load(); n != 13 {
		t.Fatalf("calls after successful probe = %d", n)
	}
}

func TestConfigAndRedirect(t *testing.T) {
	for _, endpoint := range []string{"https://outside.invalid/api", "http://127.0.0.1@outside.invalid/"} {
		cfg := config(ollamaAPI)
		cfg.Endpoint = endpoint
		if _, err := New(cfg, Deps{HTTP: http.DefaultClient, Now: time.Now}); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("accepted %s", endpoint)
		}
	}
	cfg := config(systemOneAPI)
	cfg.Key = nil
	c := newClient(t, cfg, doFunc(func(*http.Request) (*http.Response, error) { t.Fatal("request without key"); return nil, nil }), time.Now)
	if _, err := c.Rate(t.Context(), Request{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing key: %v", err)
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("followed redirect"); w.WriteHeader(200) }))
	defer target.Close()
	for _, status := range []int{http.StatusFound, http.StatusSeeOther} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL, status)
			}))
			defer source.Close()
			cfg := config(systemOneAPI)
			cfg.Endpoint = source.URL
			c := newClient(t, cfg, source.Client(), time.Now)
			if _, err := c.Rate(t.Context(), Request{}); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("redirect: %v", err)
			}
		})
	}
}
