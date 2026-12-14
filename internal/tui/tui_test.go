package tui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Enforc3rr/agent-proxy/internal/config"
	"github.com/Enforc3rr/agent-proxy/internal/store"
)

func key(s string) tea.KeyMsg {
	switch s {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "ctrl+s":
		return tea.KeyMsg{Type: tea.KeyCtrlS}
	case "backspace":
		return tea.KeyMsg{Type: tea.KeyBackspace}
	case " ":
		return tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

func typ(m tea.Model, s string) tea.Model {
	for _, r := range s {
		m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	return m
}

func press(m tea.Model, keys ...string) tea.Model {
	for _, k := range keys {
		m, _ = m.Update(key(k))
	}
	return m
}

// run executes a command and feeds its message back (one level, skipping batches).
func run(m tea.Model, c tea.Cmd) tea.Model {
	if c == nil {
		return m
	}
	msg := c()
	if _, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range msg.(tea.BatchMsg) {
			m = run(m, sub)
		}
		return m
	}
	m, _ = m.Update(msg)
	return m
}

func testEnv(t *testing.T) *Env {
	t.Helper()
	dir := t.TempDir()
	yml := "listen: 127.0.0.1:0\ndb: " + filepath.Join(dir, "t.db") + "\nproviders:\n  - name: a\n    type: anthropic\n    settings: {api_key_env: TUI_TEST_KEY}\nmodels:\n  - name: claude-x\n    provider: a\n    price: {input: 1, output: 2}\n"
	p := filepath.Join(dir, "agentproxy.yaml")
	os.WriteFile(p, []byte(yml), 0o644)
	env, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(env.Close)
	return env
}

func TestWizardWritesValidConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agentproxy.yaml")
	a, err := NewApp(path)
	if err != nil || a.wiz == nil {
		t.Fatalf("expected wizard: %v", err)
	}
	a.wiz.basics.in[2].SetValue(filepath.Join(dir, "x.db"))
	var m tea.Model = a
	m = press(m, "enter", "enter", "enter")
	if a.wiz.step != stepPick {
		t.Fatalf("step %v err %q", a.wiz.step, a.wiz.err)
	}
	m = press(m, " ", "enter") // toggle anthropic, continue
	if a.wiz.step != stepModels {
		t.Fatalf("step %v err %q", a.wiz.step, a.wiz.err)
	}
	// rename env var
	m = press(m, "enter")
	for range a.wiz.edit.Value() {
		m = press(m, "backspace")
	}
	m = typ(m, "MY_CLAUDE_KEY")
	m = press(m, "enter")
	// edit first model price
	m = press(m, "down", "enter")
	for range a.wiz.edit.Value() {
		m = press(m, "backspace")
	}
	m = typ(m, "claude-sonnet-5-5 4 16")
	m = press(m, "enter", "n") // save row, next -> review
	if a.wiz.step != stepReview {
		t.Fatalf("step %v err %q", a.wiz.step, a.wiz.err)
	}
	if !strings.Contains(a.wiz.yaml, "MY_CLAUDE_KEY") {
		t.Fatal(a.wiz.yaml)
	}
	m = press(m, "enter")
	if a.wiz == nil && a.env == nil {
		t.Fatal("wizard ended without env")
	}
	defer a.Close()
	if a.wiz != nil {
		t.Fatalf("wizard still open: %s", a.wiz.err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Providers[0].Settings["api_key_env"] != "MY_CLAUDE_KEY" || cfg.Models[0].Price.Output != 16 || cfg.DB != filepath.Join(dir, "x.db") {
		t.Fatalf("%+v", cfg)
	}
	if strings.Contains(a.View(), "agentproxy setup") {
		t.Fatal("still showing wizard")
	}
}

func TestWizardRefusesEmpty(t *testing.T) {
	a, _ := NewApp(filepath.Join(t.TempDir(), "c.yaml"))
	var m tea.Model = a
	m = press(m, "enter", "enter", "enter", "enter")
	if a.wiz.step != stepPick || a.wiz.err == "" {
		t.Fatalf("step %v err %q", a.wiz.step, a.wiz.err)
	}
}

func fillForm(m tea.Model, a *App, vals map[int]string) tea.Model {
	f := a.screens[0].(*usersScreen).form
	for i, v := range vals {
		f.setFocus(i)
		f.in[i].SetValue(v)
	}
	return m
}

func TestUsersFormCreatesUser(t *testing.T) {
	env := testEnv(t)
	a := NewAppEnv(env)
	var m tea.Model = a
	m = press(m, "a")
	m = fillForm(m, a, map[int]string{0: "alice", 1: "claude-*", 2: "20", 3: "month", 4: "1000", 5: "day", 6: "60", 7: "4", 8: "2030-01-31"})
	m = press(m, "ctrl+s")
	us := a.screens[0].(*usersScreen)
	if us.form != nil {
		t.Fatalf("form still open: %s", us.err)
	}
	u, err := env.St.GetUserByName("alice")
	if err != nil {
		t.Fatal(err)
	}
	if u.BudgetUSD != 20 || u.BudgetPeriod != "month" || u.RPM != 60 || u.MaxConcurrent != 4 || u.TokenLimit != 1000 || len(u.Models) != 1 || u.ExpiresAt.IsZero() {
		t.Fatalf("%+v", u)
	}
	// list refresh shows it, then disable via d
	m = run(m, us.Load())
	if !strings.Contains(a.View(), "alice") {
		t.Fatal(a.View())
	}
	m = press(m, "d")
	if u, _ = env.St.GetUserByName("alice"); !u.Disabled {
		t.Fatal("not disabled")
	}
}

func TestUsersFormShowsErrors(t *testing.T) {
	env := testEnv(t)
	a := NewAppEnv(env)
	var m tea.Model = a
	m = press(m, "a")
	m = fillForm(m, a, map[int]string{0: "bob", 2: "5"}) // budget without period
	m = press(m, "ctrl+s")
	us := a.screens[0].(*usersScreen)
	if us.form == nil || us.err == "" || !strings.Contains(a.View(), "error:") {
		t.Fatalf("expected inline error, got %q", us.err)
	}
}

func TestMultiUserGuardrailInline(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "echo-adapter")
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/Enforc3rr/agent-proxy/cmd/agentproxy-session-echo").CombinedOutput(); err != nil {
		t.Fatalf("build adapter: %v\n%s", err, out)
	}
	yml := "db: " + filepath.Join(dir, "t.db") + "\nproviders:\n  - name: s\n    type: session\n    settings: {command: " + bin + ", multi_user: \"false\"}\nmodels:\n  - name: echo\n    provider: s\n"
	p := filepath.Join(dir, "c.yaml")
	os.WriteFile(p, []byte(yml), 0o644)
	env, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer env.Close()
	a := NewAppEnv(env)
	var m tea.Model = a
	for _, n := range []string{"u1", "u2"} {
		m = press(m, "a")
		m = fillForm(m, a, map[int]string{0: n, 1: "echo"})
		m = press(m, "ctrl+s")
	}
	us := a.screens[0].(*usersScreen)
	if us.form == nil || us.err == "" {
		t.Fatal("expected guardrail error on second user")

	}
	if users, _ := env.St.ListUsers(); len(users) != 1 {
		t.Fatalf("users %d", len(users))
	}
}

func TestKeyShownOnce(t *testing.T) {
	env := testEnv(t)
	u := &store.User{Name: "carol", Models: []string{"claude-*"}}
	if err := env.St.CreateUser(u); err != nil {
		t.Fatal(err)
	}
	a := NewAppEnv(env)
	var m tea.Model = a
	m = run(m, a.screens[1].Load())
	m = press(m, "2", "n")
	ks := a.screens[1].(*keysScreen)
	plain := ks.newKey
	if !strings.HasPrefix(plain, "ap-") || !strings.Contains(a.View(), plain) {
		t.Fatalf("key not displayed: %q", plain)
	}
	m = press(m, "x") // dismiss
	m = run(m, ks.Load())
	if strings.Contains(a.View(), plain) || ks.newKey != "" {
		t.Fatal("key shown twice")
	}
	if len(ks.keys) != 1 {
		t.Fatalf("keys %d", len(ks.keys))
	}
	// revoke with confirm
	m = press(m, "r", "n") // cancel
	if ks.keys[0].RevokedAt.IsZero() == false {
		t.Fatal("revoked without confirm")
	}
	m = press(m, "r", "y")
	m = run(m, ks.Load())
	if ks.keys[0].RevokedAt.IsZero() {
		t.Fatal("not revoked")
	}
}

func TestUsageRefresh(t *testing.T) {
	env := testEnv(t)
	u := &store.User{Name: "dave"}
	env.St.CreateUser(u)
	a := NewAppEnv(env)
	var m tea.Model = a
	m = press(m, "3")
	m = run(m, a.screens[2].Load())
	if !strings.Contains(a.View(), "no usage yet") {
		t.Fatal(a.View())
	}
	env.St.InsertUsage(&store.Usage{UserID: u.ID, Provider: "a", Model: "claude-x", Status: 200, InputTokens: 10, CostUSD: 0.5, LatencyMS: 123})
	m, c := m.Update(tickMsg{})
	m = run(m, c)
	v := a.View()
	if !strings.Contains(v, "claude-x") || !strings.Contains(v, "$0.5000") || !strings.Contains(v, "dave") {
		t.Fatal(v)
	}
}

func TestProvidersAndSnippets(t *testing.T) {
	env := testEnv(t)
	env.St.CreateUser(&store.User{Name: "erin", Models: []string{"claude-*"}})
	a := NewAppEnv(env)
	var m tea.Model = a
	m = run(m, a.Init())
	m = press(m, "4")
	if v := a.View(); !strings.Contains(v, "TUI_TEST_KEY") || !strings.Contains(v, "claude-x") {
		t.Fatal(v)
	}
	m = press(m, "5")
	if v := a.View(); !strings.Contains(v, "ANTHROPIC_BASE_URL") || !strings.Contains(v, "<YOUR_KEY>") {
		t.Fatal(v)
	}
	m = press(m, "i")
	m = typ(m, "ap-test")
	m = press(m, "enter")
	if v := a.View(); !strings.Contains(v, "ap-test") {
		t.Fatal(v)
	}
}

func TestServerStartStop(t *testing.T) {
	env := testEnv(t)
	a := NewAppEnv(env)
	var m tea.Model = a
	m = press(m, "6")
	m, c := m.Update(key("s"))
	m = run(m, c)
	if !env.Srv.Running() {
		t.Fatalf("not running: %s", a.View())
	}
	if !strings.Contains(a.View(), "running in this process") {
		t.Fatal(a.View())
	}
	m, c = m.Update(key("s"))
	run(m, c)
	if env.Srv.Running() {
		t.Fatal("still running")
	}
}

func TestKeysStaleMsgDropped(t *testing.T) {
	s := newKeys(testEnv(t))
	s.users = []*store.User{{ID: 1, Name: "a"}, {ID: 2, Name: "b"}}
	s.ui = 1
	s.Update(keysMsg{uid: 1, users: s.users, keys: []*store.Key{{ID: 9}}})
	if len(s.keys) != 0 {
		t.Fatal("stale keys applied")
	}
	s.keys = []*store.Key{{ID: 5}}
	s.confirm, s.confID = true, 5
	s.Update(keysMsg{uid: 2, users: s.users, keys: []*store.Key{{ID: 6}}})
	if s.confirm {
		t.Fatal("confirm kept after list change")
	}
	_ = s.View(80, 20)
}

func TestWizardRetryAfterOpenFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agentproxy.yaml")
	a, _ := NewApp(path)
	a.wiz.basics.in[2].SetValue(filepath.Join(dir, "missing", "x.db")) // DB dir does not exist
	var m tea.Model = a
	m = press(m, "enter", "enter", "enter", " ", "enter", "n")
	m = press(m, "enter")
	if a.wiz == nil || !strings.Contains(a.wiz.err, "could not be opened") {
		t.Fatalf("want open error, wiz=%v", a.wiz)
	}
	press(m, "enter") // retry must not hit "file exists"
	if a.wiz == nil || strings.Contains(a.wiz.err, "exist") && !strings.Contains(a.wiz.err, "could not be opened") {
		t.Fatalf("stuck: %v", a.wiz)
	}
	if !strings.Contains(a.wiz.err, "could not be opened") {
		t.Fatal(a.wiz.err)
	}
}
