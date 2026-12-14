// Package admin holds logic shared by the CLI and the TUI: user form
// parsing and saving (with the multi-user guardrail), snippets and provider info.
package admin

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Enforc3rr/agent-proxy/internal/config"
	"github.com/Enforc3rr/agent-proxy/internal/gateway"
	_ "github.com/Enforc3rr/agent-proxy/internal/providers/all"
	"github.com/Enforc3rr/agent-proxy/internal/store"
)

// ParseModels splits a comma-separated allowlist.
func ParseModels(s string) []string {
	var out []string
	for _, m := range strings.Split(s, ",") {
		if m = strings.TrimSpace(m); m != "" {
			out = append(out, m)
		}
	}
	return out
}

// ParseExpiry parses YYYY-MM-DD (end of that UTC day); "" or "none" clears.
func ParseExpiry(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "none" {
		return time.Time{}, nil
	}
	d, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, err
	}
	return d.Add(24 * time.Hour), nil
}

// CheckGuardrail applies the multi-user rule as if u were saved.
func CheckGuardrail(cfg *config.Config, st *store.Store, u *store.User) error {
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

// SaveUser runs the guardrail then creates (add) or updates the user.
func SaveUser(cfg *config.Config, st *store.Store, u *store.User, add bool) error {
	if err := CheckGuardrail(cfg, st, u); err != nil {
		return err
	}
	if add {
		return st.CreateUser(u)
	}
	return st.UpdateUser(u)
}

// Snippet renders harness configuration for a user.
func Snippet(harness, base, key string, cfg *config.Config, u *store.User) (string, error) {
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

// Harnesses lists the supported snippet harnesses.
var Harnesses = []string{"claude-code", "codex", "gemini-cli", "opencode"}

// ProviderRow describes one configured provider.
type ProviderRow struct {
	Name, Type, Kind string
	MultiUser        bool
	Wires, Models    []string
	EnvVar           string // "" when the provider has no api_key_env
	EnvSet           bool
}

var defaultEnv = map[string]string{"anthropic": "ANTHROPIC_API_KEY", "openai": "OPENAI_API_KEY", "gemini": "GEMINI_API_KEY"}

// Providers instantiates the configured providers and describes them.
func Providers(cfg *config.Config) ([]ProviderRow, error) {
	provs, err := gateway.BuildProviders(cfg)
	if err != nil {
		return nil, err
	}
	var rows []ProviderRow
	for _, pc := range cfg.Providers {
		p := provs[pc.Name]
		r := ProviderRow{Name: pc.Name, Type: pc.Type, Kind: p.Kind(), MultiUser: p.MultiUser()}
		for _, w := range p.Wires() {
			r.Wires = append(r.Wires, string(w))
		}
		for _, m := range cfg.Models {
			if m.Provider == pc.Name {
				r.Models = append(r.Models, m.Name)
			}
		}
		if v, ok := pc.Settings["api_key_env"].(string); ok && v != "" {
			r.EnvVar = v
		} else if d := defaultEnv[pc.Type]; d != "" {
			r.EnvVar = d
		}
		r.EnvSet = r.EnvVar != "" && os.Getenv(r.EnvVar) != ""
		rows = append(rows, r)
		p.Close()
	}
	return rows, nil
}
