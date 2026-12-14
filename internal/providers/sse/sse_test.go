package sse

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Enforc3rr/agent-proxy/internal/plugin"
)

type failW struct {
	http.ResponseWriter
	n int
}

func (f *failW) Write(b []byte) (int, error) {
	f.n++
	return 0, errors.New("client gone")
}

func TestRelayKeepsParsingAfterWriteFailure(t *testing.T) {
	body := "event: a\ndata: 1\n\nevent: b\ndata: 2\n\nevent: c\ndata: 3\n\n"
	fw := &failW{ResponseWriter: httptest.NewRecorder()}
	var got []string
	err := Relay(fw, strings.NewReader(body), func(e Event) { got = append(got, e.Data) })
	if err == nil || strings.Join(got, ",") != "1,2,3" {
		t.Fatal(err, got)
	}
	if fw.n != 1 {
		t.Fatalf("kept writing after failure: %d", fw.n)
	}
}

func TestForwardHeaderAllowlist(t *testing.T) {
	in := http.Header{}
	for k, v := range map[string]string{
		"Content-Type": "application/json", "Accept": "*/*", "Accept-Encoding": "br", "Anthropic-Version": "1",
		"Anthropic-Beta": "b", "User-Agent": "ua", "X-Stainless-Os": "linux", "Openai-Beta": "x", "X-Goog-Api-Client": "g",
		"Cookie": "c", "X-Forwarded-For": "1.2.3.4", "Authorization": "Bearer k", "X-Api-Key": "k", "Connection": "close",
	} {
		in.Set(k, v)
	}
	out := ForwardHeader(in)
	for _, k := range []string{"Content-Type", "Accept", "Anthropic-Version", "Anthropic-Beta", "User-Agent", "X-Stainless-Os", "Openai-Beta", "X-Goog-Api-Client"} {
		if out.Get(k) == "" {
			t.Errorf("missing %s", k)
		}
	}
	for _, k := range []string{"Accept-Encoding", "Cookie", "X-Forwarded-For", "Authorization", "X-Api-Key", "Connection"} {
		if out.Get(k) != "" {
			t.Errorf("leaked %s", k)
		}
	}
}

func TestCopyHeadersAllowlist(t *testing.T) {
	src := http.Header{}
	for k, v := range map[string]string{
		"Content-Type": "x", "Cache-Control": "n", "Retry-After": "3", "X-Should-Retry": "true", "Request-Id": "r", "X-Request-Id": "r",
		"Anthropic-Ratelimit-Requests-Remaining": "1", "X-Ratelimit-Limit-Tokens": "2", "Openai-Processing-Ms": "5",
		"Set-Cookie": "s=1", "Server": "x", "Cf-Ray": "z", "Content-Length": "9",
	} {
		src.Set(k, v)
	}
	dst := http.Header{}
	CopyHeaders(dst, src)
	if len(dst) != 9 || dst.Get("Set-Cookie") != "" || dst.Get("Server") != "" || dst.Get("Content-Length") != "" {
		t.Fatalf("%v", dst)
	}
}

func TestDoChunkedFlushesAndParses(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[{"a":1},`))
		w.(http.Flusher).Flush()
		w.Write([]byte(`{"b":2}]`))
	}))
	defer up.Close()
	rec := httptest.NewRecorder()
	var parsed string
	err := Do(t.Context(), NewClient(), plugin.WireGemini, up.URL, http.Header{}, nil, rec, true, nil, func(b []byte) { parsed = string(b) })
	if err != nil || parsed != `[{"a":1},{"b":2}]` || rec.Body.String() != parsed || !rec.Flushed {
		t.Fatal(err, parsed, rec.Body.String(), rec.Flushed)
	}
}
