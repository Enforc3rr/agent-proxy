package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Enforc3rr/agent-proxy/internal/admin"
	"github.com/Enforc3rr/agent-proxy/internal/store"
)

type userRow struct {
	u      *store.User
	spent  float64
	tokens int64
	keys   int
}

type usersMsg struct {
	rows []userRow
	err  error
}

func loadUsers(st *store.Store) usersMsg {
	us, err := st.ListUsers()
	if err != nil {
		return usersMsg{err: err}
	}
	now := time.Now()
	var rows []userRow
	for _, u := range us {
		r := userRow{u: u}
		r.spent, _, _ = st.Spent(u.ID, store.PeriodStart(u.BudgetPeriod, now))
		_, r.tokens, _ = st.Spent(u.ID, store.PeriodStart(u.TokenPeriod, now))
		ks, _ := st.ListKeys(u.ID)
		for _, k := range ks {
			if k.RevokedAt.IsZero() {
				r.keys++
			}
		}
		rows = append(rows, r)
	}
	return usersMsg{rows: rows}
}

type usersScreen struct {
	env  *Env
	rows []userRow
	cur  int
	form *form
	edit *store.User // nil = adding
	err  string
	note string
}

func newUsers(env *Env) *usersScreen { return &usersScreen{env: env} }

func (s *usersScreen) Load() tea.Cmd {
	st := s.env.St
	return func() tea.Msg { return loadUsers(st) }
}

func (s *usersScreen) Capturing() bool { return s.form != nil }

func (s *usersScreen) Help() string {
	if s.form != nil {
		return "tab/enter:next  shift+tab:prev  ctrl+s:save  esc:cancel"
	}
	return "j/k:move  a:add  e:edit  d:disable/enable"
}

func (s *usersScreen) current() *userRow {
	if s.cur < len(s.rows) {
		return &s.rows[s.cur]
	}
	return nil
}

func (s *usersScreen) openForm(u *store.User) {
	s.edit = u
	v := make([]string, 10)
	if u != nil {
		v[0] = u.Name
		v[1] = strings.Join(u.Models, ",")
		if u.BudgetUSD > 0 {
			v[2] = strconv.FormatFloat(u.BudgetUSD, 'f', -1, 64)
		}
		v[3] = u.BudgetPeriod
		if u.TokenLimit > 0 {
			v[4] = strconv.FormatInt(u.TokenLimit, 10)
		}
		v[5] = u.TokenPeriod
		v[6] = strconv.Itoa(u.RPM)
		v[7] = strconv.Itoa(u.MaxConcurrent)
		if !u.ExpiresAt.IsZero() {
			v[8] = u.ExpiresAt.Add(-24 * time.Hour).Format("2006-01-02")
		}
		if u.Disabled {
			v[9] = "yes"
		} else {
			v[9] = "no"
		}
	} else {
		v[6], v[7], v[9] = "0", "0", "no"
	}
	s.form = newForm(
		[]string{"name", "models", "budget_usd", "budget_period", "token_limit", "token_period", "rpm", "concurrency", "expires", "disabled"},
		[]string{"unique", "globs, comma separated (empty = none)", "0 = none", "day|week|month|total", "0 = none", "day|week|month|total", "0 = none", "0 = none", "YYYY-MM-DD or empty", "yes|no"}, v)
	if u != nil {
		s.form.locked[0] = true
		s.form.setFocus(1)
	}
	s.err = ""
}

func (s *usersScreen) save() error {
	f := s.form
	u := &store.User{}
	add := s.edit == nil
	if !add {
		c := *s.edit
		u = &c
	}
	if add {
		u.Name = f.val(0)
	}
	var err error
	u.Models = admin.ParseModels(f.val(1))
	if u.BudgetUSD, err = parseF(f.val(2)); err != nil {
		return fmt.Errorf("budget_usd: %w", err)
	}
	u.BudgetPeriod = f.val(3)
	if v := f.val(4); v == "" {
		u.TokenLimit = 0
	} else if u.TokenLimit, err = strconv.ParseInt(v, 10, 64); err != nil {
		return fmt.Errorf("token_limit: %w", err)
	}
	u.TokenPeriod = f.val(5)
	if u.RPM, err = parseI(f.val(6)); err != nil {
		return fmt.Errorf("rpm: %w", err)
	}
	if u.MaxConcurrent, err = parseI(f.val(7)); err != nil {
		return fmt.Errorf("concurrency: %w", err)
	}
	if u.ExpiresAt, err = admin.ParseExpiry(f.val(8)); err != nil {
		return fmt.Errorf("expires: %w", err)
	}
	switch strings.ToLower(f.val(9)) {
	case "yes", "y", "true":
		u.Disabled = true
	case "no", "n", "false", "":
		u.Disabled = false
	default:
		return fmt.Errorf("disabled: use yes or no")
	}
	if u.BudgetUSD < 0 || u.TokenLimit < 0 || u.RPM < 0 || u.MaxConcurrent < 0 {
		return fmt.Errorf("limits cannot be negative")
	}
	return admin.SaveUser(s.env.Cfg, s.env.St, u, add)
}

func parseF(v string) (float64, error) {
	if v == "" {
		return 0, nil
	}
	return strconv.ParseFloat(v, 64)
}

func parseI(v string) (int, error) {
	if v == "" {
		return 0, nil
	}
	return strconv.Atoi(v)
}

func (s *usersScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	switch m := msg.(type) {
	case usersMsg:
		if m.err == nil {
			s.rows = m.rows
			if s.cur >= len(s.rows) {
				s.cur = max(0, len(s.rows)-1)
			}
		}
		return s, nil
	case tea.KeyMsg:
		if s.form != nil {
			if m.String() == "esc" {
				s.form = nil
				return s, nil
			}
			submit, cmd := s.form.handle(m)
			if submit {
				if err := s.save(); err != nil {
					s.err = err.Error()
					return s, cmd
				}
				s.form, s.err, s.note = nil, "", "saved"
				return s, s.Load()
			}
			return s, cmd
		}
		s.note = ""
		switch m.String() {
		case "up", "k":
			if s.cur > 0 {
				s.cur--
			}
		case "down", "j":
			if s.cur+1 < len(s.rows) {
				s.cur++
			}
		case "a":
			s.openForm(nil)
		case "e", "enter":
			if r := s.current(); r != nil {
				u := *r.u
				s.openForm(&u)
			}
		case "d":
			if r := s.current(); r != nil {
				u := *r.u
				u.Disabled = !u.Disabled
				if err := admin.SaveUser(s.env.Cfg, s.env.St, &u, false); err != nil {
					s.err = err.Error()
				} else {
					s.err = ""
				}
				return s, s.Load()
			}
		}
	}
	return s, nil
}

func (s *usersScreen) View(w, h int) string {
	var b strings.Builder
	if s.form != nil {
		title := "Add user"
		if s.edit != nil {
			title = "Edit user " + s.edit.Name
		}
		b.WriteString(titleSt.Render(title) + "\n\n" + s.form.view())
		if s.err != "" {
			b.WriteString("\n" + errSt.Render("error: "+s.err))
		}
		return b.String()
	}
	b.WriteString(headerSt.Render(fmt.Sprintf("%-14s %-9s %-19s %-22s %-4s %s", "NAME", "STATUS", "SPEND/BUDGET", "TOKENS/LIMIT", "KEYS", "MODELS")) + "\n")
	if len(s.rows) == 0 {
		b.WriteString(dimSt.Render("no users yet: press a to add one") + "\n")
	}
	for i, r := range s.rows {
		u := r.u
		status := "active"
		switch {
		case u.Disabled:
			status = "disabled"
		case !u.ExpiresAt.IsZero() && u.ExpiresAt.Before(time.Now()):
			status = "expired"
		}
		spend := money(r.spent)
		if u.BudgetUSD > 0 {
			spend += fmt.Sprintf("/%s %s", money(u.BudgetUSD), u.BudgetPeriod)
		}
		tok := fmt.Sprint(r.tokens)
		if u.TokenLimit > 0 {
			tok += fmt.Sprintf("/%d %s", u.TokenLimit, u.TokenPeriod)
		}
		line := fmt.Sprintf("%-14s %-9s %-19s %-22s %-4d %s", trunc(u.Name, 14), status, trunc(spend, 19), trunc(tok, 22), r.keys, orDash(strings.Join(u.Models, ",")))
		line = trunc(line, w)
		if i == s.cur {
			line = selSt.Render(line)
		}
		b.WriteString(line + "\n")
	}
	if s.err != "" {
		b.WriteString("\n" + errSt.Render("error: "+s.err))
	}
	if s.note != "" {
		b.WriteString("\n" + okSt.Render(s.note))
	}
	return b.String()
}
