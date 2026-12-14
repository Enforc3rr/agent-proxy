package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	bt "github.com/charmbracelet/bubbletea"

	"github.com/Enforc3rr/agent-proxy/internal/admin"
	"github.com/Enforc3rr/agent-proxy/internal/store"
)

type snippetsMsg struct{ users []*store.User }

type snippetsScreen struct {
	env    *Env
	users  []*store.User
	ui, hi int
	key    string
	entry  *textinput.Model
}

func newSnippets(env *Env) *snippetsScreen { return &snippetsScreen{env: env} }

func (s *snippetsScreen) Capturing() bool { return s.entry != nil }

func (s *snippetsScreen) Help() string {
	if s.entry != nil {
		return "paste key, enter:insert  esc:cancel"
	}
	return "left/right:user  up/down:harness  i:insert key  c:clear key"
}

func (s *snippetsScreen) Load() bt.Cmd {
	st := s.env.St
	return func() bt.Msg {
		us, _ := st.ListUsers()
		return snippetsMsg{us}
	}
}

func (s *snippetsScreen) Update(msg bt.Msg) (screen, bt.Cmd) {
	switch m := msg.(type) {
	case snippetsMsg:
		s.users = m.users
		if s.ui >= len(s.users) {
			s.ui = 0
		}
	case bt.KeyMsg:
		if s.entry != nil {
			switch m.String() {
			case "esc":
				s.entry = nil
			case "enter":
				s.key = strings.TrimSpace(s.entry.Value())
				s.entry = nil
			default:
				var c bt.Cmd
				*s.entry, c = s.entry.Update(m)
				return s, c
			}
			return s, nil
		}
		switch m.String() {
		case "left", "h":
			if s.ui > 0 {
				s.ui--
			}
		case "right", "l":
			if s.ui+1 < len(s.users) {
				s.ui++
			}
		case "up", "k":
			s.hi = (s.hi + len(admin.Harnesses) - 1) % len(admin.Harnesses)
		case "down", "j":
			s.hi = (s.hi + 1) % len(admin.Harnesses)
		case "i":
			e := newInput("", 60)
			e.Focus()
			s.entry = &e
		case "c":
			s.key = ""
		}
	}
	return s, nil
}

func (s *snippetsScreen) View(w, h int) string {
	if len(s.users) == 0 {
		return dimSt.Render("no users yet: add one on the Users screen")
	}
	u := s.users[s.ui]
	var b strings.Builder
	b.WriteString(titleSt.Render("User: "+u.Name) + "   ")
	for i, hn := range admin.Harnesses {
		if i == s.hi {
			b.WriteString(selSt.Render(" " + hn + " "))
		} else {
			b.WriteString(dimSt.Render(" " + hn + " "))
		}
	}
	b.WriteString("\n")
	if s.entry != nil {
		b.WriteString(titleSt.Render("key> ") + s.entry.View() + "\n")
	} else if s.key == "" {
		b.WriteString(dimSt.Render("placeholder <YOUR_KEY> shown; press i to insert a key (keys are not stored)") + "\n")
	} else {
		b.WriteString(dimSt.Render("key inserted (kept in memory only; c clears)") + "\n")
	}
	b.WriteString("\n")
	key := s.key
	if key == "" {
		key = "<YOUR_KEY>"
	}
	out, err := admin.Snippet(admin.Harnesses[s.hi], strings.TrimRight(s.env.Cfg.PublicURL, "/"), key, s.env.Cfg, u)
	if err != nil {
		return b.String() + errSt.Render(fmt.Sprint(err))
	}
	return b.String() + out
}
