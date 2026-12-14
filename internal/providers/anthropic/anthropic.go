// Package anthropic is the passthrough provider for the Anthropic Messages API.
package anthropic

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
	plugin.Register("anthropic", func(name string, s plugin.Settings) (plugin.Provider, error) {
		return &Provider{
			name:   name,
			keyEnv: s.String("api_key_env", "ANTHROPIC_API_KEY"),
			base:   strings.TrimRight(s.String("base_url", "https://api.anthropic.com"), "/"),
			client: sse.NewClient(),
		}, nil
	})
}

// Provider forwards Anthropic requests upstream.
type Provider struct {
	name, keyEnv, base string
	client             *http.Client
}

func (p *Provider) Name() string         { return p.name }
func (p *Provider) Kind() string         { return plugin.KindAPI }
func (p *Provider) Wires() []plugin.Wire { return []plugin.Wire{plugin.WireAnthropic} }
func (p *Provider) MultiUser() bool      { return true }
func (p *Provider) Close() error         { p.client.CloseIdleConnections(); return nil }

type usage struct {
	In          int64 `json:"input_tokens"`
	Out         int64 `json:"output_tokens"`
	CacheRead   int64 `json:"cache_read_input_tokens"`
	CacheCreate int64 `json:"cache_creation_input_tokens"`
}

func (u usage) plugin() plugin.Usage {
	return plugin.Usage{InputTokens: u.In, OutputTokens: u.Out, CacheReadTokens: u.CacheRead, CacheWriteTokens: u.CacheCreate}
}

func (p *Provider) Serve(ctx context.Context, req *plugin.Request, w http.ResponseWriter) (plugin.Usage, error) {
	key := os.Getenv(p.keyEnv)
	if key == "" {
		sse.WriteError(w, plugin.WireAnthropic, http.StatusInternalServerError, "provider "+p.name+": env "+p.keyEnv+" is not set")
		return plugin.Usage{}, os.ErrNotExist
	}
	url := p.base + req.Path
	if req.Query != "" {
		url += "?" + req.Query
	}
	hdr := sse.ForwardHeader(req.Header)
	hdr.Set("x-api-key", key)
	body := sse.RewriteModel(req.Body, req.Model)

	var cur usage
	count := strings.HasSuffix(req.Path, "/count_tokens")
	err := sse.Do(ctx, p.client, plugin.WireAnthropic, url, hdr, body, w, false, func(ev sse.Event) {
		var d struct {
			Type    string `json:"type"`
			Message struct {
				Usage *usage `json:"usage"`
			} `json:"message"`
			Usage *usage `json:"usage"`
		}
		if json.Unmarshal([]byte(ev.Data), &d) != nil {
			return
		}
		switch d.Type {
		case "message_start":
			if d.Message.Usage != nil {
				cur = *d.Message.Usage
			}
		case "message_delta":
			if u := d.Usage; u != nil {
				if u.Out > 0 {
					cur.Out = u.Out
				}
				if u.In > 0 {
					cur.In = u.In
				}
				if u.CacheRead > 0 {
					cur.CacheRead = u.CacheRead
				}
				if u.CacheCreate > 0 {
					cur.CacheCreate = u.CacheCreate
				}
			}
		}
	}, func(b []byte) {
		var d struct {
			Usage *usage `json:"usage"`
		}
		if json.Unmarshal(b, &d) == nil && d.Usage != nil {
			cur = *d.Usage
		}
	})
	if count {
		return plugin.Usage{}, err
	}
	return cur.plugin(), err
}
