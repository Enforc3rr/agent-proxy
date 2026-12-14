package tui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Enforc3rr/agent-proxy/internal/store"
)

type usageMsg struct {
	groups map[string][]store.ReportRow
	recent []store.Usage
	names  map[int64]string
	err    error
}

var groupings = []string{"user", "model", "day"}

type usageScreen struct {
	env  *Env
	data usageMsg
	by   int
	at   time.Time
}

func newUsage(env *Env) *usageScreen { return &usageScreen{env: env} }

func (s *usageScreen) Capturing() bool { return false }
func (s *usageScreen) Help() string    { return "g:group by user/model/day  (refreshes every 2s)" }

func (s *usageScreen) Load() tea.Cmd {
	st := s.env.St
	return func() tea.Msg {
		out := usageMsg{groups: map[string][]store.ReportRow{}, names: map[int64]string{}}
		for _, g := range groupings {
			rows, err := st.Report(g, 0, time.Time{})
			if err != nil {
				return usageMsg{err: err}
			}
			out.groups[g] = rows
		}
		var err error
		if out.recent, err = st.RecentUsage(50); err != nil {
			return usageMsg{err: err}
		}
		us, _ := st.ListUsers()
		for _, u := range us {
			out.names[u.ID] = u.Name
		}
		return out
	}
}

func (s *usageScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	switch m := msg.(type) {
	case usageMsg:
		if m.err == nil {
			s.data, s.at = m, time.Now()
		}
	case tea.KeyMsg:
		if m.String() == "g" {
			s.by = (s.by + 1) % len(groupings)
		}
	}
	return s, nil
}

func (s *usageScreen) View(w, h int) string {
	var b strings.Builder
	g := groupings[s.by]
	rows := s.data.groups[g]
	var tr, tc int64
	var tcost float64
	for _, r := range s.data.groups["user"] {
		tr += r.Requests
		tcost += r.CostUSD
		tc += r.InputTokens + r.OutputTokens + r.CacheReadTokens + r.CacheWriteTokens
	}
	b.WriteString(titleSt.Render("Totals") + fmt.Sprintf("  %d requests  %d tokens  %s", tr, tc, money4(tcost)) + dimSt.Render("  updated "+s.at.Format("15:04:05")) + "\n")
	b.WriteString(headerSt.Render(fmt.Sprintf("%-16s %8s %10s %10s %10s", strings.ToUpper("by "+g), "REQS", "IN", "OUT", "COST")) + "\n")
	limit := (h - 6) / 3
	if limit < 2 {
		limit = 2
	}
	for i, r := range rows {
		if i >= limit {
			b.WriteString(dimSt.Render(fmt.Sprintf("… %d more", len(rows)-limit)) + "\n")
			break
		}
		b.WriteString(fmt.Sprintf("%-16s %8d %10d %10d %10s\n", trunc(orDash(r.Group), 16), r.Requests, r.InputTokens, r.OutputTokens, money4(r.CostUSD)))
	}
	if len(rows) == 0 {
		b.WriteString(dimSt.Render("no usage yet") + "\n")
	}
	b.WriteString("\n" + headerSt.Render(fmt.Sprintf("%-8s %-10s %-22s %6s %7s %9s", "TIME", "USER", "MODEL", "STATUS", "MS", "COST")) + "\n")
	for _, u := range s.data.recent {
		st := fmt.Sprint(u.Status)
		if u.Status >= 400 {
			st = errSt.Render(fmt.Sprintf("%6d", u.Status))
		} else {
			st = fmt.Sprintf("%6s", st)
		}
		fmt.Fprintf(&b, "%-8s %-10s %-22s %s %7d %9s\n", u.Time.Local().Format("15:04:05"), trunc(orDash(s.data.names[u.UserID]), 10), trunc(u.Model, 22), st, u.LatencyMS, money4(u.CostUSD))
	}
	return b.String()
}

func money4(v float64) string { return fmt.Sprintf("$%.4f", v) }
