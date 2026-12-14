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

type Provider struct {
	Name     string         `yaml:"name"`
	Type     string         `yaml:"type"`
	Settings map[string]any `yaml:"settings"`
}

type Model struct {
	Name     string `yaml:"name"`
	Provider string `yaml:"provider"`
	Upstream string `yaml:"upstream"`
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
	Listen    string     `yaml:"listen"`
	DB        string     `yaml:"db"`
	PublicURL string     `yaml:"public_url"`
	Providers []Provider `yaml:"providers"`
	Models    []Model    `yaml:"models"`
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
	return nil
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
