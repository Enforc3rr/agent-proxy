package anthropic

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Enforc3rr/agent-proxy/internal/plugin"
)

func newProv(t *testing.T, url string) plugin.Provider {
	t.Helper()
	t.Setenv("TEST_ANTH_KEY", "sk-test")
	p, err := plugin.New("anthropic", "a", plugin.Settings{"api_key_env": "TEST_ANTH_KEY", "base_url": url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

// front serves one plugin.Request through the provider and records usage.
func front(p plugin.Provider, mk func(*http.Request) *plugin.Request, got *plugin.Usage) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := mk(r)
		u, _ := p.Serve(r.Context(), req, w)
		*got = u
	}))
}

func baseReq(r *http.Request, model, path string) *plugin.Request {
	b, _ := io.ReadAll(r.Body)
	h := r.Header.Clone()
	return &plugin.Request{Wire: plugin.WireAnthropic, Model: model, Path: path, Query: r.URL.RawQuery, Header: h, Body: b}
}

func TestJSONUsageHeadersAndRewrite(t *testing.T) {
	var gotHdr http.Header
	var gotBody map[string]any
	var gotPath string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHdr, gotPath = r.Header.Clone(), r.URL.RequestURI()
		json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("request-id", "req_1")
		io.WriteString(w, `{"id":"msg_1","type":"message","usage":{"input_tokens":12,"output_tokens":34,"cache_read_input_tokens":5,"cache_creation_input_tokens":6}}`)
	}))
	defer up.Close()
	p := newProv(t, up.URL)
	var u plugin.Usage
	fs := front(p, func(r *http.Request) *plugin.Request { return baseReq(r, "claude-real", "/v1/messages") }, &u)
	defer fs.Close()
	req, _ := http.NewRequest("POST", fs.URL+"/x?beta=true", strings.NewReader(`{"model":"alias","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("anthropic-beta", "tools-2024")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.Header.Get("request-id") != "req_1" || !strings.Contains(string(b), "msg_1") {
		t.Fatalf("response not passed through: %v %s", resp.Header, b)
	}
	if gotHdr.Get("x-api-key") != "sk-test" || gotHdr.Get("anthropic-beta") != "tools-2024" || gotHdr.Get("anthropic-version") != "2023-06-01" {
		t.Fatalf("headers: %v", gotHdr)
	}
	if gotPath != "/v1/messages?beta=true" {
		t.Fatalf("path %s", gotPath)
	}
	if gotBody["model"] != "claude-real" || gotBody["max_tokens"] != float64(5) {
		t.Fatalf("body %v", gotBody)
	}
	want := plugin.Usage{InputTokens: 12, OutputTokens: 34, CacheReadTokens: 5, CacheWriteTokens: 6}
	if u != want {
		t.Fatalf("usage %+v", u)
	}
}

func TestNoRewriteWhenSame(t *testing.T) {
	var raw string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		raw = string(b)
		io.WriteString(w, `{}`)
	}))
	defer up.Close()
	p := newProv(t, up.URL)
	var u plugin.Usage
	fs := front(p, func(r *http.Request) *plugin.Request { return baseReq(r, "m", "/v1/messages") }, &u)
	defer fs.Close()
	in := `{"b":1,  "model":"m","a":2}`
	http.Post(fs.URL, "application/json", strings.NewReader(in))
	if raw != in {
		t.Fatalf("body altered: %s", raw)
	}
}

func TestStreamingRelayAndUsage(t *testing.T) {
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", "99999")
		fl := w.(http.Flusher)
		io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":25,\"output_tokens\":1,\"cache_read_input_tokens\":3,\"cache_creation_input_tokens\":4}}}\n\n")
		fl.Flush()
		io.WriteString(w, "event: ping\ndata: {\"type\": \"ping\"}\n\n")
		fl.Flush()
		<-release
		io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"x\"}}\n\n")
		io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{},\"usage\":{\"output_tokens\":15}}\n\n")
		io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer up.Close()
	p := newProv(t, up.URL)
	var u plugin.Usage
	done := make(chan struct{})
	fs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ = p.Serve(r.Context(), baseReq(r, "m", "/v1/messages"), w)
		close(done)
	}))
	defer fs.Close()
	resp, err := http.Post(fs.URL, "application/json", strings.NewReader(`{"model":"m","stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(resp.Body)
	read := func() string {
		var sb strings.Builder
		for {
			l, err := br.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			sb.WriteString(l)
			if l == "\n" {
				return sb.String()
			}
		}
	}
	// Both events must arrive while upstream is still blocked: proves per-event flush.
	if e := read(); !strings.HasPrefix(e, "event: message_start") {
		t.Fatalf("first: %q", e)
	}
	if e := read(); !strings.HasPrefix(e, "event: ping") {
		t.Fatalf("ping not kept: %q", e)
	}
	close(release)
	rest, _ := io.ReadAll(br)
	if !strings.Contains(string(rest), "message_stop") {
		t.Fatalf("rest: %s", rest)
	}
	<-done
	want := plugin.Usage{InputTokens: 25, OutputTokens: 15, CacheReadTokens: 3, CacheWriteTokens: 4}
	if u != want {
		t.Fatalf("usage %+v", u)
	}
}

func TestErrorPassthroughAndCountTokens(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "count_tokens") {
			io.WriteString(w, `{"input_tokens":42,"usage":{"input_tokens":42}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(429)
		io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`)
	}))
	defer up.Close()
	p := newProv(t, up.URL)
	var u plugin.Usage
	path := "/v1/messages"
	fs := front(p, func(r *http.Request) *plugin.Request { return baseReq(r, "m", path) }, &u)
	defer fs.Close()
	resp, _ := http.Post(fs.URL, "application/json", strings.NewReader(`{"model":"m"}`))
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 429 || !strings.Contains(string(b), "rate_limit_error") || u != (plugin.Usage{}) {
		t.Fatalf("%d %s %+v", resp.StatusCode, b, u)
	}
	path = "/v1/messages/count_tokens"
	http.Post(fs.URL, "application/json", strings.NewReader(`{"model":"m"}`))
	if u != (plugin.Usage{}) {
		t.Fatalf("count_tokens usage %+v", u)
	}
}

func TestMissingKeyAndUnreachable(t *testing.T) {
	p, _ := plugin.New("anthropic", "a", plugin.Settings{"api_key_env": "TEST_ANTH_NOPE", "base_url": "http://127.0.0.1:1"})
	w := httptest.NewRecorder()
	if _, err := p.Serve(context.Background(), &plugin.Request{Path: "/v1/messages"}, w); err == nil || w.Code != 500 {
		t.Fatalf("missing key: %v %d", err, w.Code)
	}
	t.Setenv("TEST_ANTH_NOPE", "k")
	w = httptest.NewRecorder()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := p.Serve(ctx, &plugin.Request{Path: "/v1/messages", Body: []byte(`{}`)}, w); err == nil || w.Code != 502 {
		t.Fatalf("unreachable: %v %d", err, w.Code)
	}
	if p.MultiUser() != true || p.Kind() != plugin.KindAPI {
		t.Fatal("props")
	}
}

func TestClientDisconnectStillMetersUsage(t *testing.T) {
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":11,\"output_tokens\":1}}}\n\n")
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":77}}\n\n")
	}))
	defer up.Close()
	p := newProv(t, up.URL)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan plugin.Usage, 1)
	go func() {
		u, _ := p.Serve(ctx, &plugin.Request{Wire: plugin.WireAnthropic, Model: "m", Path: "/v1/messages", Header: http.Header{}, Body: []byte(`{"model":"m"}`), Stream: true}, httptest.NewRecorder())
		done <- u
	}()
	time.Sleep(100 * time.Millisecond)
	cancel() // client disconnects mid-stream
	time.Sleep(50 * time.Millisecond)
	close(release)
	u := <-done
	if u.InputTokens != 11 || u.OutputTokens != 77 {
		t.Fatalf("%+v", u)
	}
}
