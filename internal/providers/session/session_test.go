package session

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Enforc3rr/agent-proxy/internal/plugin"
)

func buildEcho(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "echo")
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/Enforc3rr/agent-proxy/cmd/agentproxy-session-echo").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

func newProv(t *testing.T, settings plugin.Settings) (plugin.Provider, *httptest.Server) {
	t.Helper()
	settings["command"] = buildEcho(t)
	p, err := plugin.New("session", "echo", settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	fs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		wire := plugin.WireAnthropic
		if strings.Contains(r.URL.Path, "responses") {
			wire = plugin.WireOpenAIResponses
		}
		var s struct{ Stream bool }
		json.Unmarshal(b, &s)
		p.Serve(r.Context(), &plugin.Request{Wire: wire, Model: "echo", Path: r.URL.Path, Body: b, Stream: s.Stream}, w)
	}))
	t.Cleanup(fs.Close)
	return p, fs
}

func post(t *testing.T, url, body string) (int, string) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestMultiUser(t *testing.T) {
	p, _ := newProv(t, plugin.Settings{"multi_user": "true"})
	if !p.MultiUser() || p.Kind() != plugin.KindSession {
		t.Fatal("expected multi user")
	}
	p2, _ := newProv(t, plugin.Settings{})
	if p2.MultiUser() {
		t.Fatal("config default must be false")
	}
}

func TestAnthropicNonStream(t *testing.T) {
	_, fs := newProv(t, plugin.Settings{})
	code, body := post(t, fs.URL+"/v1/messages", `{"model":"echo","system":[{"type":"text","text":"be nice"}],"messages":[{"role":"user","content":"ignored"},{"role":"assistant","content":"ok"},{"role":"user","content":[{"type":"text","text":"one two three four"},{"type":"image"}]}]}`)
	var r struct {
		Type    string
		Role    string
		Content []struct{ Text string }
		Usage   map[string]int
	}
	if code != 200 || json.Unmarshal([]byte(body), &r) != nil {
		t.Fatal(code, body)
	}
	if r.Type != "message" || r.Content[0].Text != "one two three four" || r.Usage["output_tokens"] != 4 || r.Usage["input_tokens"] != 2+1+1+4 {
		t.Fatalf("%s", body)
	}
}

func TestAnthropicStream(t *testing.T) {
	_, fs := newProv(t, plugin.Settings{})
	code, body := post(t, fs.URL+"/v1/messages", `{"model":"echo","stream":true,"messages":[{"role":"user","content":"alpha beta gamma"}]}`)
	if code != 200 {
		t.Fatal(code, body)
	}
	var order []string
	var text strings.Builder
	var usage string
	for _, blk := range strings.Split(strings.TrimSpace(body), "\n\n") {
		lines := strings.SplitN(blk, "\n", 2)
		name := strings.TrimPrefix(lines[0], "event: ")
		if name != "content_block_delta" || len(order) == 0 || order[len(order)-1] != name {
			order = append(order, name)
		}
		var d struct {
			Delta struct{ Text string }
			Usage json.RawMessage
		}
		json.Unmarshal([]byte(strings.TrimPrefix(lines[1], "data: ")), &d)
		text.WriteString(d.Delta.Text)
		if name == "message_delta" {
			usage = string(d.Usage)
		}
	}
	want := "message_start,content_block_start,content_block_delta,content_block_stop,message_delta,message_stop"
	if strings.Join(order, ",") != want || text.String() != "alpha beta gamma" || !strings.Contains(usage, `"output_tokens":3`) {
		t.Fatalf("%v %q %s", order, text.String(), usage)
	}
}

func TestResponses(t *testing.T) {
	_, fs := newProv(t, plugin.Settings{})
	in := `{"model":"echo","instructions":"sys","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello big world"}]}]%s}`
	code, body := post(t, fs.URL+"/v1/responses", fmt.Sprintf(in, ""))
	var r struct {
		Status string
		Output []struct{ Content []struct{ Text string } }
		Usage  struct {
			In  int `json:"input_tokens"`
			Out int `json:"output_tokens"`
		}
	}
	if code != 200 || json.Unmarshal([]byte(body), &r) != nil || r.Status != "completed" || r.Output[0].Content[0].Text != "hello big world" || r.Usage.Out != 3 || r.Usage.In != 4 {
		t.Fatal(code, body)
	}
	code, body = post(t, fs.URL+"/v1/responses", fmt.Sprintf(in, `,"stream":true`))
	var types []string
	var text strings.Builder
	for _, blk := range strings.Split(strings.TrimSpace(body), "\n\n") {
		var d struct {
			Type  string
			Delta string
		}
		json.Unmarshal([]byte(strings.SplitN(blk, "data: ", 2)[1]), &d)
		types = append(types, d.Type)
		text.WriteString(d.Delta)
	}
	j := strings.Join(types, ",")
	if code != 200 || text.String() != "hello big world" || !strings.Contains(j, "response.created,") ||
		!strings.Contains(j, "response.output_text.delta,response.output_text.delta,response.output_text.delta,response.output_text.done") ||
		!strings.HasSuffix(j, "response.completed") || !strings.Contains(body, `"output_tokens":3`) {
		t.Fatal(code, j, body)
	}
	code, body = post(t, fs.URL+"/v1/responses", `{"model":"echo","input":"plain string"}`)
	if code != 200 || !strings.Contains(body, "plain string") {
		t.Fatal(code, body)
	}
}

func TestBadRequestAndAdapterError(t *testing.T) {
	_, fs := newProv(t, plugin.Settings{})
	if code, body := post(t, fs.URL+"/v1/messages", `{"messages":[]}`); code != 400 || !strings.Contains(body, `"type":"error"`) {
		t.Fatal(code, body)
	}
	if code, body := post(t, fs.URL+"/v1/messages", `{"messages":[{"role":"assistant","content":"x"}]}`); code != 502 || !strings.Contains(body, "no user message") {
		t.Fatal(code, body)
	}
	if code, body := post(t, fs.URL+"/v1/messages/count_tokens", `{"messages":[{"role":"user","content":"abcdefgh"}]}`); code != 200 || !strings.Contains(body, `"input_tokens":2`) {
		t.Fatal(code, body)
	}
}

func TestConcurrent(t *testing.T) {
	_, fs := newProv(t, plugin.Settings{})
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			msg := fmt.Sprintf("req%d word word", i)
			var url, body string
			if i%2 == 0 {
				url, body = "/v1/messages", fmt.Sprintf(`{"stream":%v,"messages":[{"role":"user","content":%q}]}`, i%4 == 0, msg)
			} else {
				url, body = "/v1/responses", fmt.Sprintf(`{"stream":%v,"input":%q}`, i%3 == 0, msg)
			}
			code, out := post(t, fs.URL+url, body)
			want := fmt.Sprintf("req%d", i)
			if code != 200 || !strings.Contains(out, want) {
				t.Errorf("req %d: %d %s", i, code, out)
			}
			// the concatenated words must not mix with other requests
			for j := 0; j < 40; j++ {
				if j != i && strings.Contains(out, fmt.Sprintf("req%d ", j)) {
					t.Errorf("req %d got data of %d", i, j)
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestRestartAfterCrash(t *testing.T) {
	_, fs := newProv(t, plugin.Settings{})
	if code, _ := post(t, fs.URL+"/v1/messages", `{"messages":[{"role":"user","content":"hi there"}]}`); code != 200 {
		t.Fatal(code)
	}
	code, body := post(t, fs.URL+"/v1/messages", `{"messages":[{"role":"user","content":"__crash__"}]}`)
	if code != 502 {
		t.Fatalf("crash request: %d %s", code, body)
	}
	if code, body := post(t, fs.URL+"/v1/messages", `{"messages":[{"role":"user","content":"back again"}]}`); code != 200 || !strings.Contains(body, "back again") {
		t.Fatalf("after restart: %d %s", code, body)
	}
}

func TestCloseAndMissingCommand(t *testing.T) {
	p, _ := newProv(t, plugin.Settings{})
	p.Close()
	w := httptest.NewRecorder()
	if _, err := p.Serve(context.Background(), &plugin.Request{Wire: plugin.WireAnthropic, Body: []byte(`{"messages":[{"role":"user","content":"x"}]}`)}, w); err == nil || w.Code != 502 {
		t.Fatalf("serve after close: %v %d", err, w.Code)
	}
	if _, err := plugin.New("session", "x", plugin.Settings{}); err == nil {
		t.Fatal("want error for missing command")
	}
	if _, err := plugin.New("session", "x", plugin.Settings{"command": "/nonexistent/adapter"}); err == nil {
		t.Fatal("want error for bad command")
	}
}

func TestSlowConsumerDoesNotBlockOthers(t *testing.T) {
	script := filepath.Join(t.TempDir(), "adapter.sh")
	src := `#!/bin/sh
echo '{"type":"hello","name":"x","multi_user":true}'
while read -r line; do
  id=$(echo "$line" | sed 's/.*"id":"\([^"]*\)".*/\1/')
  case "$line" in
  *flood*) i=0; while [ $i -lt 300 ]; do echo "{\"id\":\"$id\",\"type\":\"delta\",\"text\":\"x\"}"; i=$((i+1)); done ;;
  esac
  echo "{\"id\":\"$id\",\"type\":\"done\"}"
done
`
	if err := os.WriteFile(script, []byte(src), 0o755); err != nil {
		t.Fatal(err)
	}
	pr, err := startProc(script, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer pr.kill()
	slow, relSlow, err := pr.send(map[string]any{"note": "flood"}) // never consumed
	if err != nil {
		t.Fatal(err)
	}
	defer relSlow()
	fast, relFast, err := pr.send(map[string]any{"note": "quick"})
	if err != nil {
		t.Fatal(err)
	}
	defer relFast()
	deadline := time.After(5 * time.Second)
	for {
		if m, ok := fast.pop(); ok {
			if m.Type != "done" {
				t.Fatal(m)
			}
			break
		}
		select {
		case <-fast.sig:
		case <-deadline:
			t.Fatal("fast request blocked behind slow consumer")
		}
	}
	slow.mu.Lock()
	n := len(slow.q)
	slow.mu.Unlock()
	if n != 301 {
		t.Fatalf("slow queue has %d", n)
	}
}

func TestDisconnectStillReturnsAdapterUsage(t *testing.T) {
	p, _ := newProv(t, plugin.Settings{"multi_user": "true"})
	ctx, cancel := context.WithCancel(context.Background())
	rec := httptest.NewRecorder()
	body := `{"model":"echo","stream":true,"max_tokens":9,"messages":[{"role":"user","content":"__slow__ one two three four"}]}`
	go func() { time.Sleep(150 * time.Millisecond); cancel() }()
	u, err := p.Serve(ctx, &plugin.Request{Wire: plugin.WireAnthropic, Model: "echo", Path: "/v1/messages", Body: []byte(body), Stream: true}, rec)
	if err != nil || u.OutputTokens != 5 || u.InputTokens != 5 {
		t.Fatalf("%+v %v", u, err)
	}
}

func TestAdapterEnvIsMinimal(t *testing.T) {
	t.Setenv("SECRET_UPSTREAM_KEY", "s3")
	t.Setenv("LISTED_VAR", "ok")
	env := strings.Join(adapterEnv([]string{"LISTED_VAR"}), "\n")
	if strings.Contains(env, "SECRET_UPSTREAM_KEY") || !strings.Contains(env, "LISTED_VAR=ok") || !strings.Contains(env, "PATH=") {
		t.Fatal(env)
	}
}
