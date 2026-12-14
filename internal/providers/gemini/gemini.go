// Package gemini is the passthrough provider for the Gemini generateContent API.
package gemini

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strings"

	"github.com/Enforc3rr/agent-proxy/internal/plugin"
	"github.com/Enforc3rr/agent-proxy/internal/providers/sse"
)

func init() {
	plugin.Register("gemini", func(name string, s plugin.Settings) (plugin.Provider, error) {
		return &Provider{
			name:   name,
			keyEnv: s.String("api_key_env", "GEMINI_API_KEY"),
			base:   strings.TrimRight(s.String("base_url", "https://generativelanguage.googleapis.com"), "/"),
			client: sse.NewClient(),
		}, nil
	})
}

// Provider forwards Gemini requests upstream.
type Provider struct {
	name, keyEnv, base string
	client             *http.Client
}

func (p *Provider) Name() string         { return p.name }
func (p *Provider) Kind() string         { return plugin.KindAPI }
func (p *Provider) Wires() []plugin.Wire { return []plugin.Wire{plugin.WireGemini} }
func (p *Provider) MultiUser() bool      { return true }
func (p *Provider) Close() error         { p.client.CloseIdleConnections(); return nil }

type meta struct {
	Prompt   int64 `json:"promptTokenCount"`
	Cand     int64 `json:"candidatesTokenCount"`
	Thoughts int64 `json:"thoughtsTokenCount"`
	Cached   int64 `json:"cachedContentTokenCount"`
}

func (m meta) plugin() plugin.Usage {
	return plugin.Usage{InputTokens: max(m.Prompt-m.Cached, 0), OutputTokens: m.Cand + m.Thoughts, CacheReadTokens: m.Cached}
}

var modelInPath = regexp.MustCompile(`(/models/)([^/:?]+)`)

func rewritePath(path, model string) string {
	if model == "" {
		return path
	}
	return modelInPath.ReplaceAllString(path, "${1}"+model)
}

func (p *Provider) Serve(ctx context.Context, req *plugin.Request, w http.ResponseWriter) (plugin.Usage, error) {
	key := os.Getenv(p.keyEnv)
	if key == "" {
		sse.WriteError(w, plugin.WireGemini, http.StatusInternalServerError, "provider "+p.name+": env "+p.keyEnv+" is not set")
		return plugin.Usage{}, os.ErrNotExist
	}
	url := p.base + rewritePath(req.Path, req.Model)
	if req.Query != "" {
		url += "?" + req.Query
	}
	hdr := sse.ForwardHeader(req.Header)
	hdr.Set("x-goog-api-key", key)

	var cur meta
	grab := func(b []byte) {
		var d struct {
			U *meta `json:"usageMetadata"`
		}
		if json.Unmarshal(b, &d) == nil && d.U != nil {
			cur = *d.U
		}
	}
	err := sse.Do(ctx, p.client, plugin.WireGemini, url, hdr, req.Body, w, func(ev sse.Event) {
		grab([]byte(ev.Data))
	}, func(b []byte) {
		if strings.HasPrefix(strings.TrimSpace(string(b)), "[") { // non-SSE stream: array of chunks
			var arr []json.RawMessage
			if json.Unmarshal(b, &arr) == nil {
				for _, c := range arr {
					grab(c)
				}
			}
			return
		}
		grab(b)
	})
	return cur.plugin(), err
}
