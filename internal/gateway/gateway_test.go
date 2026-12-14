package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Enforc3rr/agent-proxy/internal/config"
	"github.com/Enforc3rr/agent-proxy/internal/plugin"
	"github.com/Enforc3rr/agent-proxy/internal/store"
)

type fakeProv struct {
	name  string
	multi bool
	usage plugin.Usage
	block chan struct{} // if set, Serve waits on it
	in    chan struct{} // signalled when Serve starts
	mu    sync.Mutex
	last  *plugin.Request
}

func (f *fakeProv) Name() string    { return f.name }
func (f *fakeProv) Kind() string    { return plugin.KindAPI }
func (f *fakeProv) MultiUser() bool { return f.multi }
func (f *fakeProv) Close() error    { return nil }
func (f *fakeProv) Wires() []plugin.Wire {
	return []plugin.Wire{plugin.WireAnthropic, plugin.WireOpenAIResponses, plugin.WireGemini}
}
func (f *fakeProv) Serve(ctx context.Context, req *plugin.Request, w http.ResponseWriter) (plugin.Usage, error) {
	f.mu.Lock()
	f.last = req
	f.mu.Unlock()
	if f.in != nil {
		f.in <- struct{}{}
	}
	if f.block != nil {
		<-f.block
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	io.WriteString(w, `{"ok":true}`)
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
	return f.usage, nil
}

type env struct {
	srv  *Server
	ts   *httptest.Server
	st   *store.Store
	prov *fakeProv
}

const cfgYAML = `
providers: [{name: fk, type: fake}]
models:
  - {name: m-one, provider: fk, upstream: real-one, price: {input: 2, output: 10, cache_read: 1, cache_write: 4}}
  - {name: "g-*", provider: fk, price: {input: 1}}
  - {name: other, provider: fk}
`

func setup(t *testing.T, multi bool) *env {
	t.Helper()
	cfg, err := config.Parse([]byte(cfgYAML))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p := &fakeProv{name: "fk", multi: multi, usage: plugin.Usage{InputTokens: 1000000, OutputTokens: 100000, CacheReadTokens: 1000000, CacheWriteTokens: 250000}}
	srv, err := New(cfg, st, map[string]plugin.Provider{"fk": p})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &env{srv, ts, st, p}
}

func (e *env) user(t *testing.T, u *store.User) string {
	t.Helper()
	if err := e.st.CreateUser(u); err != nil {
		t.Fatal(err)
	}
	k, _, err := e.st.NewKey(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func (e *env) do(t *testing.T, method, path string, hdr map[string]string, body string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (e *env) msg(t *testing.T, key, model string) (*http.Response, string) {
	return e.do(t, "POST", "/v1/messages", map[string]string{"x-api-key": key}, `{"model":"`+model+`"}`)
}

func TestAuthFailuresPerWire(t *testing.T) {
	e := setup(t, true)
	key := e.user(t, &store.User{Name: "a", Models: []string{"*"}})
	// Unknown key on each wire.
	r, b := e.do(t, "POST", "/v1/messages", map[string]string{"x-api-key": "bad"}, `{"model":"m-one"}`)
	var a struct {
		Type  string
		Error struct{ Type, Message string }
	}
	json.Unmarshal([]byte(b), &a)
	if r.StatusCode != 401 || a.Type != "error" || a.Error.Type != "authentication_error" {
		t.Fatalf("anthropic: %d %s", r.StatusCode, b)
	}
	r, b = e.do(t, "POST", "/v1/responses", nil, `{"model":"m-one"}`)
	var o struct {
		Error struct{ Message, Type, Code string }
	}
	json.Unmarshal([]byte(b), &o)
	if r.StatusCode != 401 || o.Error.Code != "invalid_api_key" || o.Error.Message == "" {
		t.Fatalf("openai: %d %s", r.StatusCode, b)
	}
	r, b = e.do(t, "POST", "/v1beta/models/m-one:generateContent?key=nope", nil, `{}`)
	var g struct {
		Error struct {
			Code            int
			Message, Status string
		}
	}
	json.Unmarshal([]byte(b), &g)
	if r.StatusCode != 401 || g.Error.Code != 401 || g.Error.Status != "UNAUTHENTICATED" {
		t.Fatalf("gemini: %d %s", r.StatusCode, b)
	}
	// All four credential locations work.
	for name, c := range map[string]struct {
		path string
		h    map[string]string
	}{
		"x-api-key": {"/v1/messages", map[string]string{"x-api-key": key}},
		"bearer":    {"/v1/messages", map[string]string{"Authorization": "Bearer " + key}},
		"goog":      {"/v1/messages", map[string]string{"x-goog-api-key": key}},
		"query":     {"/v1/messages?key=" + key, nil},
	} {
		r, b := e.do(t, "POST", c.path, c.h, `{"model":"m-one"}`)
		if r.StatusCode != 200 {
			t.Errorf("%s: %d %s", name, r.StatusCode, b)
		}
	}
}

func TestRevokedDisabledExpired(t *testing.T) {
	e := setup(t, true)
	key := e.user(t, &store.User{Name: "a", Models: []string{"*"}})
	u, k, _ := e.st.LookupKey(key)
	e.st.RevokeKey(k.ID)
	if r, _ := e.msg(t, key, "m-one"); r.StatusCode != 401 {
		t.Fatal("revoked", r.StatusCode)
	}
	k2 := e.user(t, &store.User{Name: "b", Models: []string{"*"}, Disabled: true})
	if r, _ := e.msg(t, k2, "m-one"); r.StatusCode != 401 {
		t.Fatal("disabled")
	}
	k3 := e.user(t, &store.User{Name: "c", Models: []string{"*"}, ExpiresAt: time.Now().Add(-time.Hour)})
	if r, _ := e.msg(t, k3, "m-one"); r.StatusCode != 401 {
		t.Fatal("expired")
	}
	_ = u
}

func TestAllowlist403(t *testing.T) {
	e := setup(t, true)
	key := e.user(t, &store.User{Name: "a", Models: []string{"g-*"}})
	if r, _ := e.msg(t, key, "g-1"); r.StatusCode != 200 {
		t.Fatal("glob allowed", r.StatusCode)
	}
	r, b := e.msg(t, key, "m-one")
	if r.StatusCode != 403 || !strings.Contains(b, "permission_error") {
		t.Fatal(r.StatusCode, b)
	}
	k2 := e.user(t, &store.User{Name: "none"})
	if r, _ := e.msg(t, k2, "m-one"); r.StatusCode != 403 {
		t.Fatal("empty allowlist = none")
	}
	if r, _ := e.msg(t, key, "unknown"); r.StatusCode != 404 {
		t.Fatal("unknown model", r.StatusCode)
	}
}

func TestBudgetAndTokenLimit(t *testing.T) {
	e := setup(t, true)
	// cost per call: 2 + 1 + 1 + 1 = 5 USD; 2.35M tokens
	kb := e.user(t, &store.User{Name: "b", Models: []string{"*"}, BudgetUSD: 5, BudgetPeriod: "day"})
	if r, _ := e.msg(t, kb, "m-one"); r.StatusCode != 200 {
		t.Fatal("first", r.StatusCode)
	}
	r, b := e.msg(t, kb, "m-one")
	if r.StatusCode != 429 || !strings.Contains(b, "budget exhausted") || !strings.Contains(b, "rate_limit_error") {
		t.Fatal(r.StatusCode, b)
	}
	kt := e.user(t, &store.User{Name: "t", Models: []string{"*"}, TokenLimit: 2000000, TokenPeriod: "month"})
	if r, _ := e.msg(t, kt, "m-one"); r.StatusCode != 200 {
		t.Fatal("first")
	}
	r, b = e.do(t, "POST", "/v1/responses", map[string]string{"Authorization": "Bearer " + kt}, `{"model":"m-one"}`)
	if r.StatusCode != 429 || !strings.Contains(b, "token limit") {
		t.Fatal(r.StatusCode, b)
	}
}

func TestRPM(t *testing.T) {
	e := setup(t, true)
	key := e.user(t, &store.User{Name: "a", Models: []string{"*"}, RPM: 2})
	for i := 0; i < 2; i++ {
		if r, _ := e.msg(t, key, "m-one"); r.StatusCode != 200 {
			t.Fatal(r.StatusCode)
		}
	}
	r, _ := e.msg(t, key, "m-one")
	ra := r.Header.Get("Retry-After")
	if r.StatusCode != 429 || ra == "" || strings.ContainsAny(ra, ".-") || ra == "0" {
		t.Fatalf("%d retry-after=%q", r.StatusCode, ra)
	}
	// Window slides.
	e.srv.now = func() time.Time { return time.Now().Add(61 * time.Second) }
	if r, _ := e.msg(t, key, "m-one"); r.StatusCode != 200 {
		t.Fatal("after window", r.StatusCode)
	}
}

func TestConcurrency(t *testing.T) {
	e := setup(t, true)
	e.prov.block = make(chan struct{})
	e.prov.in = make(chan struct{}, 4)
	key := e.user(t, &store.User{Name: "a", Models: []string{"*"}, MaxConcurrent: 1})
	done := make(chan int)
	go func() { r, _ := e.msg(t, key, "m-one"); done <- r.StatusCode }()
	<-e.prov.in
	r, b := e.msg(t, key, "m-one")
	if r.StatusCode != 429 || !strings.Contains(b, "concurrent") {
		t.Fatal(r.StatusCode, b)
	}
	close(e.prov.block)
	if c := <-done; c != 200 {
		t.Fatal(c)
	}
	if r, _ := e.msg(t, key, "m-one"); r.StatusCode != 200 {
		t.Fatal("slot not released", r.StatusCode)
	}
}

func TestUsageRowAndStripping(t *testing.T) {
	e := setup(t, true)
	key := e.user(t, &store.User{Name: "a", Models: []string{"*"}})
	r, _ := e.do(t, "POST", "/v1/messages?key="+key+"&alt=sse", map[string]string{
		"x-api-key": key, "Authorization": "Bearer " + key, "x-goog-api-key": key, "anthropic-version": "2023-06-01",
	}, `{"model":"m-one","stream":true}`)
	if r.StatusCode != 200 {
		t.Fatal(r.StatusCode)
	}
	req := e.prov.last
	for _, h := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
		if req.Header.Get(h) != "" {
			t.Errorf("%s leaked", h)
		}
	}
	if req.Header.Get("anthropic-version") != "2023-06-01" || strings.Contains(req.Query, "key") || req.Query != "alt=sse" {
		t.Errorf("headers/query: %v %q", req.Header, req.Query)
	}
	if req.Model != "real-one" || !req.Stream || req.Wire != plugin.WireAnthropic || req.UserID != "a" {
		t.Errorf("%+v", req)
	}
	rows, _ := e.st.ListUsage(0)
	if len(rows) != 1 {
		t.Fatal(len(rows))
	}
	w := rows[0]
	// 1M*2 + 0.1M*10 + 1M*1 + 0.25M*4 = 2+1+1+1 = 5
	if w.CostUSD < 4.999999 || w.CostUSD > 5.000001 || w.Model != "m-one" || w.Provider != "fk" || w.Status != 200 || w.InputTokens != 1000000 || w.Wire != "anthropic" {
		t.Fatalf("%+v", w)
	}
	// Glob model passes through with its own price, upstream = requested name.
	e.do(t, "POST", "/v1/messages", map[string]string{"x-api-key": key}, `{"model":"g-9"}`)
	if e.prov.last.Model != "g-9" {
		t.Fatal(e.prov.last.Model)
	}
	// count_tokens is free.
	e.do(t, "POST", "/v1/messages/count_tokens", map[string]string{"x-api-key": key}, `{"model":"m-one"}`)
	rows, _ = e.st.ListUsage(0)
	if rows[2].CostUSD != 0 {
		t.Fatalf("count_tokens cost %v", rows[2].CostUSD)
	}
}

func TestGeminiPath(t *testing.T) {
	e := setup(t, true)
	key := e.user(t, &store.User{Name: "a", Models: []string{"*"}})
	r, _ := e.do(t, "POST", "/v1beta/models/m-one:streamGenerateContent?alt=sse", map[string]string{"x-goog-api-key": key}, `{}`)
	if r.StatusCode != 200 || !e.prov.last.Stream || e.prov.last.Wire != plugin.WireGemini || e.prov.last.Model != "real-one" {
		t.Fatalf("%d %+v", r.StatusCode, e.prov.last)
	}
	r, b := e.do(t, "POST", "/v1beta/models/other:generateContent", map[string]string{"x-goog-api-key": key}, `{}`)
	if r.StatusCode != 200 {
		t.Fatal(b)
	}
	k2 := e.user(t, &store.User{Name: "b", Models: []string{"g-*"}})
	r, b = e.do(t, "POST", "/v1beta/models/m-one:generateContent", map[string]string{"x-goog-api-key": k2}, `{}`)
	var g struct {
		Error struct {
			Code   int
			Status string
		}
	}
	json.Unmarshal([]byte(b), &g)
	if r.StatusCode != 403 || g.Error.Status != "PERMISSION_DENIED" || g.Error.Code != 403 {
		t.Fatal(b)
	}
}

func TestOpenAIErrorShape(t *testing.T) {
	e := setup(t, true)
	key := e.user(t, &store.User{Name: "a", Models: []string{"g-*"}})
	_, b := e.do(t, "POST", "/v1/responses", map[string]string{"Authorization": "Bearer " + key}, `{"model":"m-one"}`)
	var o struct {
		Error struct{ Message, Type, Code string }
	}
	json.Unmarshal([]byte(b), &o)
	if o.Error.Type != "permission_error" || o.Error.Code != "model_not_allowed" || o.Error.Message == "" {
		t.Fatal(b)
	}
}

func TestModelsListing(t *testing.T) {
	e := setup(t, true)
	key := e.user(t, &store.User{Name: "a", Models: []string{"m-one", "g-*"}})
	_, b := e.do(t, "GET", "/v1/models", map[string]string{"x-api-key": key}, "")
	var a struct {
		Data []struct{ ID, Type string }
	}
	json.Unmarshal([]byte(b), &a)
	if len(a.Data) != 2 || a.Data[0].ID != "m-one" || a.Data[1].ID != "g-*" || a.Data[0].Type != "model" {
		t.Fatal(b)
	}
	_, b = e.do(t, "GET", "/v1/models?format=openai", map[string]string{"Authorization": "Bearer " + key}, "")
	var o struct {
		Object string
		Data   []struct{ ID, Object string }
	}
	json.Unmarshal([]byte(b), &o)
	if o.Object != "list" || len(o.Data) != 2 || o.Data[0].Object != "model" {
		t.Fatal(b)
	}
	r, _ := e.do(t, "GET", "/v1/models", nil, "")
	if r.StatusCode != 401 {
		t.Fatal(r.StatusCode)
	}
	r, b = e.do(t, "GET", "/healthz", nil, "")
	if r.StatusCode != 200 || !strings.Contains(b, "ok") {
		t.Fatal(b)
	}
}

func TestMultiUserGuardrail(t *testing.T) {
	cfg, _ := config.Parse([]byte(cfgYAML))
	st, _ := store.Open(filepath.Join(t.TempDir(), "g.db"))
	defer st.Close()
	p := &fakeProv{name: "fk", multi: false}
	provs := map[string]plugin.Provider{"fk": p}
	st.CreateUser(&store.User{Name: "a", Models: []string{"m-*", "g-*"}})
	st.CreateUser(&store.User{Name: "b", Models: []string{"m-one"}})
	st.CreateUser(&store.User{Name: "c", Models: []string{"zzz"}})
	st.CreateUser(&store.User{Name: "d", Models: []string{"*"}, Disabled: true})
	if _, err := New(cfg, st, provs); err == nil || !strings.Contains(err.Error(), "a, b") {
		t.Fatalf("want guardrail error, got %v", err)
	}
	// Helper for CLI: single reachable user is fine.
	users, _ := st.ListUsers()
	if err := CheckMultiUser(cfg, provs, users[:1]); err != nil {
		t.Fatal(err)
	}
	// Multi-user provider is fine.
	p.multi = true
	if _, err := New(cfg, st, provs); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidModelNames(t *testing.T) {
	e := setup(t, true)
	key := e.user(t, &store.User{Name: "a", Models: []string{"*"}})
	for _, m := range []string{"a/b", "a b", "../x", "a?x=1", strings.Repeat("a", 129)} {
		if r, _ := e.msg(t, key, m); r.StatusCode != 400 {
			t.Fatalf("anthropic %q: %d", m, r.StatusCode)
		}
	}
	r, b := e.do(t, "POST", "/v1/responses", map[string]string{"Authorization": "Bearer " + key}, `{"model":"x/y"}`)
	if r.StatusCode != 400 || !strings.Contains(b, `"code"`) {
		t.Fatal(r.StatusCode, b)
	}
	for _, p := range []string{"/v1beta/models/a%2Fb:generateContent", "/v1beta/models/a%3Fb:generateContent", "/v1beta/models/a:b:generateContent"} {
		r, b := e.do(t, "POST", p, map[string]string{"x-goog-api-key": key}, `{}`)
		if r.StatusCode != 400 || !strings.Contains(b, `"status"`) {
			t.Fatal(p, r.StatusCode, b)
		}
	}
	if r, _ := e.msg(t, key, "m-one"); r.StatusCode != 200 {
		t.Fatal(r.StatusCode)
	}
}

func TestMultiUserRuntimeCheck(t *testing.T) {
	e := setup(t, false)
	k1 := e.user(t, &store.User{Name: "a", Models: []string{"*"}})
	if r, _ := e.msg(t, k1, "m-one"); r.StatusCode != 200 {
		t.Fatal(r.StatusCode)
	}
	// A second user appears behind the server's back; cached count hides it for 10s.
	k2 := e.user(t, &store.User{Name: "b", Models: []string{"m-*"}})
	if r, _ := e.msg(t, k2, "m-one"); r.StatusCode != 200 {
		t.Fatal("cached", r.StatusCode)
	}
	base := time.Now()
	e.srv.now = func() time.Time { return base.Add(11 * time.Second) }
	r, b := e.msg(t, k1, "m-one")
	if r.StatusCode != 403 || !strings.Contains(b, "multiple users") {
		t.Fatal(r.StatusCode, b)
	}
}

func TestRPMNotConsumedByRejectedRequests(t *testing.T) {
	e := setup(t, true)
	e.prov.block = make(chan struct{})
	e.prov.in = make(chan struct{}, 4)
	key := e.user(t, &store.User{Name: "a", Models: []string{"*"}, RPM: 2, MaxConcurrent: 1})
	done := make(chan int)
	go func() { r, _ := e.msg(t, key, "m-one"); done <- r.StatusCode }()
	<-e.prov.in
	for i := 0; i < 3; i++ { // rejected by concurrency; must not use RPM slots
		if r, _ := e.msg(t, key, "m-one"); r.StatusCode != 429 {
			t.Fatal(r.StatusCode)
		}
	}
	close(e.prov.block)
	<-done
	if r, _ := e.msg(t, key, "m-one"); r.StatusCode != 200 {
		t.Fatal("rpm slots were burned", r.StatusCode)
	}
}

func TestUsageInsertRetriesAndDumpsRow(t *testing.T) {
	e := setup(t, true)
	key := e.user(t, &store.User{Name: "a", Models: []string{"*"}})
	calls := 0
	real := e.srv.insert
	e.srv.insert = func(u *store.Usage) error {
		calls++
		if calls < 3 {
			return io.ErrClosedPipe
		}
		return real(u)
	}
	if r, _ := e.msg(t, key, "m-one"); r.StatusCode != 200 {
		t.Fatal(r.StatusCode)
	}
	rows, _ := e.st.ListUsage(0)
	if calls != 3 || len(rows) != 1 {
		t.Fatal(calls, len(rows))
	}
	calls = -100 // always fail
	e.srv.insert = func(u *store.Usage) error { calls++; return io.ErrClosedPipe }
	r, w, _ := os.Pipe()
	old := os.Stderr
	os.Stderr = w
	e.msg(t, key, "m-one")
	os.Stderr = old
	w.Close()
	out, _ := io.ReadAll(r)
	if !strings.Contains(string(out), `"Model":"m-one"`) || calls != -97 {
		t.Fatal(calls, string(out))
	}
}
