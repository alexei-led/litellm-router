package catalog

import (
	"math"
	"strings"
	"time"
	"unicode"
)

const (
	APISystemOne = "system-one"
	APIOllama    = "ollama"
	clefPrefix   = "https://api.cloudflare.com/client/v4/accounts/"
	maxTimeoutMS = int(min(math.MaxInt, math.MaxInt64/int64(time.Millisecond)))
	clefPath     = "/ai/run/@cf/cloudflare/"
)

type ClassifierConfig struct {
	Active                                           *string
	Clients                                          map[string]ClientConfig
	DeadlineMS, TimeoutMS, RecentTurns, MaxTextChars int
}

type ClientConfig struct {
	API, Endpoint, Model string
	Key                  *string
	TimeoutMS            int
}

func (c ClassifierConfig) clone() ClassifierConfig {
	c.Active = copyPtr(c.Active)
	clients := make(map[string]ClientConfig, len(c.Clients))
	for id, entry := range c.Clients {
		entry.Key = copyPtr(entry.Key)
		clients[id] = entry
	}
	c.Clients = clients
	return c
}

// G2 §3 and AD-55: Clef templates belong to the approval table only;
// a tenant must supply an account-specific endpoint to configure them.
func approvedClients() map[string]ClientConfig {
	jevKey, clefKey, valarKey := "TYPESAFE_API_KEY", "CLOUDFLARE_API_TOKEN", "VALAR_API_KEY"
	return map[string]ClientConfig{
		"jev":            {APISystemOne, "https://api.typesafe.ai/v1/systemone", "jev-1.14.0", &jevKey, 1500},
		"clef":           {APISystemOne, clefPrefix + "{account}" + clefPath + "clef", "clef", &clefKey, 3000},
		"clef-flash":     {APISystemOne, clefPrefix + "{account}" + clefPath + "clef-flash", "clef-flash", &clefKey, 3000},
		"clef-omni":      {APISystemOne, clefPrefix + "{account}" + clefPath + "clef-omni", "clef-omni", &clefKey, 3000},
		"valar-joey":     {APISystemOne, "https://api.valarhq.ai/v1/decisions", "joey-1", &valarKey, 3000},
		"valar-elephant": {APISystemOne, "https://api.valarhq.ai/v1/decisions", "elephant-1", &valarKey, 3000},
		"ollama":         {APIOllama, "http://127.0.0.1:11434/api/chat", "qwen3.5:9b", nil, 5000},
	}
}

func defaultClients() map[string]ClientConfig {
	c := approvedClients()
	for id, x := range c {
		if strings.Contains(x.Endpoint, "{account}") {
			delete(c, id)
		}
	}
	return c
}

func approvedEndpoint(endpoint, approved string) bool {
	if !strings.Contains(approved, "{account}") {
		return endpoint == approved
	}
	prefix, suffix, _ := strings.Cut(approved, "{account}")
	segment, ok := strings.CutPrefix(endpoint, prefix)
	if !ok {
		return false
	}
	segment, ok = strings.CutSuffix(segment, suffix)
	// A single URL segment, not a delimiter, escape or dot path.
	return ok && segment != "" && segment != "." && segment != ".." && !strings.ContainsAny(segment, "/\\%?#{}") && !strings.ContainsFunc(segment, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

// Admission ultimately uses exact approved endpoints. This check separates URL
// shape errors from unapproved clients without opening a URL or using network APIs.
func endpointShape(s string) (valid, loopback bool) {
	scheme, rest, ok := strings.Cut(s, "://")
	if !ok || strings.ContainsAny(s, "{}<>\\") || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false, false
	}
	authority, _, _ := strings.Cut(rest, "/")
	if authority == "" || strings.ContainsAny(authority, "@?#") {
		return false, false
	}
	host := authority
	if strings.HasPrefix(host, "[") {
		end := strings.IndexByte(host, ']')
		if end < 0 {
			return false, false
		}
		host = host[:end+1]
	} else {
		host, _, _ = strings.Cut(host, ":")
	}
	loopback = host == "127.0.0.1" || host == "localhost" || host == "[::1]"
	return host != "" && (scheme == "https" || scheme == "http" && loopback), loopback
}

func secretName(s string) bool {
	if s == "" || len(s) > 128 || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	for _, p := range []string{"sk-", "ghp_", "github_pat_", "AKIA", "ASIA", "xoxb-", "xoxp-"} {
		if strings.HasPrefix(s, p) {
			return false
		}
	}
	return true
}

func parseClassifier(o object, c ClassifierConfig) ClassifierConfig {
	field(o, "deadlineMs", false, &c.DeadlineMS, intRange(1, maxTimeoutMS))
	field(o, "recentTurns", false, &c.RecentTurns, intRange(0, 6))
	field(o, "maxTextChars", false, &c.MaxTextChars, intRange(1, 1200))
	field(o, "timeoutMs", false, &c.TimeoutMS, intRange(1, maxTimeoutMS))
	o.child("active", false, func(path string, v any) {
		if v != nil {
			s := identifier[string](o.d, path, v)
			c.Active = &s
		}
	})
	o.child("clients", false, func(path string, v any) {
		approved := approvedClients()
		for id, x := range o.d.object(path, v).fields {
			p := at(path, id)
			identifier[string](o.d, p, id)
			c.Clients[id] = parseClient(o.d.object(p, x), approved)
		}
	})
	if c.Active != nil && *c.Active != "" {
		if x, ok := c.Clients[*c.Active]; !ok {
			o.d.fault(at(o.path, "active"), "not in classifier.clients")
		} else if c.TimeoutMS == 0 {
			c.TimeoutMS = x.TimeoutMS
		} else if x.TimeoutMS > 0 && c.TimeoutMS > x.TimeoutMS {
			o.d.fault(at(o.path, "timeoutMs"), "exceeds active client timeout")
		}
	}
	o.finish()
	return c
}

func parseClient(o object, approved map[string]ClientConfig) ClientConfig {
	var c ClientConfig
	field(o, "api", true, &c.API, enumValue(func(s string) bool { return s == APISystemOne || s == APIOllama }))
	field(o, "endpoint", true, &c.Endpoint, identifier[string])
	field(o, "model", true, &c.Model, identifier[string])
	field(o, "timeoutMs", true, &c.TimeoutMS, intRange(1, maxTimeoutMS))
	valid, loopback := endpointShape(c.Endpoint)
	if c.Endpoint != "" && !valid {
		o.d.fault(at(o.path, "endpoint"), "expected full HTTPS or loopback HTTP URL without placeholders")
	}
	o.child("key", true, func(path string, v any) {
		if v == nil {
			if !loopback {
				o.d.fault(path, "null key requires loopback endpoint")
			}
			return
		}
		s := checked(stringValue[string], secretName, "expected secret name, not a token")(o.d, path, v)
		c.Key = &s
	})
	o.finish()
	for _, a := range approved {
		if c.API == a.API && c.Model == a.Model && approvedEndpoint(c.Endpoint, a.Endpoint) {
			if c.TimeoutMS > a.TimeoutMS {
				o.d.fault(at(o.path, "timeoutMs"), "exceeds approved client timeout (G2 §3)")
			}
			return c
		}
	}
	if c.API != "" && c.Model != "" && valid {
		o.d.fault(o.path, "not an approved classifier client (G2 §3)")
	}
	return c
}
