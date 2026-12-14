// Command agentproxy-session-echo is the reference session adapter: it echoes
// the last user message back in up to three deltas. A user message equal to
// "__crash__" makes it exit, which tests use to exercise restarts.
package main

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"time"
)

type msg struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	System   string `json:"system"`
	Messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
}

func words(s string) int { return len(strings.Fields(s)) }

func main() {
	var mu sync.Mutex
	enc := json.NewEncoder(os.Stdout)
	send := func(v any) { mu.Lock(); enc.Encode(v); mu.Unlock() }
	send(map[string]any{"type": "hello", "name": "echo", "multi_user": true, "models": []string{"echo"}})
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var m msg
		if json.Unmarshal(sc.Bytes(), &m) != nil || m.Type != "request" {
			continue
		}
		last, in := "", words(m.System)
		for _, x := range m.Messages {
			in += words(x.Content)
			if x.Role == "user" {
				last = x.Content
			}
		}
		if last == "__crash__" {
			os.Exit(3)
		}
		go func() {
			if last == "" {
				send(map[string]any{"id": m.ID, "type": "error", "message": "no user message"})
				return
			}
			ws := strings.Fields(last)
			n := 3
			if len(ws) < n {
				n = len(ws)
			}
			for i := 0; i < n; i++ {
				lo, hi := i*len(ws)/n, (i+1)*len(ws)/n
				t := strings.Join(ws[lo:hi], " ")
				if i > 0 {
					t = " " + t
				}
				send(map[string]any{"id": m.ID, "type": "delta", "text": t})
			}
			if strings.HasPrefix(last, "__slow__") {
				time.Sleep(400 * time.Millisecond)
			}
			send(map[string]any{"id": m.ID, "type": "done", "stop_reason": "end_turn",
				"usage": map[string]any{"input_tokens": in, "output_tokens": len(ws)}})
		}()
	}
}
