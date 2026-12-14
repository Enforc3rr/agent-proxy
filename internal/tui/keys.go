package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Enforc3rr/agent-proxy/internal/store"
)

type keysMsg struct {
	uid   int64
	users []*store.User
	keys  []*store.Key
	err   error
}

type keysScreen struct {
	env     *Env
	users   []*store.User
	ui      int // selected user
	keys    []*store.Key
	ki      int
	newKey  string // plaintext, shown until dismissed
	newID   int64
	confirm bool
	confID  int64
	err     string
}

func newKeys(env *Env) *keysScreen { return &keysScreen{env: env} }

func (s *keysScreen) Load() tea.Cmd {
	st, uid := s.env.St, int64(-1)
	if s.ui < len(s.users) {
		uid = s.users[s.ui].ID
	}
	return func() tea.Msg {
		us, err := st.ListUsers()
		if err != nil {
			return keysMsg{uid: uid, err: err}
		}
		var ks []*store.Key
		if uid < 0 && len(us) > 0 {
			uid = us[0].ID
		}
		if uid >= 0 {
			ks, err = st.ListKeys(uid)
		}
		return keysMsg{uid: uid, users: us, keys: ks, err: err}
	}
}

func (s *keysScreen) Capturing() bool { return s.newKey != "" || s.confirm }

func (s *keysScreen) Help() string {
	switch {
	case s.newKey != "":
		return "any key: dismiss (the key cannot be shown again)"
	case s.confirm:
		return "y:revoke  any other key:cancel"
	}
	return "left/right:user  j/k:key  n:new key  r:revoke"
}

func (s *keysScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	switch m := msg.(type) {
	case keysMsg:
		if m.err == nil {
			if s.ui < len(s.users) && m.uid != s.users[s.ui].ID {
				return s, nil // stale result for a previously selected user
			}
			s.users, s.keys = m.users, m.keys
			if s.ui >= len(s.users) {
				s.ui = 0
			}
			if s.ki >= len(s.keys) {
				s.ki = max(0, len(s.keys)-1)
			}
			if s.confirm && (s.ki >= len(s.keys) || s.keys[s.ki].ID != s.confID) {
				s.confirm = false
			}
		}
		return s, nil
	case tea.KeyMsg:
		k := m.String()
		if s.newKey != "" {
			s.newKey, s.newID = "", 0
			return s, s.Load()
		}
		if s.confirm {
			s.confirm = false
			if k == "y" && s.ki < len(s.keys) {
				if err := s.env.St.RevokeKey(s.keys[s.ki].ID); err != nil {
					s.err = err.Error()
				}
				return s, s.Load()
			}
			return s, nil
		}
		s.err = ""
		switch k {
		case "left", "h":
			if s.ui > 0 {
				s.ui--
				s.ki = 0
				return s, s.Load()
			}
		case "right", "l":
			if s.ui+1 < len(s.users) {
				s.ui++
				s.ki = 0
				return s, s.Load()
			}
		case "up", "k":
			if s.ki > 0 {
				s.ki--
			}
		case "down", "j":
			if s.ki+1 < len(s.keys) {
				s.ki++
			}
		case "n":
			if s.ui < len(s.users) {
				plain, key, err := s.env.St.NewKey(s.users[s.ui].ID)
				if err != nil {
					s.err = err.Error()
					return s, nil
				}
				s.newKey, s.newID = plain, key.ID
			}
		case "r":
			if s.ki < len(s.keys) && s.keys[s.ki].RevokedAt.IsZero() {
				s.confirm, s.confID = true, s.keys[s.ki].ID
			}
		}
	}
	return s, nil
}

func (s *keysScreen) View(w, h int) string {
	var b strings.Builder
	if len(s.users) == 0 {
		return dimSt.Render("no users yet: add one on the Users screen")
	}
	u := s.users[s.ui]
	b.WriteString(titleSt.Render("User: "+u.Name) + dimSt.Render(fmt.Sprintf("  (%d of %d)", s.ui+1, len(s.users))) + "\n\n")
	if s.newKey != "" {
		b.WriteString(okSt.Render(fmt.Sprintf("New key %d for %s. It is shown once; copy it now:", s.newID, u.Name)) + "\n\n")
		b.WriteString(s.newKey + "\n\n") // plain line, no padding or border, so selection copies cleanly
		b.WriteString(dimSt.Render("Press any key to dismiss.") + "\n")
		return b.String()
	}
	b.WriteString(headerSt.Render(fmt.Sprintf("%-6s %-12s %-18s %s", "ID", "PREFIX", "CREATED", "STATE")) + "\n")
	if len(s.keys) == 0 {
		b.WriteString(dimSt.Render("no keys: press n to create one") + "\n")
	}
	for i, k := range s.keys {
		state := okSt.Render("active")
		if !k.RevokedAt.IsZero() {
			state = errSt.Render("revoked " + k.RevokedAt.Format("2006-01-02"))
		}
		line := fmt.Sprintf("%-6d %-12s %-18s ", k.ID, k.Prefix+"…", k.CreatedAt.Format("2006-01-02 15:04"))
		if i == s.ki {
			line = selSt.Render(strings.TrimRight(line, " ")) + " "
		}
		b.WriteString(line + state + "\n")
	}
	if s.confirm && s.ki < len(s.keys) {
		b.WriteString("\n" + warnSt.Render(fmt.Sprintf("Revoke key %d? y/N", s.keys[s.ki].ID)))
	}
	if s.err != "" {
		b.WriteString("\n" + errSt.Render("error: "+s.err))
	}
	return b.String()
}
