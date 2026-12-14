package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Enforc3rr/agent-proxy/internal/admin"
)

type providersScreen struct {
	env  *Env
	rows []admin.ProviderRow
	err  string
}

type providersMsg struct {
	rows []admin.ProviderRow
	err  error
}

func newProviders(env *Env) *providersScreen { return &providersScreen{env: env} }

func (s *providersScreen) Capturing() bool { return false }
func (s *providersScreen) Help() string    { return "read-only: edit agentproxy.yaml and restart" }

func (s *providersScreen) Load() tea.Cmd {
	cfg := s.env.Cfg
	return func() tea.Msg {
		rows, err := admin.Providers(cfg)
		return providersMsg{rows, err}
	}
}

func (s *providersScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	if m, ok := msg.(providersMsg); ok {
		s.rows = m.rows
		s.err = ""
		if m.err != nil {
			s.err = m.err.Error()
		}
	}
	return s, nil
}

func (s *providersScreen) View(w, h int) string {
	var b strings.Builder
	b.WriteString(headerSt.Render(fmt.Sprintf("%-16s %-10s %-8s %-6s %s", "NAME", "TYPE", "KIND", "MULTI", "API KEY ENV")) + "\n")
	for _, r := range s.rows {
		env := "-"
		if r.EnvVar != "" {
			env = r.EnvVar + " " + errSt.Render("missing")
			if r.EnvSet {
				env = r.EnvVar + " " + okSt.Render("set")
			}
		}
		fmt.Fprintf(&b, "%-16s %-10s %-8s %-6v %s\n", trunc(r.Name, 16), r.Type, r.Kind, r.MultiUser, env)
		b.WriteString(dimSt.Render("  wires: "+orDash(strings.Join(r.Wires, ","))) + "\n")
		for _, m := range s.env.Cfg.Models {
			if m.Provider == r.Name {
				p := m.Price
				fmt.Fprintf(&b, "  %-26s in %g  out %g  cache r/w %g/%g\n", trunc(m.Name, 26), p.Input, p.Output, p.CacheRead, p.CacheWrite)
			}
		}
		if !r.MultiUser {
			b.WriteString(warnSt.Render("  single-user: at most one enabled user may reach this provider") + "\n")
		}
	}
	for _, wn := range s.env.Cfg.Warnings() {
		b.WriteString(warnSt.Render("warning: "+wn) + "\n")
	}
	if s.err != "" {
		b.WriteString(errSt.Render("error: " + s.err))
	}
	return b.String()
}
