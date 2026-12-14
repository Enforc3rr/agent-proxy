package openai

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Enforc3rr/agent-proxy/internal/plugin"
)

func setup(t *testing.T, up http.HandlerFunc) (*httptest.Server, *plugin.Usage, chan struct{}) {
	t.Helper()
	us := httptest.NewServer(up)
	t.Cleanup(us.Close)
	t.Setenv("TEST_OAI_KEY", "sk-oai")
	p, err := plugin.New("openai", "o", plugin.Settings{"api_key_env": "TEST_OAI_KEY", "base_url": us.URL})
	if err != nil {
		t.Fatal(err)
	}
	var u plugin.Usage
	done := make(chan struct{}, 4)
	fs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		u, _ = p.Serve(r.Context(), &plugin.Request{Wire: plugin.WireOpenAIResponses, Model: "gpt-real", Path: "/v1/responses", Header: r.Header.Clone(), Body: b}, w)
		done <- struct{}{}
	}))
	t.Cleanup(fs.Close)
	return fs, &u, done
}

func TestJSON(t *testing.T) {
	var auth, beta, model string
	fs, u, done := setup(t, func(w http.ResponseWriter, r *http.Request) {
		auth, beta = r.Header.Get("Authorization"), r.Header.Get("openai-beta")
		b, _ := io.ReadAll(r.Body)
		model = string(b)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"resp_1","usage":{"input_tokens":100,"output_tokens":20,"input_tokens_details":{"cached_tokens":40},"total_tokens":120}}`)
	})
	req, _ := http.NewRequest("POST", fs.URL, strings.NewReader(`{"model":"alias","input":"hi"}`))
	req.Header.Set("openai-beta", "responses=v1")
	req.Header.Set("Authorization", "Bearer downstream")
	http.DefaultClient.Do(req)
	<-done
	if auth != "Bearer sk-oai" || beta != "responses=v1" || !strings.Contains(model, `"gpt-real"`) {
		t.Fatalf("%s %s %s", auth, beta, model)
	}
	if *u != (plugin.Usage{InputTokens: 60, OutputTokens: 20, CacheReadTokens: 40}) {
		t.Fatalf("%+v", *u)
	}
}

func TestStream(t *testing.T) {
	release := make(chan struct{})
	fs, u, done := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\n")
		fl.Flush()
		<-release
		io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n")
		io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":10,\"output_tokens\":3,\"input_tokens_details\":{\"cached_tokens\":4}}}}\n\n")
	})
	resp, _ := http.Post(fs.URL, "application/json", strings.NewReader(`{"model":"m","stream":true}`))
	br := bufio.NewReader(resp.Body)
	l, _ := br.ReadString('\n')
	if !strings.HasPrefix(l, "event: response.created") {
		t.Fatalf("%q", l)
	}
	close(release)
	rest, _ := io.ReadAll(br)
	<-done
	if !strings.Contains(string(rest), "response.completed") {
		t.Fatal(string(rest))
	}
	if *u != (plugin.Usage{InputTokens: 6, OutputTokens: 3, CacheReadTokens: 4}) {
		t.Fatalf("%+v", *u)
	}
}

func TestError(t *testing.T) {
	fs, u, done := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		io.WriteString(w, `{"error":{"message":"bad key","type":"invalid_request_error","code":"invalid_api_key"}}`)
	})
	resp, _ := http.Post(fs.URL, "application/json", strings.NewReader(`{"model":"m"}`))
	b, _ := io.ReadAll(resp.Body)
	<-done
	if resp.StatusCode != 401 || !strings.Contains(string(b), "invalid_api_key") || *u != (plugin.Usage{}) {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
}
