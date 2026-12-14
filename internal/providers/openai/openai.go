// Package openai is the passthrough provider for the OpenAI Responses API.
package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"

	"github.com/Enforc3rr/agent-proxy/internal/plugin"
	"github.com/Enforc3rr/agent-proxy/internal/providers/sse"
)

func init() {
	plugin.Register("openai", func(name string, s plugin.Settings) (plugin.Provider, error) {
		return &Provider{
			name:   name,
			keyEnv: s.String("api_key_env", "OPENAI_API_KEY"),
			base:   strings.TrimRight(s.String("base_url", "https://api.openai.com"), "/"),
			client: sse.NewClient(),
		}, nil
	})
}

// Provider forwards OpenAI Responses requests upstream.
type Provider struct {
	name, keyEnv, base string
	client             *http.Client
}

func (p *Provider) Name() string         { return p.name }
func (p *Provider) Kind() string         { return plugin.KindAPI }
func (p *Provider) Wires() []plugin.Wire { return []plugin.Wire{plugin.WireOpenAIResponses} }
func (p *Provider) MultiUser() bool      { return true }
func (p *Provider) Close() error         { p.client.CloseIdleConnections(); return nil }

type usage struct {
	In      int64 `json:"input_tokens"`
	Out     int64 `json:"output_tokens"`
	Details struct {
		Cached int64 `json:"cached_tokens"`
	} `json:"input_tokens_details"`
}

func (u usage) plugin() plugin.Usage {
	return plugin.Usage{InputTokens: max(u.In-u.Details.Cached, 0), OutputTokens: u.Out, CacheReadTokens: u.Details.Cached}
}

func (p *Provider) Serve(ctx context.Context, req *plugin.Request, w http.ResponseWriter) (plugin.Usage, error) {
	key := os.Getenv(p.keyEnv)
	if key == "" {
		sse.WriteError(w, plugin.WireOpenAIResponses, http.StatusInternalServerError, "provider "+p.name+": env "+p.keyEnv+" is not set")
		return plugin.Usage{}, os.ErrNotExist
	}
	url := p.base + req.Path
	if req.Query != "" {
		url += "?" + req.Query
	}
	hdr := sse.ForwardHeader(req.Header)
	hdr.Set("Authorization", "Bearer "+key)
	body := sse.RewriteModel(req.Body, req.Model)

	var cur usage
	err := sse.Do(ctx, p.client, plugin.WireOpenAIResponses, url, hdr, body, w, false, func(ev sse.Event) {
		var d struct {
			Type     string `json:"type"`
			Response struct {
				Usage *usage `json:"usage"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(ev.Data), &d) == nil && d.Type == "response.completed" && d.Response.Usage != nil {
			cur = *d.Response.Usage
		}
	}, func(b []byte) {
		var d struct {
			Usage *usage `json:"usage"`
		}
		if json.Unmarshal(b, &d) == nil && d.Usage != nil {
			cur = *d.Usage
		}
	})
	return cur.plugin(), err
}
