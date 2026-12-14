package tui

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Enforc3rr/agent-proxy/internal/gateway"
	_ "github.com/Enforc3rr/agent-proxy/internal/providers/all"
)

// serverCtl runs the gateway in-process.
type serverCtl struct {
	env      *Env
	mu       sync.Mutex
	srv      *http.Server
	gw       *gateway.Server
	requests atomic.Int64
	running  bool
	err      string
	busy     bool
}

func newServerCtl(env *Env) *serverCtl { return &serverCtl{env: env} }

func (c *serverCtl) Running() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running
}

// Start binds the listen address and serves in the background.
func (c *serverCtl) Start() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running || c.gw != nil {
		return nil
	}
	cfg := c.env.Cfg
	provs, err := gateway.BuildProviders(cfg)
	if err != nil {
		return err
	}
	gw, err := gateway.New(cfg, c.env.St, provs)
	if err != nil {
		for _, p := range provs {
			p.Close()
		}
		return err
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		gw.Close()
		return err
	}
	h := gw.Handler()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			c.requests.Add(1)
		}
		h.ServeHTTP(w, r)
	}), ReadHeaderTimeout: 10 * time.Second}
	c.srv, c.gw, c.running = srv, gw, true
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			c.mu.Lock()
			c.err = err.Error()
			var gw *gateway.Server
			if c.srv == srv {
				gw = c.gw
				c.srv, c.gw, c.running = nil, nil, false
			}
			c.mu.Unlock()
			if gw != nil {
				gw.Close()
			}
		}
	}()
	return nil
}

// Stop shuts the server down gracefully.
func (c *serverCtl) Stop() {
	c.mu.Lock()
	srv, gw := c.srv, c.gw
	c.srv, c.gw, c.running = nil, nil, false
	c.mu.Unlock()
	if srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		srv.Close()
	}
	gw.Close()
}

// probe reports whether something answers /healthz on the listen address.
func probe(addr string) bool {
	cl := &http.Client{Timeout: 400 * time.Millisecond}
	resp, err := cl.Get("http://" + addr + "/healthz")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == 200
}

type serverMsg struct{ external bool }

// serverOpMsg reports a finished Start or Stop.
type serverOpMsg struct{ err error }

type serverScreen struct {
	env      *Env
	external bool
	err      string
	busy     bool
}

func newServer(env *Env) *serverScreen { return &serverScreen{env: env} }

func (s *serverScreen) Capturing() bool { return false }
func (s *serverScreen) Help() string    { return "s:start/stop the gateway in this process" }

func (s *serverScreen) Load() tea.Cmd {
	addr, ctl := s.env.Cfg.Listen, s.env.Srv
	return func() tea.Msg {
		if ctl.Running() {
			return serverMsg{}
		}
		return serverMsg{external: probe(addr)}
	}
}

func (s *serverScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	switch m := msg.(type) {
	case serverMsg:
		s.external = m.external
	case serverOpMsg:
		s.busy = false
		if m.err != nil {
			s.err = m.err.Error()
		}
		return s, s.Load()
	case tea.KeyMsg:
		if m.String() == "s" && !s.busy {
			s.err = ""
			ctl := s.env.Srv
			if ctl.Running() {
				s.busy = true
				return s, func() tea.Msg { ctl.Stop(); return serverOpMsg{} }
			} else if s.external {
				s.err = "something is already serving on " + s.env.Cfg.Listen + "; stop it first to run it from here"
			} else {
				s.busy = true
				return s, func() tea.Msg { return serverOpMsg{ctl.Start()} }
			}
		}
	}
	return s, nil
}

func (s *serverScreen) View(w, h int) string {
	ctl := s.env.Srv
	state := dimSt.Render("stopped")
	switch {
	case ctl.Running():
		state = okSt.Render("running in this process")
	case s.external:
		state = warnSt.Render("already running elsewhere (detected via /healthz); not controlled here")
	}
	out := fmt.Sprintf("%s\n\nstatus       %s\nlisten       %s\npublic_url   %s\nrequests     %d (since this UI started the server)\nconfig       %s\ndb           %s\n",
		titleSt.Render("Gateway"), state, s.env.Cfg.Listen, s.env.Cfg.PublicURL, ctl.requests.Load(), s.env.CfgPath, s.env.Cfg.DB)
	ctl.mu.Lock()
	e := ctl.err
	ctl.mu.Unlock()
	if e != "" {
		out += "\n" + errSt.Render("server error: "+e)
	}
	if s.err != "" {
		out += "\n" + errSt.Render("error: "+s.err)
	}
	return out
}
