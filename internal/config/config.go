// Package config loads and validates agentproxy.yaml.
package config

import (
	"fmt"
	"os"
	"path"

	"gopkg.in/yaml.v3"

	"github.com/Enforc3rr/agent-proxy/internal/plugin"
)

// Price is USD per 1M tokens.
type Price struct {
	Input      float64 `yaml:"input"`
	Output     float64 `yaml:"output"`
	CacheRead  float64 `yaml:"cache_read"`
	CacheWrite float64 `yaml:"cache_write"`
}

// Cost prices a usage record in USD.
func (p Price) Cost(u plugin.Usage) float64 {
	return (float64(u.InputTokens)*p.Input +
		float64(u.OutputTokens)*p.Output +
		float64(u.CacheReadTokens)*p.CacheRead +
		float64(u.CacheWriteTokens)*p.CacheWrite) / 1e6
}

// EstimateCost prices a worst-case reservation: all input at the input price.
func (p Price) EstimateCost(in, out int64) float64 {
	return (float64(in)*p.Input + float64(out)*p.Output) / 1e6
}

// DefaultReserveOutputTokens is used when a request carries no max-token field.
const DefaultReserveOutputTokens = 4096

// ReserveOutput returns the output-token estimate for requests without max_tokens.
func (c *Config) ReserveOutput() int64 {
	if c.ReserveOutputTokens > 0 {
		return int64(c.ReserveOutputTokens)
	}
	return DefaultReserveOutputTokens
}

type Provider struct {
	Name     string         `yaml:"name"`
	Type     string         `yaml:"type"`
	Settings map[string]any `yaml:"settings"`
}

type Model struct {
	Name     string `yaml:"name"`
	Provider string `yaml:"provider"`
	Upstream string `yaml:"upstream,omitempty"`
	Price    Price  `yaml:"price"`
}

// IsGlob reports whether the model name is a glob pattern.
func (m Model) IsGlob() bool {
	for _, c := range m.Name {
		if c == '*' || c == '?' || c == '[' {
			return true
		}
	}
	return false
}

type Config struct {
	Listen    string `yaml:"listen"`
	DB        string `yaml:"db"`
	PublicURL string `yaml:"public_url,omitempty"`
	// ReserveOutputTokens is the output estimate used for budget reservation
	// when a request has no max_tokens (default 4096).
	ReserveOutputTokens int        `yaml:"reserve_output_tokens,omitempty"`
	Providers           []Provider `yaml:"providers"`
	Models              []Model    `yaml:"models"`
}

// Load reads and validates a config file.
func Load(file string) (*Config, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse parses and validates config YAML.
func Parse(b []byte) (*Config, error) {
	var c Config
	if err := yaml.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8787"
	}
	if c.DB == "" {
		c.DB = "./agentproxy.db"
	}
	if c.PublicURL == "" {
		c.PublicURL = "http://" + c.Listen
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// Validate checks structural rules.
func (c *Config) Validate() error {
	provs := map[string]bool{}
	for i, p := range c.Providers {
		if p.Name == "" || p.Type == "" {
			return fmt.Errorf("providers[%d]: name and type are required", i)
		}
		if provs[p.Name] {
			return fmt.Errorf("duplicate provider name %q", p.Name)
		}
		provs[p.Name] = true
	}
	names := map[string]bool{}
	for i, m := range c.Models {
		if m.Name == "" {
			return fmt.Errorf("models[%d]: name is required", i)
		}
		if names[m.Name] {
			return fmt.Errorf("duplicate model %q", m.Name)
		}
		names[m.Name] = true
		if !provs[m.Provider] {
			return fmt.Errorf("model %q: unknown provider %q", m.Name, m.Provider)
		}
		if m.IsGlob() {
			if _, err := path.Match(m.Name, "x"); err != nil {
				return fmt.Errorf("model %q: bad glob: %w", m.Name, err)
			}
			if m.Upstream != "" {
				return fmt.Errorf("model %q: upstream must be empty for glob models", m.Name)
			}
		}
		p := m.Price
		if p.Input < 0 || p.Output < 0 || p.CacheRead < 0 || p.CacheWrite < 0 {
			return fmt.Errorf("model %q: negative price", m.Name)
		}
	}
	// A glob must not pass through the upstream name of an alias model that is
	// priced differently or lives on another provider (it would bypass that pricing).
	for _, g := range c.Models {
		if !g.IsGlob() {
			continue
		}
		for _, e := range c.Models {
			if e.IsGlob() || e.Upstream == "" || e.Upstream == e.Name {
				continue
			}
			if ok, _ := path.Match(g.Name, e.Upstream); ok && (g.Provider != e.Provider || g.Price != e.Price) {
				return fmt.Errorf("glob model %q matches the upstream name %q of model %q, which has a different price or provider", g.Name, e.Upstream, e.Name)
			}
		}
	}
	return nil
}

// Warnings lists non-fatal config problems (currently: models with a zero price,
// whose usage would be metered at $0).
func (c *Config) Warnings() []string {
	var out []string
	for _, m := range c.Models {
		if m.Price == (Price{}) {
			out = append(out, fmt.Sprintf("model %q has zero price: its usage will cost $0 against budgets", m.Name))
		}
	}
	return out
}

// Resolved is the result of resolving a requested model name.
type Resolved struct {
	Model    Model
	Upstream string
}

// Resolve finds the model config for name: exact match wins, otherwise the
// first glob in file order that matches.
func (c *Config) Resolve(name string) (Resolved, bool) {
	for _, m := range c.Models {
		if !m.IsGlob() && m.Name == name {
			return Resolved{m, upstreamOf(m, name)}, true
		}
	}
	for _, m := range c.Models {
		if m.IsGlob() {
			if ok, _ := path.Match(m.Name, name); ok {
				return Resolved{m, name}, true
			}
		}
	}
	return Resolved{}, false
}

func upstreamOf(m Model, name string) string {
	if m.Upstream != "" {
		return m.Upstream
	}
	return name
}
