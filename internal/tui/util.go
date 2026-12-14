package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

var (
	accent   = lipgloss.Color("39")
	dim      = lipgloss.Color("244")
	titleSt  = lipgloss.NewStyle().Bold(true).Foreground(accent)
	dimSt    = lipgloss.NewStyle().Foreground(dim)
	errSt    = lipgloss.NewStyle().Foreground(lipgloss.Color("196"))
	okSt     = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	warnSt   = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
	selSt    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(accent)
	tabSt    = lipgloss.NewStyle().Padding(0, 1).Foreground(dim)
	tabOnSt  = lipgloss.NewStyle().Padding(0, 1).Bold(true).Foreground(lipgloss.Color("0")).Background(accent)
	headerSt = lipgloss.NewStyle().Bold(true).Underline(true)
)

// screen is one tab of the main UI.
type screen interface {
	Update(tea.Msg) (screen, tea.Cmd)
	View(w, h int) string
	Help() string
	Capturing() bool // true while a text field has focus (global keys are off)
	Load() tea.Cmd   // (re)load data
}

func trunc(s string, w int) string {
	if w <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= w {
		return s
	}
	if w == 1 {
		return "…"
	}
	return string(r[:w-1]) + "…"
}

// clip limits every line to w columns and the block to h lines.
func clip(s string, w, h int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > h {
		lines = lines[:h]
	}
	st := lipgloss.NewStyle().MaxWidth(w)
	for i, l := range lines {
		lines[i] = st.Render(l)
	}
	return strings.Join(lines, "\n")
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func money(v float64) string { return fmt.Sprintf("$%.2f", v) }

func newInput(val string, width int) textinput.Model {
	t := textinput.New()
	t.Prompt = ""
	t.SetValue(val)
	t.Width = width
	t.CharLimit = 200
	return t
}

// form is a vertical list of labelled text inputs.
type form struct {
	labels []string
	hints  []string
	in     []textinput.Model
	focus  int
	locked map[int]bool
}

func newForm(labels, hints, vals []string) *form {
	f := &form{labels: labels, hints: hints, locked: map[int]bool{}}
	for i := range labels {
		f.in = append(f.in, newInput(vals[i], 40))
	}
	f.setFocus(0)
	return f
}

func (f *form) setFocus(i int) {
	n := len(f.in)
	i = (i%n + n) % n
	for j := range f.in {
		f.in[j].Blur()
	}
	f.focus = i
	f.in[i].Focus()
}

func (f *form) val(i int) string { return strings.TrimSpace(f.in[i].Value()) }

// handle processes a key; returns submit=true on ctrl+s or enter on the last field.
func (f *form) handle(k tea.KeyMsg) (submit bool, cmd tea.Cmd) {
	switch k.String() {
	case "tab", "down":
		f.setFocus(f.focus + 1)
		return false, nil
	case "shift+tab", "up":
		f.setFocus(f.focus - 1)
		return false, nil
	case "ctrl+s":
		return true, nil
	case "enter":
		if f.focus == len(f.in)-1 {
			return true, nil
		}
		f.setFocus(f.focus + 1)
		return false, nil
	}
	if f.locked[f.focus] {
		return false, nil
	}
	f.in[f.focus], cmd = f.in[f.focus].Update(k)
	return false, cmd
}

func (f *form) view() string {
	var b strings.Builder
	for i := range f.in {
		l := fmt.Sprintf("%-14s", f.labels[i])
		if i == f.focus {
			l = titleSt.Render(l)
		}
		in := f.in[i].View()
		if f.locked[i] {
			in = dimSt.Render(f.in[i].Value() + " (locked)")
		}
		fmt.Fprintf(&b, "%s %s  %s\n", l, in, dimSt.Render(f.hints[i]))
	}
	return b.String()
}
