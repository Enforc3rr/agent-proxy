package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func open(t *testing.T) *Store {
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestUsersAndKeys(t *testing.T) {
	s := open(t)
	u := &User{Name: "alice", Models: []string{"claude-*", "gpt-5*"}, BudgetUSD: 5, BudgetPeriod: "day", RPM: 3}
	if err := s.CreateUser(u); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateUser(&User{Name: "alice"}); err == nil {
		t.Fatal("dup user")
	}
	if err := s.CreateUser(&User{Name: "bad", BudgetUSD: 1}); err == nil {
		t.Fatal("budget without period")
	}
	u.Disabled = true
	u.ExpiresAt = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := s.UpdateUser(u); err != nil {
		t.Fatal(err)
	}
	g, err := s.GetUserByName("alice")
	if err != nil || !g.Disabled || !g.ExpiresAt.Equal(u.ExpiresAt) || len(g.Models) != 2 || g.RPM != 3 {
		t.Fatalf("%+v %v", g, err)
	}
	plain, k, err := s.NewKey(u.ID)
	if err != nil || !strings.HasPrefix(plain, "ap-") || len(plain) < 40 {
		t.Fatal(plain, err)
	}
	gu, gk, err := s.LookupKey(plain)
	if err != nil || gu.ID != u.ID || gk.ID != k.ID {
		t.Fatal(err)
	}
	if _, _, err := s.LookupKey("ap-nope"); err != ErrNotFound {
		t.Fatal(err)
	}
	if err := s.RevokeKey(k.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.LookupKey(plain); err != ErrNotFound {
		t.Fatal("revoked key still works")
	}
	if err := s.RevokeKey(999); err != ErrNotFound {
		t.Fatal(err)
	}
	ks, _ := s.ListKeys(u.ID)
	if len(ks) != 1 || ks[0].RevokedAt.IsZero() {
		t.Fatal("list keys")
	}
}

func TestPeriodStart(t *testing.T) {
	now := time.Date(2026, 12, 16, 15, 4, 5, 0, time.UTC) // Wednesday
	cases := map[string]time.Time{
		"day":   time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC),
		"week":  time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC),
		"month": time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		"total": {},
	}
	for p, want := range cases {
		if got := PeriodStart(p, now); !got.Equal(want) {
			t.Errorf("%s: %v want %v", p, got, want)
		}
	}
	sun := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	if got := PeriodStart("week", sun); got.Day() != 14 {
		t.Errorf("sunday week start %v", got)
	}
}

func TestUsageSumsAndReport(t *testing.T) {
	s := open(t)
	a := &User{Name: "a"}
	b := &User{Name: "b"}
	s.CreateUser(a)
	s.CreateUser(b)
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	ins := func(u *User, m string, tm time.Time, in int64, cost float64) {
		if err := s.InsertUsage(&Usage{Time: tm, UserID: u.ID, Provider: "p", Model: m, Wire: "anthropic", Path: "/v1/messages", Status: 200, InputTokens: in, OutputTokens: 1, CostUSD: cost}); err != nil {
			t.Fatal(err)
		}
	}
	ins(a, "m1", t0, 10, 1)
	ins(a, "m2", t0.Add(48*time.Hour), 20, 2)
	ins(b, "m1", t0, 5, 4)
	c, tok, err := s.Spent(a.ID, time.Time{})
	if err != nil || c != 3 || tok != 32 {
		t.Fatal(c, tok, err)
	}
	c, tok, _ = s.Spent(a.ID, t0.Add(24*time.Hour))
	if c != 2 || tok != 21 {
		t.Fatal(c, tok)
	}
	r, err := s.Report("model", 0, time.Time{})
	if err != nil || len(r) != 2 || r[0].Group != "m1" || r[0].CostUSD != 5 || r[0].Requests != 2 {
		t.Fatalf("%+v %v", r, err)
	}
	r, _ = s.Report("user", 0, t0.Add(time.Hour))
	if len(r) != 1 || r[0].Group != "a" {
		t.Fatalf("%+v", r)
	}
	r, _ = s.Report("day", a.ID, time.Time{})
	if len(r) != 2 || r[0].Group != "2026-12-01" {
		t.Fatalf("%+v", r)
	}
	if _, err := s.Report("x", 0, time.Time{}); err == nil {
		t.Fatal("bad group")
	}
}
