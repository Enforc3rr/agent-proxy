package admin

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSetupBuildAndWrite(t *testing.T) {
	dir := t.TempDir()
	s := DefaultSetup()
	s.DB = filepath.Join(dir, "a.db")
	s.Providers = []ProviderSpec{Preset("anthropic"), Preset("openai")}
	path := filepath.Join(dir, "c.yaml")
	cfg, err := s.Write(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Models) != 6 || cfg.PublicURL != "http://127.0.0.1:8787" {
		t.Fatalf("%+v", cfg)
	}
	if _, err := s.Write(path); err == nil {
		t.Fatal("overwrote existing config")
	}
	if _, _, err := (Setup{Listen: "x", DB: "y"}).Build(); err == nil {
		t.Fatal("no providers should fail")
	}
}

func TestParse(t *testing.T) {
	m, err := ParseModel("gpt-x 1 2")
	if err != nil || m.Price.Output != 2 || m.Price.CacheRead != 0 {
		t.Fatal(m, err)
	}
	if _, err := ParseModel("gpt-x -1"); err == nil {
		t.Fatal("negative price accepted")
	}
	if got := ParseModels(" a*, b ,"); len(got) != 2 {
		t.Fatal(got)
	}
	e, err := ParseExpiry("2030-01-01")
	if err != nil || e != time.Date(2030, 1, 2, 0, 0, 0, 0, time.UTC) {
		t.Fatal(e, err)
	}
	if e, _ := ParseExpiry("none"); !e.IsZero() {
		t.Fatal("none should clear")
	}
}

func TestSetupOverwriteAndMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yaml")
	s := DefaultSetup()
	s.Providers = []ProviderSpec{Preset("anthropic")}
	if _, err := s.Write(path); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if _, err := s.Overwrite(path); err != nil {
		t.Fatal(err)
	}
}
