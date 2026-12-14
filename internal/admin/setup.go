package admin

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/Enforc3rr/agent-proxy/internal/config"
)

// ModelSpec is one model line in the setup wizard.
type ModelSpec struct {
	Name  string
	Price config.Price
}

// ProviderSpec is one provider chosen in the setup wizard.
type ProviderSpec struct {
	Type    string // anthropic|openai|gemini|session
	Name    string
	EnvVar  string // api providers
	Command string // session
	Models  []ModelSpec
}

// Setup is everything the wizard collects.
type Setup struct {
	Listen, PublicURL, DB string
	Providers             []ProviderSpec
}

// ProviderTypes in wizard order.
var ProviderTypes = []string{"anthropic", "openai", "gemini", "session"}

var baseURLs = map[string]string{
	"anthropic": "https://api.anthropic.com",
	"openai":    "https://api.openai.com",
	"gemini":    "https://generativelanguage.googleapis.com",
}

// DefaultSetup returns a setup with default addresses and no providers.
func DefaultSetup() Setup {
	return Setup{Listen: "127.0.0.1:8787", DB: "./agentproxy.db"}
}

// Preset returns a provider spec with editable default models and prices
// (USD per 1M tokens; check the vendor price list, these drift).
func Preset(typ string) ProviderSpec {
	p := func(i, o, cr, cw float64) config.Price {
		return config.Price{Input: i, Output: o, CacheRead: cr, CacheWrite: cw}
	}
	switch typ {
	case "anthropic":
		return ProviderSpec{Type: typ, Name: "anthropic-main", EnvVar: "ANTHROPIC_API_KEY", Models: []ModelSpec{
			{"claude-sonnet-5-5", p(2, 10, 0.1, 2.5)},
			{"claude-haiku-5-5", p(0.1, 0.5, 0.01, 0.125)},
			{"claude-opus-5-5", p(4, 20, 0.2, 5)}}}
	case "openai":
		return ProviderSpec{Type: typ, Name: "openai-main", EnvVar: "OPENAI_API_KEY", Models: []ModelSpec{
			{"gpt-5-codex", p(1.25, 10, 0.125, 0)},
			{"gpt-5", p(1.25, 10, 0.125, 0)},
			{"gpt-5-mini", p(0.25, 2, 0.025, 0)}}}
	case "gemini":
		return ProviderSpec{Type: typ, Name: "gemini-main", EnvVar: "GEMINI_API_KEY", Models: []ModelSpec{
			{"gemini-2.5-pro", p(1.25, 10, 0.125, 0)},
			{"gemini-2.5-flash", p(0.3, 2.5, 0.03, 0)}}}
	case "session":
		return ProviderSpec{Type: typ, Name: "session", Command: "agentproxy-session-echo", Models: []ModelSpec{{"echo", p(0, 0, 0, 0)}}}
	}
	return ProviderSpec{Type: typ, Name: typ}
}

// FormatModel renders a model as an editable line: name in out cache_read cache_write.
func FormatModel(m ModelSpec) string {
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	return fmt.Sprintf("%s %s %s %s %s", m.Name, f(m.Price.Input), f(m.Price.Output), f(m.Price.CacheRead), f(m.Price.CacheWrite))
}

// ParseModel parses "name [input [output [cache_read [cache_write]]]]".
func ParseModel(line string) (ModelSpec, error) {
	f := strings.Fields(line)
	if len(f) == 0 {
		return ModelSpec{}, errors.New("model name required")
	}
	if len(f) > 5 {
		return ModelSpec{}, errors.New("expected: name input output cache_read cache_write")
	}
	var v [4]float64
	for i, s := range f[1:] {
		x, err := strconv.ParseFloat(s, 64)
		if err != nil || x < 0 {
			return ModelSpec{}, fmt.Errorf("bad price %q", s)
		}
		v[i] = x
	}
	return ModelSpec{f[0], config.Price{Input: v[0], Output: v[1], CacheRead: v[2], CacheWrite: v[3]}}, nil
}

// Build converts the setup into a validated Config and its YAML.
func (s Setup) Build() (*config.Config, []byte, error) {
	c := config.Config{Listen: strings.TrimSpace(s.Listen), DB: strings.TrimSpace(s.DB), PublicURL: strings.TrimSpace(s.PublicURL)}
	if len(s.Providers) == 0 {
		return nil, nil, errors.New("pick at least one provider")
	}
	for _, p := range s.Providers {
		pc := config.Provider{Name: p.Name, Type: p.Type, Settings: map[string]any{}}
		if p.Type == "session" {
			if strings.TrimSpace(p.Command) == "" {
				return nil, nil, fmt.Errorf("provider %q: command required", p.Name)
			}
			pc.Settings["command"] = strings.TrimSpace(p.Command)
			pc.Settings["multi_user"] = "false"
		} else {
			if strings.TrimSpace(p.EnvVar) == "" {
				return nil, nil, fmt.Errorf("provider %q: api key env var name required", p.Name)
			}
			pc.Settings["api_key_env"] = strings.TrimSpace(p.EnvVar)
			pc.Settings["base_url"] = baseURLs[p.Type]
		}
		c.Providers = append(c.Providers, pc)
		for _, m := range p.Models {
			c.Models = append(c.Models, config.Model{Name: m.Name, Provider: p.Name, Price: m.Price})
		}
	}
	b, err := yaml.Marshal(c)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := config.Parse(b)
	if err != nil {
		return nil, nil, err
	}
	return cfg, b, nil
}

// Write validates and writes the config file; it refuses to overwrite.
func (s Setup) Write(file string) (*config.Config, error) { return s.write(file, false) }

// Overwrite is Write but replaces an existing file (for a file the wizard
// itself wrote earlier in the same session).
func (s Setup) Overwrite(file string) (*config.Config, error) { return s.write(file, true) }

func (s Setup) write(file string, overwrite bool) (*config.Config, error) {
	cfg, b, err := s.Build()
	if err != nil {
		return nil, err
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if overwrite {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	f, err := os.OpenFile(file, flags, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := f.Write(b); err != nil {
		return nil, err
	}
	return cfg, nil
}
