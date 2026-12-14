// Package plugin defines the contract between the gateway core and upstream
// providers. A provider is either an "api" plugin (holds an upstream API key and
// passes requests through) or a "session" plugin (drives a running agent CLI and
// exposes it as an API). Providers register a factory from init(); the gateway
// builds them from the config file.
package plugin

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"sync"
)

// Wire is a downstream API format the gateway serves.
type Wire string

const (
	// WireAnthropic is the Anthropic Messages API (POST /v1/messages), used by Claude Code.
	WireAnthropic Wire = "anthropic"
	// WireOpenAIResponses is the OpenAI Responses API (POST /v1/responses), used by Codex.
	WireOpenAIResponses Wire = "openai-responses"
	// WireGemini is the Gemini generateContent API (POST /v1beta/models/{model}:generateContent
	// and :streamGenerateContent), used by Gemini CLI (GOOGLE_GEMINI_BASE_URL) and OpenCode.
	WireGemini Wire = "gemini"
)

// Kind of provider.
const (
	KindAPI     = "api"
	KindSession = "session"
)

// Usage is what one request consumed upstream. The gateway prices it.
type Usage struct {
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
}

// Total returns all tokens counted against token limits.
func (u Usage) Total() int64 {
	return u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens
}

// Request is one downstream call, already authenticated and authorised by the gateway.
// Header has the downstream credentials (Authorization, x-api-key, x-goog-api-key,
// key query param) removed; providers add their own.
type Request struct {
	Wire   Wire
	Model  string      // upstream model id (after alias resolution)
	Path   string      // downstream path, e.g. /v1/messages, /v1/messages/count_tokens
	Query  string      // raw query string with any key= param removed
	Header http.Header // headers to forward (anthropic-version, anthropic-beta, content-type, ...)
	Body   []byte      // request body; for Gemini the model is in Path
	Stream bool
	UserID string // gateway user, for logging/session separation only
}

// Provider serves requests for a set of models.
type Provider interface {
	// Name is the instance name from config (e.g. "anthropic-main").
	Name() string
	// Kind is KindAPI or KindSession.
	Kind() string
	// Wires lists the downstream formats this provider can answer.
	Wires() []Wire
	// MultiUser reports whether the upstream's terms allow serving several people
	// from one credential. The gateway refuses to grant a provider with
	// MultiUser()==false to more than one user.
	MultiUser() bool
	// Serve answers req by writing status, headers and body (streaming as it goes,
	// flushing each SSE event) to w, and returns the usage it observed. A non-nil
	// error after headers were written is only logged.
	Serve(ctx context.Context, req *Request, w http.ResponseWriter) (Usage, error)
	// Close releases resources (session processes, idle connections).
	Close() error
}

// Settings is the provider's "settings" map from the config file.
type Settings map[string]any

// String returns a string setting or def.
func (s Settings) String(key, def string) string {
	if v, ok := s[key].(string); ok && v != "" {
		return v
	}
	return def
}

// Factory builds a provider instance.
type Factory func(name string, settings Settings) (Provider, error)

var (
	mu        sync.RWMutex
	factories = map[string]Factory{}
)

// Register makes a provider type available to the config file. Call from init().
func Register(typ string, f Factory) {
	mu.Lock()
	defer mu.Unlock()
	if _, dup := factories[typ]; dup {
		panic("plugin: duplicate provider type " + typ)
	}
	factories[typ] = f
}

// New builds a provider of the given registered type.
func New(typ, name string, settings Settings) (Provider, error) {
	mu.RLock()
	f, ok := factories[typ]
	mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown provider type %q (known: %v)", typ, Types())
	}
	return f(name, settings)
}

// Types lists registered provider types.
func Types() []string {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]string, 0, len(factories))
	for t := range factories {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}
