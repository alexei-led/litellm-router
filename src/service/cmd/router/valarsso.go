package main

import (
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"syscall"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

const (
	valarSecretName    = "VALAR_API_KEY" // #nosec G101 -- This is a credential prefix, not a credential.
	valarSSOFileEnv    = "VALAR_SSO_FILE"
	valarOrigin        = "https://api.valarhq.ai"
	valarTokenPrefix   = "vlrsso_"
	maxValarFileBytes  = 1 << 20  // The claude-proxy cap for the Valar CLI config.
	maxValarTokenBytes = 16 << 10 // The claude-proxy cap for a secret value.
)

// valarSSO supplies the Valar classifier secret from the Valar CLI sign-in file
// when that file holds an active sign-in. It reads the file on change only, so
// a new `valar login` takes effect without a restart, and it never copies it.
type valarSSO struct {
	path string
	log  *slog.Logger

	mu      sync.Mutex
	version fileVersion
	hasFile bool
	value   string
	ok      bool
	lastLog string
}

type fileVersion struct {
	ino   uint64
	size  int64
	mtime int64
}

func (v fileVersion) String() string {
	return fmt.Sprintf("%d:%d:%d", v.ino, v.size, v.mtime)
}

type valarConfig struct {
	APIKey   string `json:"api_key"`
	Endpoint string `json:"endpoint"`
	Ended    string `json:"sso_ended_at"`
}

// newValarSSO returns nil when no path is set, which leaves the feature off.
func newValarSSO(path string, logger *slog.Logger) *valarSSO {
	if path == "" {
		return nil
	}
	return &valarSSO{path: path, log: logger}
}

// valarSecret resolves VALAR_API_KEY from the sign-in file first and the
// environment second. Other secret names go straight to the environment.
func valarSecret(env func(string) (string, bool), sso *valarSSO) func(string) (string, bool) {
	return func(name string) (string, bool) {
		if sso != nil && name == valarSecretName {
			if token, ok := sso.token(); ok {
				return token, true
			}
		}
		return env(name)
	}
}

// token re-reads the file only when its inode, size or mtime changes. A rejected
// state is cached the same way, so its reason is logged once per change.
func (v *valarSSO) token() (string, bool) {
	if v == nil {
		return "", false
	}
	v.mu.Lock()
	defer v.mu.Unlock()

	info, err := os.Lstat(v.path) // #nosec G703 -- The sign-in path is set by the operator, not by a request.
	if err != nil {
		v.observe(fileVersion{}, false, "", false, "missing", "the file is missing or unreadable")
		return "", false
	}
	version, versioned := versionOf(info)
	if versioned && v.hasFile && v.version == version {
		return v.value, v.ok
	}
	key := ""
	if versioned {
		key = version.String()
	}
	if info.Mode()&os.ModeSymlink != 0 {
		v.observe(version, versioned, "", false, key, "not a regular file (symlink)")
		return "", false
	}
	if !info.Mode().IsRegular() {
		v.observe(version, versioned, "", false, key, "not a regular file")
		return "", false
	}
	token, ok, reason := v.read()
	v.observe(version, versioned, token, ok, key, reason)
	return token, ok
}

// observe stores the state and logs a new one. Log lines name the reason only:
// neither the file contents nor the token can reach a log record.
func (v *valarSSO) observe(version fileVersion, versioned bool, token string, ok bool, key, reason string) {
	v.version, v.value, v.ok = version, token, ok
	v.hasFile = versioned
	if key != "" && key == v.lastLog {
		return
	}
	v.lastLog = key
	if v.log == nil {
		return
	}
	if ok {
		v.log.Info("using the Valar CLI sign-in for VALAR_API_KEY")
		return
	}
	v.log.Warn("not using the Valar CLI sign-in", "reason", reason)
}

// read validates the sign-in after reading a complete, stable file.
func (v *valarSSO) read() (string, bool, string) {
	raw, err := readSecretFile(v.path, maxValarFileBytes, false)
	if err != nil {
		return "", false, err.Error()
	}
	cfg, err := contract.DecodeOpen[valarConfig](raw)
	if err != nil {
		return "", false, "the file is not valid JSON"
	}
	if cfg.Ended != "" {
		return "", false, "the sign-in has ended"
	}
	if cfg.Endpoint != "" && !valarEndpoint(cfg.Endpoint) {
		return "", false, "the sign-in names an unexpected endpoint"
	}
	switch {
	case !strings.HasPrefix(cfg.APIKey, valarTokenPrefix) || len(cfg.APIKey) == len(valarTokenPrefix):
		return "", false, "the file does not hold a Valar sign-in"
	case len(cfg.APIKey) > maxValarTokenBytes:
		return "", false, "the sign-in token is too long"
	case !valarTokenShape(cfg.APIKey):
		return "", false, "the sign-in token has an invalid shape"
	}
	return cfg.APIKey, true, ""
}

func versionOf(info os.FileInfo) (fileVersion, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileVersion{}, false
	}
	return fileVersion{ino: uint64(st.Ino), size: info.Size(), mtime: info.ModTime().UnixNano()}, true
}

// valarEndpoint accepts the origin and the /v1 form, each with an optional
// trailing slash; an empty endpoint defers to the CLI default.
func valarEndpoint(endpoint string) bool {
	endpoint = strings.TrimSuffix(endpoint, "/")
	return endpoint == valarOrigin || endpoint == valarOrigin+"/v1"
}

// valarTokenShape applies claude-proxy's rule: printable ASCII only, no space
// and no comma, so the token cannot break the Authorization header.
func valarTokenShape(token string) bool {
	for _, ch := range token {
		if ch <= 0x20 || ch >= 0x7f || ch == ',' {
			return false
		}
	}
	return true
}
