// Package tui is the terminal admin UI (bubbletea).
package tui

import (
	"errors"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Enforc3rr/agent-proxy/internal/config"
	"github.com/Enforc3rr/agent-proxy/internal/store"
)

// Env is what every screen shares.
type Env struct {
	CfgPath string
	Cfg     *config.Config
	St      *store.Store
	Srv     *serverCtl
}

// Open loads the config and DB.
func Open(cfgPath string) (*Env, error) {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, err
	}
	st, err := store.Open(cfg.DB)
	if err != nil {
		return nil, err
	}
	e := &Env{CfgPath: cfgPath, Cfg: cfg, St: st}
	e.Srv = newServerCtl(e)
	return e, nil
}

// Close stops the in-process server and closes the DB.
func (e *Env) Close() {
	if e.Srv != nil {
		e.Srv.Stop()
	}
	if e.St != nil {
		e.St.Close()
	}
}

// Run starts the TUI; runs the setup wizard first when the config is missing.
func Run(cfgPath string) error {
	m, err := NewApp(cfgPath)
	if err != nil {
		return err
	}
	_, err = tea.NewProgram(m, tea.WithAltScreen()).Run()
	m.Close()
	return err
}

type tickMsg time.Time

func tick() tea.Cmd { return tea.Tick(2*time.Second, func(t time.Time) tea.Msg { return tickMsg(t) }) }

// App is the root model.
type App struct {
	env     *Env
	cfgPath string
	wiz     *wizard
	tabs    []string
	screens []screen
	active  int
	w, h    int
	help    bool
}

// NewApp builds the root model; a missing config starts the wizard.
func NewApp(cfgPath string) (*App, error) {
	a := &App{cfgPath: cfgPath, w: 100, h: 30}
	if _, err := os.Stat(cfgPath); errors.Is(err, os.ErrNotExist) {
		a.wiz = newWizard(cfgPath)
		return a, nil
	}
	env, err := Open(cfgPath)
	if err != nil {
		return nil, err
	}
	a.start(env)
	return a, nil
}

// NewAppEnv builds the main UI around an existing env (tests).
func NewAppEnv(env *Env) *App {
	a := &App{cfgPath: env.CfgPath, w: 100, h: 30}
	a.start(env)
	return a
}

func (a *App) start(env *Env) {
	a.env = env
	a.wiz = nil
	a.tabs = []string{"Users", "Keys", "Usage", "Providers", "Snippets", "Server"}
	a.screens = []screen{newUsers(env), newKeys(env), newUsage(env), newProviders(env), newSnippets(env), newServer(env)}
}

// Close releases resources.
func (a *App) Close() {
	if a.env != nil {
		a.env.Close()
	}
}

func (a *App) Init() tea.Cmd {
	cmds := []tea.Cmd{tick()}
	for _, s := range a.screens {
		cmds = append(cmds, s.Load())
	}
	return tea.Batch(cmds...)
}

func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch m := msg.(type) {
	case tea.WindowSizeMsg:
		a.w, a.h = m.Width, m.Height
		return a, nil
	case tickMsg:
		cmds := []tea.Cmd{tick()}
		for _, s := range a.screens {
			cmds = append(cmds, s.Load())
		}
		return a, tea.Batch(cmds...)
	}
	if a.wiz != nil {
		if k, ok := msg.(tea.KeyMsg); ok && k.String() == "ctrl+c" {
			return a, tea.Quit
		}
		var cmd tea.Cmd
		a.wiz, cmd = a.wiz.update(msg)
		if a.wiz.quit {
			return a, tea.Quit
		}
		if a.wiz.done {
			env, err := Open(a.cfgPath)
			if err != nil {
				a.wiz.err = "config written but could not be opened: " + err.Error() + " (enter retries)"
				a.wiz.done = false
				return a, cmd
			}
			a.start(env)
			return a, a.Init()
		}
		return a, cmd
	}
	if k, ok := msg.(tea.KeyMsg); ok {
		if k.String() == "ctrl+c" {
			return a, a.quit()
		}
		if !a.screens[a.active].Capturing() {
			switch k.String() {
			case "q":
				return a, a.quit()
			case "?":
				a.help = !a.help
				return a, nil
			case "tab":
				a.active = (a.active + 1) % len(a.screens)
				return a, nil
			case "shift+tab":
				a.active = (a.active + len(a.screens) - 1) % len(a.screens)
				return a, nil
			case "1", "2", "3", "4", "5", "6":
				a.active = int(k.String()[0] - '1')
				return a, nil
			}
			if a.help {
				a.help = false
				return a, nil
			}
		}
		var cmd tea.Cmd
		a.screens[a.active], cmd = a.screens[a.active].Update(msg)
		return a, cmd
	}
	// data messages: route to every screen (each ignores foreign types)
	var cmds []tea.Cmd
	for i, s := range a.screens {
		var c tea.Cmd
		a.screens[i], c = s.Update(msg)
		cmds = append(cmds, c)
	}
	return a, tea.Batch(cmds...)
}

// quit stops the in-process server off the UI goroutine, then exits.
func (a *App) quit() tea.Cmd {
	if a.env == nil || a.env.Srv == nil {
		return tea.Quit
	}
	srv := a.env.Srv
	return func() tea.Msg { srv.Stop(); return tea.Quit() }
}

const helpText = `agentproxy admin UI

  tab / shift+tab, 1-6   switch screen
  ?                      toggle this help
  q, ctrl+c              quit (stops the in-process server)

Each screen shows its own keys in the bar at the bottom.
Users: a add, e edit, d disable/enable. Keys: n new, r revoke.
Server: s start/stop. Everything here uses the same code as the CLI.

Press any key to close.`

func (a *App) View() string {
	if a.wiz != nil {
		return clip(a.wiz.view(a.w, a.h), a.w, a.h)
	}
	var tabs []string
	for i, t := range a.tabs {
		label := string(rune('1'+i)) + " " + t
		if i == a.active {
			tabs = append(tabs, tabOnSt.Render(label))
		} else {
			tabs = append(tabs, tabSt.Render(label))
		}
	}
	head := lipgloss.JoinHorizontal(lipgloss.Top, tabs...)
	bodyH := a.h - 3
	if bodyH < 3 {
		bodyH = 3
	}
	var body string
	if a.help {
		body = helpText
	} else {
		body = a.screens[a.active].View(a.w, bodyH)
	}
	bar := dimSt.Render(strings.TrimSpace(a.screens[a.active].Help() + "  ?:help  q:quit"))
	body = clip(body, a.w, bodyH-1)
	if n := strings.Count(body, "\n") + 1; n < bodyH-1 {
		body += strings.Repeat("\n", bodyH-1-n)
	}
	return clip(head, a.w, 1) + "\n\n" + body + "\n" + clip(bar, a.w, 1)
}
