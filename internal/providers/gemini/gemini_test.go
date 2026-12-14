package gemini

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Enforc3rr/agent-proxy/internal/plugin"
)

func setup(t *testing.T, model string, up http.HandlerFunc) (*httptest.Server, *plugin.Usage, chan struct{}) {
	t.Helper()
	us := httptest.NewServer(up)
	t.Cleanup(us.Close)
	t.Setenv("TEST_GEM_KEY", "g-key")
	p, err := plugin.New("gemini", "g", plugin.Settings{"api_key_env": "TEST_GEM_KEY", "base_url": us.URL})
	if err != nil {
		t.Fatal(err)
	}
	var u plugin.Usage
	done := make(chan struct{}, 4)
	fs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		u, _ = p.Serve(r.Context(), &plugin.Request{Wire: plugin.WireGemini, Model: model, Path: r.URL.Path, Query: r.URL.RawQuery, Header: r.Header.Clone(), Body: b}, w)
		done <- struct{}{}
	}))
	t.Cleanup(fs.Close)
	return fs, &u, done
}

func TestPathRewriteHeaderUsage(t *testing.T) {
	var path, key string
	fs, u, done := setup(t, "gemini-real", func(w http.ResponseWriter, r *http.Request) {
		path, key = r.URL.RequestURI(), r.Header.Get("x-goog-api-key")
		io.WriteString(w, `{"candidates":[],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":10,"thoughtsTokenCount":5,"cachedContentTokenCount":30,"totalTokenCount":115}}`)
	})
	req, _ := http.NewRequest("POST", fs.URL+"/v1beta/models/alias:generateContent", strings.NewReader(`{}`))
	req.Header.Set("x-goog-api-key", "downstream")
	http.DefaultClient.Do(req)
	<-done
	if path != "/v1beta/models/gemini-real:generateContent" || key != "g-key" {
		t.Fatalf("%s %s", path, key)
	}
	if *u != (plugin.Usage{InputTokens: 70, OutputTokens: 15, CacheReadTokens: 30}) {
		t.Fatalf("%+v", *u)
	}
}

func TestNoRewriteSameModel(t *testing.T) {
	var path string
	fs, _, done := setup(t, "m1", func(w http.ResponseWriter, r *http.Request) { path = r.URL.Path; io.WriteString(w, `{}`) })
	http.Post(fs.URL+"/v1beta/models/m1:generateContent", "application/json", strings.NewReader(`{}`))
	<-done
	if path != "/v1beta/models/m1:generateContent" {
		t.Fatal(path)
	}
}

func TestStream(t *testing.T) {
	release := make(chan struct{})
	var q string
	fs, u, done := setup(t, "m", func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.RawQuery
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		io.WriteString(w, "data: {\"candidates\":[{}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":1}}\n\n")
		fl.Flush()
		<-release
		io.WriteString(w, "data: {\"candidates\":[{}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":7,\"thoughtsTokenCount\":2}}\n\n")
	})
	resp, _ := http.Post(fs.URL+"/v1beta/models/m:streamGenerateContent?alt=sse", "application/json", strings.NewReader(`{}`))
	br := bufio.NewReader(resp.Body)
	l, _ := br.ReadString('\n')
	if !strings.HasPrefix(l, "data: ") {
		t.Fatalf("%q", l)
	}
	close(release)
	io.ReadAll(br)
	<-done
	if q != "alt=sse" || *u != (plugin.Usage{InputTokens: 10, OutputTokens: 9}) {
		t.Fatalf("%s %+v", q, *u)
	}
}

func TestArrayStreamAndError(t *testing.T) {
	fs, u, done := setup(t, "m", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("bad") != "" {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"code":400,"message":"nope","status":"INVALID_ARGUMENT"}}`)
			return
		}
		io.WriteString(w, `[{"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1}},{"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":4}}]`)
	})
	http.Post(fs.URL+"/v1beta/models/m:streamGenerateContent", "application/json", strings.NewReader(`{}`))
	<-done
	if *u != (plugin.Usage{InputTokens: 3, OutputTokens: 4}) {
		t.Fatalf("%+v", *u)
	}
	resp, _ := http.Post(fs.URL+"/v1beta/models/m:generateContent?bad=1", "application/json", strings.NewReader(`{}`))
	b, _ := io.ReadAll(resp.Body)
	<-done
	if resp.StatusCode != 400 || !strings.Contains(string(b), "INVALID_ARGUMENT") || *u != (plugin.Usage{}) {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
}

func TestRewritePathEscapesAndIsLiteral(t *testing.T) {
	got := rewritePath("/v1beta/models/alias:streamGenerateContent", "a/b?x=$1")
	if got != "/v1beta/models/a%2Fb%3Fx=$1:streamGenerateContent" {
		t.Fatal(got)
	}
}
