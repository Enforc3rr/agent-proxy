// Package session is the provider that fronts an external adapter process
// (a driven agent CLI) speaking JSON lines, exposed as Anthropic or OpenAI
// Responses APIs. Text only; tools are ignored.
package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/Enforc3rr/agent-proxy/internal/plugin"
	"github.com/Enforc3rr/agent-proxy/internal/providers/sse"
)

func init() {
	plugin.Register("session", func(name string, s plugin.Settings) (plugin.Provider, error) {
		cmd := s.String("command", "")
		if cmd == "" {
			return nil, errors.New("session provider " + name + ": settings.command is required")
		}
		p := &Provider{name: name, command: cmd, args: strings.Fields(s.String("args", "")), envNames: splitNames(s.String("env", "")),
			cfgMulti: strings.EqualFold(s.String("multi_user", "false"), "true")}
		if _, err := p.get(); err != nil {
			return nil, err
		}
		return p, nil
	})
}

// Provider multiplexes requests over one adapter process.
type Provider struct {
	name, command  string
	args, envNames []string
	cfgMulti       bool

	mu        sync.Mutex
	cur       *proc
	closed    bool
	helloMult bool
}

func (p *Provider) Name() string { return p.name }
func (p *Provider) Kind() string { return plugin.KindSession }
func (p *Provider) Wires() []plugin.Wire {
	return []plugin.Wire{plugin.WireAnthropic, plugin.WireOpenAIResponses}
}
func (p *Provider) MultiUser() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cfgMulti && p.helloMult
}

// Close kills the adapter this provider started.
func (p *Provider) Close() error {
	p.mu.Lock()
	p.closed = true
	c := p.cur
	p.cur = nil
	p.mu.Unlock()
	if c != nil {
		c.kill()
	}
	return nil
}

// get returns the running adapter, (re)starting it if needed.
func (p *Provider) get() (*proc, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, errors.New("provider closed")
	}
	if p.cur != nil && p.cur.alive() {
		return p.cur, nil
	}
	c, err := startProc(p.command, p.args, p.envNames)
	if err != nil {
		return nil, err
	}
	p.cur, p.helloMult = c, c.hello.MultiUser
	return c, nil
}

// chat is the wire-independent form of a request.
type chat struct {
	System   string
	Messages []map[string]string
}

func (p *Provider) Serve(ctx context.Context, req *plugin.Request, w http.ResponseWriter) (plugin.Usage, error) {
	var (
		ch  chat
		err error
	)
	switch req.Wire {
	case plugin.WireAnthropic:
		if strings.HasSuffix(req.Path, "/count_tokens") {
			return plugin.Usage{}, countTokens(req, w)
		}
		ch, err = parseAnthropic(req.Body)
	case plugin.WireOpenAIResponses:
		ch, err = parseResponses(req.Body)
	default:
		err = fmt.Errorf("session provider does not serve wire %s", req.Wire)
	}
	if err != nil {
		sse.WriteError(w, req.Wire, http.StatusBadRequest, err.Error())
		return plugin.Usage{}, err
	}
	pr, err := p.get()
	if err != nil {
		sse.WriteError(w, req.Wire, http.StatusBadGateway, "adapter unavailable: "+err.Error())
		return plugin.Usage{}, err
	}
	c, release, err := pr.send(map[string]any{
		"model": req.Model, "user": req.UserID, "system": ch.System, "messages": ch.Messages, "stream": req.Stream,
	})
	if err != nil {
		sse.WriteError(w, req.Wire, http.StatusBadGateway, err.Error())
		return plugin.Usage{}, err
	}
	defer release()
	// The adapter is always consumed to done/error, even if the client leaves,
	// so usage is returned (or estimated from the streamed text).
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sse.MaxUpstream)
	defer cancel()
	streamed := 0
	next := func() (msg, error) {
		for {
			if m, ok := c.pop(); ok {
				if m.Type == "delta" {
					streamed += len(m.Text)
				}
				return m, nil
			}
			select {
			case <-c.sig:
			case <-pr.dead:
				if m, ok := c.pop(); ok { // drain anything delivered just before exit
					return m, nil
				}
				return msg{}, errors.New("adapter exited")
			case <-dctx.Done():
				return msg{}, dctx.Err()
			}
		}
	}
	gw := &guardedWriter{ResponseWriter: w, ctx: ctx}
	var u plugin.Usage
	if req.Wire == plugin.WireAnthropic {
		u, err = serveAnthropic(req, gw, next)
	} else {
		u, err = serveResponses(req, gw, next)
	}
	if ctx.Err() != nil && u == (plugin.Usage{}) {
		u.OutputTokens = int64(streamed+3) / 4
	}
	return u, err
}

func splitNames(s string) []string {
	var out []string
	for _, n := range strings.Split(s, ",") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// guardedWriter drops writes once the client's context is cancelled.
type guardedWriter struct {
	http.ResponseWriter
	ctx context.Context
}

func (g *guardedWriter) Write(b []byte) (int, error) {
	if g.ctx.Err() != nil {
		return len(b), nil
	}
	return g.ResponseWriter.Write(b)
}

func (g *guardedWriter) WriteHeader(code int) {
	if g.ctx.Err() == nil {
		g.ResponseWriter.WriteHeader(code)
	}
}

func (g *guardedWriter) Flush() {
	if f, ok := g.ResponseWriter.(http.Flusher); ok && g.ctx.Err() == nil {
		f.Flush()
	}
}

func countTokens(req *plugin.Request, w http.ResponseWriter) error {
	ch, err := parseAnthropic(req.Body)
	if err != nil {
		sse.WriteError(w, req.Wire, http.StatusBadRequest, err.Error())
		return err
	}
	n := len(ch.System)
	for _, m := range ch.Messages {
		n += len(m["content"])
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"input_tokens": (n + 3) / 4})
	return nil
}
