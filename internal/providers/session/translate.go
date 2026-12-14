package session

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Enforc3rr/agent-proxy/internal/plugin"
	"github.com/Enforc3rr/agent-proxy/internal/providers/sse"
)

func randID(prefix string) string {
	b := make([]byte, 12)
	rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

// textOf extracts text from a string or an array of blocks whose type is one of kinds.
func textOf(raw json.RawMessage, kinds ...string) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		for _, k := range kinds {
			if b.Type == k {
				parts = append(parts, b.Text)
			}
		}
	}
	return strings.Join(parts, "\n")
}

func parseAnthropic(body []byte) (chat, error) {
	var in struct {
		System   json.RawMessage `json:"system"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return chat{}, fmt.Errorf("invalid request body: %w", err)
	}
	c := chat{System: textOf(in.System, "text")}
	for _, m := range in.Messages {
		c.Messages = append(c.Messages, map[string]string{"role": m.Role, "content": textOf(m.Content, "text")})
	}
	if len(c.Messages) == 0 {
		return chat{}, errors.New("messages is required")
	}
	return c, nil
}

func parseResponses(body []byte) (chat, error) {
	var in struct {
		Instructions string          `json:"instructions"`
		Input        json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return chat{}, fmt.Errorf("invalid request body: %w", err)
	}
	c := chat{System: in.Instructions}
	var s string
	if json.Unmarshal(in.Input, &s) == nil {
		c.Messages = append(c.Messages, map[string]string{"role": "user", "content": s})
	} else {
		var items []struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(in.Input, &items) != nil {
			return chat{}, errors.New("input must be a string or an array")
		}
		for _, it := range items {
			if it.Role == "" || (it.Type != "" && it.Type != "message") {
				continue // tool calls etc. are unsupported
			}
			t := textOf(it.Content, "input_text", "output_text", "text")
			if it.Role == "system" || it.Role == "developer" {
				c.System = strings.TrimSpace(c.System + "\n" + t)
				continue
			}
			c.Messages = append(c.Messages, map[string]string{"role": it.Role, "content": t})
		}
	}
	if len(c.Messages) == 0 {
		return chat{}, errors.New("input has no messages")
	}
	return c, nil
}

type nextFn func() (msg, error)

func fail(w http.ResponseWriter, wire plugin.Wire, started bool, text string) {
	if !started {
		sse.WriteError(w, wire, http.StatusBadGateway, text)
	}
}

func writeEvent(w http.ResponseWriter, name string, v any) {
	b, _ := json.Marshal(v)
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func serveAnthropic(req *plugin.Request, w http.ResponseWriter, next nextFn) (plugin.Usage, error) {
	id := randID("msg_")
	usageJSON := func(u plugin.Usage) map[string]any {
		return map[string]any{"input_tokens": u.InputTokens, "output_tokens": u.OutputTokens,
			"cache_read_input_tokens": u.CacheReadTokens, "cache_creation_input_tokens": u.CacheWriteTokens}
	}
	var text strings.Builder
	started := false
	for {
		m, err := next()
		if err != nil {
			if started {
				writeEvent(w, "error", map[string]any{"type": "error", "error": map[string]any{"type": "api_error", "message": err.Error()}})
			} else {
				fail(w, req.Wire, false, err.Error())
			}
			return plugin.Usage{}, err
		}
		switch m.Type {
		case "delta":
			if !req.Stream {
				text.WriteString(m.Text)
				continue
			}
			if !started {
				started = true
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Cache-Control", "no-cache")
				w.WriteHeader(200)
				writeEvent(w, "message_start", map[string]any{"type": "message_start", "message": map[string]any{
					"id": id, "type": "message", "role": "assistant", "model": req.Model, "content": []any{},
					"stop_reason": nil, "stop_sequence": nil, "usage": usageJSON(plugin.Usage{})}})
				writeEvent(w, "content_block_start", map[string]any{"type": "content_block_start", "index": 0,
					"content_block": map[string]any{"type": "text", "text": ""}})
			}
			writeEvent(w, "content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
				"delta": map[string]any{"type": "text_delta", "text": m.Text}})
		case "error":
			e := errors.New(m.Message)
			if started {
				writeEvent(w, "error", map[string]any{"type": "error", "error": map[string]any{"type": "api_error", "message": m.Message}})
			} else {
				fail(w, req.Wire, false, m.Message)
			}
			return plugin.Usage{}, e
		case "done":
			stop := m.StopReason
			if stop == "" {
				stop = "end_turn"
			}
			if !req.Stream {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]any{"id": id, "type": "message", "role": "assistant", "model": req.Model,
					"content":     []any{map[string]any{"type": "text", "text": text.String()}},
					"stop_reason": stop, "stop_sequence": nil, "usage": usageJSON(m.Usage)})
				return m.Usage, nil
			}
			if !started {
				started = true
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(200)
				writeEvent(w, "message_start", map[string]any{"type": "message_start", "message": map[string]any{
					"id": id, "type": "message", "role": "assistant", "model": req.Model, "content": []any{},
					"stop_reason": nil, "stop_sequence": nil, "usage": usageJSON(plugin.Usage{})}})
				writeEvent(w, "content_block_start", map[string]any{"type": "content_block_start", "index": 0,
					"content_block": map[string]any{"type": "text", "text": ""}})
			}
			writeEvent(w, "content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
			writeEvent(w, "message_delta", map[string]any{"type": "message_delta",
				"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": usageJSON(m.Usage)})
			writeEvent(w, "message_stop", map[string]any{"type": "message_stop"})
			return m.Usage, nil
		}
	}
}

func serveResponses(req *plugin.Request, w http.ResponseWriter, next nextFn) (plugin.Usage, error) {
	id, itemID := randID("resp_"), randID("msg_")
	usageJSON := func(u plugin.Usage) map[string]any {
		in := u.InputTokens + u.CacheReadTokens
		return map[string]any{"input_tokens": in, "output_tokens": u.OutputTokens, "total_tokens": in + u.OutputTokens,
			"input_tokens_details":  map[string]any{"cached_tokens": u.CacheReadTokens},
			"output_tokens_details": map[string]any{"reasoning_tokens": 0}}
	}
	respObj := func(status, text string, u *plugin.Usage) map[string]any {
		r := map[string]any{"id": id, "object": "response", "status": status, "model": req.Model, "output": []any{}}
		if u != nil {
			r["usage"] = usageJSON(*u)
		}
		if status == "completed" {
			r["output"] = []any{map[string]any{"id": itemID, "type": "message", "status": "completed", "role": "assistant",
				"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}}}}
		}
		return r
	}
	seq := 0
	ev := func(name string, v map[string]any) {
		v["type"] = name
		v["sequence_number"] = seq
		seq++
		writeEvent(w, name, v)
	}
	var text strings.Builder
	started := false
	start := func() {
		started = true
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(200)
		ev("response.created", map[string]any{"response": respObj("in_progress", "", nil)})
		ev("response.output_item.added", map[string]any{"output_index": 0, "item": map[string]any{
			"id": itemID, "type": "message", "status": "in_progress", "role": "assistant", "content": []any{}}})
		ev("response.content_part.added", map[string]any{"item_id": itemID, "output_index": 0, "content_index": 0,
			"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}})
	}
	for {
		m, err := next()
		if err != nil {
			if started {
				ev("error", map[string]any{"message": err.Error(), "code": "upstream_error"})
			} else {
				fail(w, req.Wire, false, err.Error())
			}
			return plugin.Usage{}, err
		}
		switch m.Type {
		case "delta":
			text.WriteString(m.Text)
			if !req.Stream {
				continue
			}
			if !started {
				start()
			}
			ev("response.output_text.delta", map[string]any{"item_id": itemID, "output_index": 0, "content_index": 0, "delta": m.Text})
		case "error":
			if started {
				ev("error", map[string]any{"message": m.Message, "code": "upstream_error"})
			} else {
				fail(w, req.Wire, false, m.Message)
			}
			return plugin.Usage{}, errors.New(m.Message)
		case "done":
			full := text.String()
			if !req.Stream {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(respObj("completed", full, &m.Usage))
				return m.Usage, nil
			}
			if !started {
				start()
			}
			ev("response.output_text.done", map[string]any{"item_id": itemID, "output_index": 0, "content_index": 0, "text": full})
			ev("response.content_part.done", map[string]any{"item_id": itemID, "output_index": 0, "content_index": 0,
				"part": map[string]any{"type": "output_text", "text": full, "annotations": []any{}}})
			ev("response.output_item.done", map[string]any{"output_index": 0, "item": respObj("completed", full, nil)["output"].([]any)[0]})
			ev("response.completed", map[string]any{"response": respObj("completed", full, &m.Usage)})
			return m.Usage, nil
		}
	}
}
