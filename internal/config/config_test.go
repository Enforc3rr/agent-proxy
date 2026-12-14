package config

import (
	"math"
	"strings"
	"testing"

	"github.com/Enforc3rr/agent-proxy/internal/plugin"
)

const sample = `
providers:
  - {name: a, type: fake}
  - {name: b, type: fake}
models:
  - {name: "claude-*", provider: a, price: {input: 1}}
  - {name: claude-x, provider: b, upstream: real-x, price: {input: 3, output: 15, cache_read: 0.3, cache_write: 3.75}}
  - {name: "claude-s*", provider: b}
`

func TestLoadDefaultsAndResolve(t *testing.T) {
	c, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.1:8787" || c.PublicURL != "http://127.0.0.1:8787" || c.DB == "" {
		t.Fatalf("defaults: %+v", c)
	}
	r, ok := c.Resolve("claude-x")
	if !ok || r.Model.Provider != "b" || r.Upstream != "real-x" {
		t.Fatalf("exact: %+v", r)
	}
	r, ok = c.Resolve("claude-sonnet")
	if !ok || r.Model.Provider != "a" || r.Upstream != "claude-sonnet" {
		t.Fatalf("first glob: %+v", r)
	}
	if _, ok := c.Resolve("gpt"); ok {
		t.Fatal("unexpected match")
	}
}

func TestCost(t *testing.T) {
	p := Price{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75}
	got := p.Cost(plugin.Usage{InputTokens: 1e6, OutputTokens: 1e6, CacheReadTokens: 1e6, CacheWriteTokens: 1e6})
	if math.Abs(got-22.05) > 1e-9 {
		t.Fatalf("got %v", got)
	}
}

func TestValidation(t *testing.T) {
	bad := map[string]string{
		"unknown provider": "providers: [{name: a, type: t}]\nmodels: [{name: m, provider: z}]",
		"dup provider":     "providers: [{name: a, type: t},{name: a, type: t}]",
		"glob upstream":    "providers: [{name: a, type: t}]\nmodels: [{name: 'm*', provider: a, upstream: x}]",
		"missing type":     "providers: [{name: a}]",
		"dup model":        "providers: [{name: a, type: t}]\nmodels: [{name: m, provider: a},{name: m, provider: a}]",
	}
	for n, y := range bad {
		if _, err := Parse([]byte(y)); err == nil {
			t.Errorf("%s: expected error", n)
		} else if strings.TrimSpace(err.Error()) == "" {
			t.Errorf("empty err")
		}
	}
}

func TestGlobCannotShadowAliasPricing(t *testing.T) {
	_, err := Parse([]byte(`
providers: [{name: a, type: fake}]
models:
  - {name: cheap, provider: a, upstream: claude-opus-9, price: {input: 1}}
  - {name: "claude-*", provider: a, price: {input: 15}}
`))
	if err == nil || !strings.Contains(err.Error(), "claude-opus-9") {
		t.Fatal(err)
	}
	if _, err := Parse([]byte(`
providers: [{name: a, type: fake}]
models:
  - {name: same, provider: a, upstream: claude-opus-9, price: {input: 1}}
  - {name: "claude-*", provider: a, price: {input: 1}}
`)); err != nil {
		t.Fatal(err)
	}
}

func TestZeroPriceWarning(t *testing.T) {
	c, err := Parse([]byte(`
providers: [{name: a, type: fake}]
models:
  - {name: free, provider: a}
  - {name: paid, provider: a, price: {input: 1}}
`))
	if err != nil {
		t.Fatal(err)
	}
	w := c.Warnings()
	if len(w) != 1 || !strings.Contains(w[0], `"free"`) {
		t.Fatal(w)
	}
}
