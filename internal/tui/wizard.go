package tui

import (
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/Enforc3rr/agent-proxy/internal/admin"
)

type wizStep int

const (
	stepBasics wizStep = iota
	stepPick
	stepModels
	stepReview
)

// wizard is the first-run setup flow; it writes agentproxy.yaml.
type wizard struct {
	path    string
	step    wizStep
	basics  *form
	pick    int
	chosen  map[string]bool
	specs   []admin.ProviderSpec // chosen providers, in wizard order
	pi      int                  // provider page
	ri      int                  // row on provider page (0 = env/command)
	editing bool
	edit    textinput.Model
	addNew  bool
	yaml    string
	warns   []string
	err     string
	done    bool
	wrote   bool // this session wrote w.path, so it may rewrite it
	quit    bool
}

func newWizard(path string) *wizard {
	d := admin.DefaultSetup()
	return &wizard{
		path:   path,
		basics: newForm([]string{"listen", "public_url", "db"}, []string{"address the gateway binds", "URL harnesses use (blank = http://<listen>)", "SQLite file"}, []string{d.Listen, "", d.DB}),
		chosen: map[string]bool{},
	}
}

func (w *wizard) update(msg tea.Msg) (*wizard, tea.Cmd) {
	k, ok := msg.(tea.KeyMsg)
	if !ok {
		return w, nil
	}
	w.err = ""
	switch w.step {
	case stepBasics:
		switch k.String() {
		case "esc":
			w.quit = true
			return w, nil
		}
		submit, cmd := w.basics.handle(k)
		if submit {
			if w.basics.val(0) == "" || w.basics.val(2) == "" {
				w.err = "listen and db are required"
				return w, nil
			}
			w.step = stepPick
		}
		return w, cmd
	case stepPick:
		switch k.String() {
		case "up", "k":
			w.pick = (w.pick + len(admin.ProviderTypes) - 1) % len(admin.ProviderTypes)
		case "down", "j":
			w.pick = (w.pick + 1) % len(admin.ProviderTypes)
		case " ", "x":
			t := admin.ProviderTypes[w.pick]
			w.chosen[t] = !w.chosen[t]
		case "esc":
			w.step = stepBasics
		case "enter", "n":
			w.specs = nil
			for _, t := range admin.ProviderTypes {
				if w.chosen[t] {
					w.specs = append(w.specs, admin.Preset(t))
				}
			}
			if len(w.specs) == 0 {
				w.err = "pick at least one provider (space toggles)"
				return w, nil
			}
			w.pi, w.ri = 0, 0
			w.step = stepModels
		}
		return w, nil
	case stepModels:
		return w.updateModels(k)
	case stepReview:
		switch k.String() {
		case "esc":
			w.step = stepModels
		case "enter", "w":
			var err error
			if w.wrote {
				_, err = w.setup().Overwrite(w.path)
			} else {
				_, err = w.setup().Write(w.path)
			}
			if err != nil {
				w.err = err.Error()
				return w, nil
			}
			w.wrote = true
			w.done = true
		}
	}
	return w, nil
}

func (w *wizard) setup() admin.Setup {
	return admin.Setup{Listen: w.basics.val(0), PublicURL: w.basics.val(1), DB: w.basics.val(2), Providers: w.specs}
}

func (w *wizard) startEdit(text string, add bool) {
	w.editing, w.addNew = true, add
	w.edit = newInput(text, 60)
	w.edit.Focus()
	w.edit.CursorEnd()
}

func (w *wizard) updateModels(k tea.KeyMsg) (*wizard, tea.Cmd) {
	sp := &w.specs[w.pi]
	if w.editing {
		switch k.String() {
		case "esc":
			w.editing = false
			if w.addNew {
				// nothing was added yet
			}
		case "enter":
			v := strings.TrimSpace(w.edit.Value())
			switch {
			case w.ri == 0 && !w.addNew:
				if sp.Type == "session" {
					sp.Command = v
				} else {
					sp.EnvVar = v
				}
			default:
				m, err := admin.ParseModel(v)
				if err != nil {
					w.err = err.Error()
					return w, nil
				}
				if w.addNew {
					sp.Models = append(sp.Models, m)
					w.ri = len(sp.Models)
				} else {
					sp.Models[w.ri-1] = m
				}
			}
			w.editing = false
		default:
			var cmd tea.Cmd
			w.edit, cmd = w.edit.Update(k)
			return w, cmd
		}
		return w, nil
	}
	switch k.String() {
	case "up", "k":
		if w.ri > 0 {
			w.ri--
		}
	case "down", "j":
		if w.ri < len(sp.Models) {
			w.ri++
		}
	case "enter", "e":
		if w.ri == 0 {
			if sp.Type == "session" {
				w.startEdit(sp.Command, false)
			} else {
				w.startEdit(sp.EnvVar, false)
			}
		} else {
			w.startEdit(admin.FormatModel(sp.Models[w.ri-1]), false)
		}
	case "a":
		w.startEdit("", true)
	case "d":
		if w.ri > 0 {
			sp.Models = append(sp.Models[:w.ri-1], sp.Models[w.ri:]...)
			if w.ri > len(sp.Models) {
				w.ri = len(sp.Models)
			}
		}
	case "n", "tab":
		w.ri = 0
		if w.pi+1 < len(w.specs) {
			w.pi++
			return w, nil
		}
		cfg, b, err := w.setup().Build()
		if err != nil {
			w.err = err.Error()
			return w, nil
		}
		w.yaml, w.warns = string(b), cfg.Warnings()
		w.step = stepReview
	case "esc", "p":
		w.ri = 0
		if w.pi > 0 {
			w.pi--
		} else {
			w.step = stepPick
		}
	}
	return w, nil
}

func envState(name string) string {
	if name == "" {
		return ""
	}
	if os.Getenv(name) != "" {
		return okSt.Render("set")
	}
	return warnSt.Render("not set in this shell")
}

func (w *wizard) view(width, height int) string {
	var b strings.Builder
	b.WriteString(titleSt.Render("agentproxy setup") + dimSt.Render(fmt.Sprintf("  no config at %s; this writes it", w.path)) + "\n\n")
	switch w.step {
	case stepBasics:
		b.WriteString("Step 1/4  Basics\n\n" + w.basics.view())
		b.WriteString("\n" + dimSt.Render("tab/enter next field, enter on last continues, esc quits"))
	case stepPick:
		b.WriteString("Step 2/4  Providers (space toggles, enter continues)\n\n")
		for i, t := range admin.ProviderTypes {
			mark := "[ ]"
			if w.chosen[t] {
				mark = "[x]"
			}
			line := fmt.Sprintf("%s %-10s %s", mark, t, dimSt.Render(providerBlurb(t)))
			if i == w.pick {
				line = selSt.Render(fmt.Sprintf("%s %-10s", mark, t)) + " " + dimSt.Render(providerBlurb(t))
			}
			b.WriteString(line + "\n")
		}
		b.WriteString("\n" + dimSt.Render("Keys are never asked for or stored: you name the env var that holds each one."))
	case stepModels:
		sp := w.specs[w.pi]
		fmt.Fprintf(&b, "Step 3/4  %s (%d of %d)\n\n", sp.Name, w.pi+1, len(w.specs))
		label, val := "api_key_env", sp.EnvVar
		extra := "  " + envState(sp.EnvVar)
		if sp.Type == "session" {
			label, val, extra = "command", sp.Command, dimSt.Render("  adapter executable (multi_user stays false)")
		}
		rows := []string{fmt.Sprintf("%-12s %s%s", label, val, extra)}
		b.WriteString(w.row(0, rows[0]))
		b.WriteString("\n" + dimSt.Render(fmt.Sprintf("  %-26s %7s %7s %7s %7s   USD per 1M tokens", "model", "input", "output", "c.read", "c.write")) + "\n")
		for i, m := range sp.Models {
			line := fmt.Sprintf("  %-26s %7g %7g %7g %7g", m.Name, m.Price.Input, m.Price.Output, m.Price.CacheRead, m.Price.CacheWrite)
			b.WriteString(w.row(i+1, line))
		}
		if w.editing {
			hint := "name input output cache_read cache_write"
			if w.ri == 0 && !w.addNew {
				hint = "value"
			}
			b.WriteString("\n" + titleSt.Render("edit> ") + w.edit.View() + "\n" + dimSt.Render(hint+"  (enter saves, esc cancels)"))
		} else {
			b.WriteString("\n" + dimSt.Render("enter edit, a add model, d delete, n next, p back.") + "\n" + dimSt.Render("Prices are presets: check your vendor's list."))
		}
	case stepReview:
		b.WriteString("Step 4/4  Review " + dimSt.Render("(enter writes "+w.path+", esc goes back)") + "\n\n")
		st := w.setup()
		fmt.Fprintf(&b, "  listen      %s\n  public_url  %s\n  db          %s\n", st.Listen, orDash(st.PublicURL), st.DB)
		for _, sp := range st.Providers {
			who := sp.EnvVar + " (" + envState(sp.EnvVar) + ")"
			if sp.Type == "session" {
				who = "command " + sp.Command
			}
			fmt.Fprintf(&b, "  %-16s %-9s %s, %d models\n", sp.Name, sp.Type, who, len(sp.Models))
		}
		b.WriteString("\n")
		for _, wn := range w.warns {
			b.WriteString(warnSt.Render("warning: "+wn) + "\n")
		}
	}
	if w.err != "" {
		b.WriteString("\n" + errSt.Render("error: "+w.err))
	}
	return b.String()
}

func (w *wizard) row(i int, s string) string {
	if !w.editing && i == w.ri {
		return selSt.Render(s) + "\n"
	}
	return s + "\n"
}

func providerBlurb(t string) string {
	switch t {
	case "anthropic":
		return "Anthropic API (Claude)"
	case "openai":
		return "OpenAI API (Codex / GPT)"
	case "gemini":
		return "Google Gemini API"
	}
	return "session adapter: external CLI process (single user only unless it says otherwise)"
}
