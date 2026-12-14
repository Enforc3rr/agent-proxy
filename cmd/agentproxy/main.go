// Command agentproxy is a gateway in front of coding agents.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/Enforc3rr/agent-proxy/internal/config"
	"github.com/Enforc3rr/agent-proxy/internal/gateway"
	_ "github.com/Enforc3rr/agent-proxy/internal/providers/all"
	"github.com/Enforc3rr/agent-proxy/internal/store"
)

const usageText = `usage: agentproxy <command> [flags]

commands:
  serve [--config FILE]
  user add NAME [--models 'a*,b'] [--budget USD --period day|week|month|total]
                [--tokens N --token-period P] [--rpm N] [--concurrency N] [--expires YYYY-MM-DD]
  user set NAME [same flags] [--disable|--enable]
  user list
  key new NAME
  key revoke KEYID
  usage [--user NAME] [--since YYYY-MM-DD] [--by model|user|day]
  snippet NAME --harness claude-code|codex|gemini-cli|opencode [--key KEY]
  providers

All commands accept --config FILE (default agentproxy.yaml, or $AGENTPROXY_CONFIG).`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "agentproxy:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Println(usageText)
		return nil
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "serve":
		return cmdServe(rest)
	case "user", "key":
		if len(rest) == 0 {
			return fmt.Errorf("%s: missing subcommand\n%s", cmd, usageText)
		}
		sub, rest := rest[0], rest[1:]
		switch cmd + " " + sub {
		case "user add":
			return cmdUserAddSet(rest, true)
		case "user set":
			return cmdUserAddSet(rest, false)
		case "user list":
			return cmdUserList(rest)
		case "key new":
			return cmdKeyNew(rest)
		case "key revoke":
			return cmdKeyRevoke(rest)
		}
		return fmt.Errorf("unknown command %q %q", cmd, sub)
	case "usage":
		return cmdUsage(rest)
	case "snippet":
		return cmdSnippet(rest)
	case "providers":
		return cmdProviders(rest)
	}
	return fmt.Errorf("unknown command %q\n%s", cmd, usageText)
}

// parseArgs parses flags allowing positional args anywhere.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func newFS(name string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	def := os.Getenv("AGENTPROXY_CONFIG")
	if def == "" {
		def = "agentproxy.yaml"
	}
	return fs, fs.String("config", def, "config file")
}

func open(cfgPath string) (*config.Config, *store.Store, error) {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, nil, err
	}
	st, err := store.Open(cfg.DB)
	if err != nil {
		return nil, nil, err
	}
	return cfg, st, nil
}

func cmdServe(args []string) error {
	fs, cfgPath := newFS("serve")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}
	cfg, st, err := open(*cfgPath)
	if err != nil {
		return err
	}
	defer st.Close()
	for _, w := range cfg.Warnings() {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	provs, err := gateway.BuildProviders(cfg)
	if err != nil {
		return err
	}
	gw, err := gateway.New(cfg, st, provs)
	if err != nil {
		for _, p := range provs {
			p.Close()
		}
		return err
	}
	defer gw.Close()
	srv := &http.Server{Addr: cfg.Listen, Handler: gw.Handler(), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	fmt.Fprintf(os.Stderr, "agentproxy listening on %s\n", cfg.Listen)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	fmt.Fprintln(os.Stderr, "shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		srv.Close()
	}
	return nil
}

type userFlags struct {
	models, period, tokenPeriod, expires *string
	budget                               *float64
	tokens                               *int64
	rpm, conc                            *int
	disable, enable                      *bool
}

func addUserFlags(fs *flag.FlagSet) userFlags {
	return userFlags{
		models:      fs.String("models", "", "comma-separated model allowlist (globs)"),
		budget:      fs.Float64("budget", 0, "budget in USD per period (0 = none)"),
		period:      fs.String("period", "", "budget period: day|week|month|total"),
		tokens:      fs.Int64("tokens", 0, "token limit per period (0 = none)"),
		tokenPeriod: fs.String("token-period", "", "token period: day|week|month|total"),
		rpm:         fs.Int("rpm", 0, "requests per minute (0 = none)"),
		conc:        fs.Int("concurrency", 0, "max concurrent requests (0 = none)"),
		expires:     fs.String("expires", "", "expiry date YYYY-MM-DD (end of that UTC day); 'none' clears"),
		disable:     fs.Bool("disable", false, "disable the user"),
		enable:      fs.Bool("enable", false, "enable the user"),
	}
}

func cmdUserAddSet(args []string, add bool) error {
	fs, cfgPath := newFS("user")
	f := addUserFlags(fs)
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: agentproxy user add|set NAME [flags]")
	}
	set := map[string]bool{}
	fs.Visit(func(fl *flag.Flag) { set[fl.Name] = true })
	cfg, st, err := open(*cfgPath)
	if err != nil {
		return err
	}
	defer st.Close()
	var u *store.User
	if add {
		u = &store.User{Name: pos[0]}
	} else if u, err = st.GetUserByName(pos[0]); err != nil {
		return fmt.Errorf("user %q: %w", pos[0], err)
	}
	if set["models"] {
		u.Models = nil
		for _, m := range strings.Split(*f.models, ",") {
			if m = strings.TrimSpace(m); m != "" {
				u.Models = append(u.Models, m)
			}
		}
	}
	if set["budget"] {
		u.BudgetUSD = *f.budget
	}
	if set["period"] {
		u.BudgetPeriod = *f.period
	}
	if set["tokens"] {
		u.TokenLimit = *f.tokens
	}
	if set["token-period"] {
		u.TokenPeriod = *f.tokenPeriod
	}
	if set["rpm"] {
		u.RPM = *f.rpm
	}
	if set["concurrency"] {
		u.MaxConcurrent = *f.conc
	}
	if set["expires"] {
		if *f.expires == "none" || *f.expires == "" {
			u.ExpiresAt = time.Time{}
		} else {
			d, err := time.Parse("2006-01-02", *f.expires)
			if err != nil {
				return fmt.Errorf("--expires: %w", err)
			}
			u.ExpiresAt = d.Add(24 * time.Hour)
		}
	}
	if *f.disable && *f.enable {
		return errors.New("--disable and --enable are mutually exclusive")
	}
	if *f.disable {
		u.Disabled = true
	}
	if *f.enable {
		u.Disabled = false
	}
	if err := checkGuardrail(cfg, st, u); err != nil {
		return err
	}
	if add {
		err = st.CreateUser(u)
	} else {
		err = st.UpdateUser(u)
	}
	if err != nil {
		return err
	}
	fmt.Printf("user %s saved (id %d)\n", u.Name, u.ID)
	return nil
}

// checkGuardrail applies the multi-user rule as if u were saved.
func checkGuardrail(cfg *config.Config, st *store.Store, u *store.User) error {
	users, err := st.ListUsers()
	if err != nil {
		return err
	}
	var all []*store.User
	for _, o := range users {
		if o.Name != u.Name {
			all = append(all, o)
		}
	}
	all = append(all, u)
	provs, err := gateway.BuildProviders(cfg)
	if err != nil {
		return err
	}
	defer func() {
		for _, p := range provs {
			p.Close()
		}
	}()
	return gateway.CheckMultiUser(cfg, provs, all)
}

func cmdUserList(args []string) error {
	fs, cfgPath := newFS("user list")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}
	_, st, err := open(*cfgPath)
	if err != nil {
		return err
	}
	defer st.Close()
	users, err := st.ListUsers()
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATUS\tMODELS\tBUDGET\tTOKENS\tRPM\tCONC\tEXPIRES\tKEYS")
	for _, u := range users {
		status := "active"
		if u.Disabled {
			status = "disabled"
		}
		exp := "-"
		if !u.ExpiresAt.IsZero() {
			exp = u.ExpiresAt.Format("2006-01-02")
		}
		budget, tokens := "-", "-"
		if u.BudgetUSD > 0 {
			budget = fmt.Sprintf("$%.2f/%s", u.BudgetUSD, u.BudgetPeriod)
		}
		if u.TokenLimit > 0 {
			tokens = fmt.Sprintf("%d/%s", u.TokenLimit, u.TokenPeriod)
		}
		ks, _ := st.ListKeys(u.ID)
		var kd []string
		for _, k := range ks {
			s := fmt.Sprintf("%d:%s", k.ID, k.Prefix)
			if !k.RevokedAt.IsZero() {
				s += "(revoked)"
			}
			kd = append(kd, s)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\t%d\t%s\t%s\n", u.Name, status, orDash(strings.Join(u.Models, ",")), budget, tokens, u.RPM, u.MaxConcurrent, exp, orDash(strings.Join(kd, " ")))
	}
	return tw.Flush()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func cmdKeyNew(args []string) error {
	fs, cfgPath := newFS("key new")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: agentproxy key new NAME")
	}
	_, st, err := open(*cfgPath)
	if err != nil {
		return err
	}
	defer st.Close()
	u, err := st.GetUserByName(pos[0])
	if err != nil {
		return fmt.Errorf("user %q: %w", pos[0], err)
	}
	plain, k, err := st.NewKey(u.ID)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "key id %d for %s (shown once, store it now):\n", k.ID, u.Name)
	fmt.Println(plain)
	return nil
}

func cmdKeyRevoke(args []string) error {
	fs, cfgPath := newFS("key revoke")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	var id int64
	if len(pos) != 1 {
		return errors.New("usage: agentproxy key revoke KEYID")
	}
	if _, err := fmt.Sscan(pos[0], &id); err != nil {
		return fmt.Errorf("bad key id %q", pos[0])
	}
	_, st, err := open(*cfgPath)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.RevokeKey(id); err != nil {
		return err
	}
	fmt.Printf("key %d revoked\n", id)
	return nil
}

func cmdUsage(args []string) error {
	fs, cfgPath := newFS("usage")
	user := fs.String("user", "", "only this user")
	since := fs.String("since", "", "only usage since YYYY-MM-DD (UTC)")
	by := fs.String("by", "user", "group by model|user|day")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}
	_, st, err := open(*cfgPath)
	if err != nil {
		return err
	}
	defer st.Close()
	var uid int64
	if *user != "" {
		u, err := st.GetUserByName(*user)
		if err != nil {
			return fmt.Errorf("user %q: %w", *user, err)
		}
		uid = u.ID
	}
	var t time.Time
	if *since != "" {
		if t, err = time.Parse("2006-01-02", *since); err != nil {
			return fmt.Errorf("--since: %w", err)
		}
	}
	rows, err := st.Report(*by, uid, t)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintf(tw, "%s\tREQUESTS\tINPUT\tOUTPUT\tCACHE_READ\tCACHE_WRITE\tCOST_USD\n", strings.ToUpper(*by))
	var total float64
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\t%.4f\n", r.Group, r.Requests, r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheWriteTokens, r.CostUSD)
		total += r.CostUSD
	}
	fmt.Fprintf(tw, "TOTAL\t\t\t\t\t\t%.4f\n", total)
	return tw.Flush()
}

func cmdSnippet(args []string) error {
	fs, cfgPath := newFS("snippet")
	harness := fs.String("harness", "", "claude-code|codex|gemini-cli|opencode")
	key := fs.String("key", "<YOUR_KEY>", "the user's key (from `key new`)")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || *harness == "" {
		return errors.New("usage: agentproxy snippet NAME --harness claude-code|codex|gemini-cli|opencode [--key KEY]")
	}
	cfg, st, err := open(*cfgPath)
	if err != nil {
		return err
	}
	defer st.Close()
	u, err := st.GetUserByName(pos[0])
	if err != nil {
		return fmt.Errorf("user %q: %w", pos[0], err)
	}
	s, err := snippet(*harness, strings.TrimRight(cfg.PublicURL, "/"), *key, cfg, u)
	if err != nil {
		return err
	}
	fmt.Print(s)
	return nil
}

func snippet(harness, base, key string, cfg *config.Config, u *store.User) (string, error) {
	switch harness {
	case "claude-code":
		return fmt.Sprintf("export ANTHROPIC_BASE_URL=%s\nexport ANTHROPIC_AUTH_TOKEN=%s\n", base, key), nil
	case "codex":
		model := ""
		for _, m := range cfg.Models {
			if !m.IsGlob() && gateway.UserMayUse(u, m.Name) {
				model = m.Name
				break
			}
		}
		s := "# ~/.codex/config.toml\n"
		if model != "" {
			s += fmt.Sprintf("model = %q\n", model)
		}
		s += fmt.Sprintf("model_provider = \"agentproxy\"\n\n[model_providers.agentproxy]\nname = \"agentproxy\"\nbase_url = \"%s/v1\"\nenv_key = \"AGENTPROXY_KEY\"\nwire_api = \"responses\"\n\n# shell:\nexport AGENTPROXY_KEY=%s\n", base, key)
		return s, nil
	case "gemini-cli":
		return fmt.Sprintf("export GOOGLE_GEMINI_BASE_URL=%s\nexport GEMINI_API_KEY=%s\n", base, key), nil
	case "opencode":
		var models []string
		for _, m := range cfg.Models {
			if !m.IsGlob() && gateway.UserMayUse(u, m.Name) {
				models = append(models, fmt.Sprintf("        %q: {}", m.Name))
			}
		}
		return fmt.Sprintf(`// opencode.jsonc (best effort; adjust "npm" to the wire your model uses)
{
  "$schema": "https://opencode.ai/config.json",
  "provider": {
    "agentproxy": {
      "npm": "@ai-sdk/anthropic",
      "name": "agentproxy",
      "options": { "baseURL": "%s/v1", "apiKey": "%s" },
      "models": {
%s
      }
    }
  }
}
`, base, key, strings.Join(models, ",\n")), nil
	}
	return "", fmt.Errorf("unknown harness %q (claude-code|codex|gemini-cli|opencode)", harness)
}

func cmdProviders(args []string) error {
	fs, cfgPath := newFS("providers")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	for _, w := range cfg.Warnings() {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	provs, err := gateway.BuildProviders(cfg)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tTYPE\tKIND\tMULTI-USER\tWIRES\tMODELS")
	for _, pc := range cfg.Providers {
		p := provs[pc.Name]
		var wires, models []string
		for _, w := range p.Wires() {
			wires = append(wires, string(w))
		}
		for _, m := range cfg.Models {
			if m.Provider == pc.Name {
				models = append(models, m.Name)
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%v\t%s\t%s\n", pc.Name, pc.Type, p.Kind(), p.MultiUser(), strings.Join(wires, ","), orDash(strings.Join(models, ",")))
		p.Close()
	}
	return tw.Flush()
}
