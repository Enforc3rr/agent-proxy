// Package sse holds helpers shared by the API providers: SSE relaying,
// header copying and a streaming-safe upstream call.
package sse

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/Enforc3rr/agent-proxy/internal/plugin"
)

// Event is one parsed SSE event as seen by a relay callback.
type Event struct {
	Name string // value of the event: field
	Data string // data: lines joined with \n
}

// Relay copies an SSE body to w one event at a time, flushing after each event
// (comments and pings included). fn, if non-nil, is called for events with data.
func Relay(w http.ResponseWriter, body io.Reader, fn func(Event)) error {
	fl, _ := w.(http.Flusher)
	br := bufio.NewReaderSize(body, 64<<10)
	var block strings.Builder
	var ev Event
	var data []string
	flush := func() error {
		if block.Len() == 0 {
			return nil
		}
		block.WriteString("\n")
		_, err := io.WriteString(w, block.String())
		if fl != nil {
			fl.Flush()
		}
		if len(data) > 0 && fn != nil {
			ev.Data = strings.Join(data, "\n")
			fn(ev)
		}
		block.Reset()
		ev = Event{}
		data = nil
		return err
	}
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			t := strings.TrimRight(line, "\r\n")
			if t == "" {
				if e := flush(); e != nil {
					return e
				}
			} else {
				block.WriteString(t + "\n")
				switch {
				case strings.HasPrefix(t, "event:"):
					ev.Name = strings.TrimSpace(t[6:])
				case strings.HasPrefix(t, "data:"):
					data = append(data, strings.TrimPrefix(t[5:], " "))
				}
			}
		}
		if err != nil {
			e := flush()
			if err == io.EOF {
				return e
			}
			return err
		}
	}
}

var hopByHop = []string{"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

// CopyHeaders copies upstream response headers to dst, dropping hop-by-hop
// headers and, when streaming, Content-Length.
func CopyHeaders(dst, src http.Header, streaming bool) {
	skip := map[string]bool{}
	for _, h := range hopByHop {
		skip[h] = true
	}
	for _, v := range src["Connection"] {
		for _, f := range strings.Split(v, ",") {
			skip[http.CanonicalHeaderKey(strings.TrimSpace(f))] = true
		}
	}
	if streaming {
		skip["Content-Length"] = true
	}
	for k, vs := range src {
		if skip[http.CanonicalHeaderKey(k)] {
			continue
		}
		dst.Del(k)
		for _, v := range vs {
			dst.Add(k, v)
		}
	}
}

// NewClient returns an HTTP client with dial/TLS/response-header timeouts but no
// overall timeout, so long streams survive.
func NewClient() *http.Client {
	return &http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 10 * time.Minute,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   32,
		ForceAttemptHTTP2:     true,
	}}
}

// ForwardHeader builds upstream request headers from the downstream ones,
// removing hop-by-hop and framing headers and any credentials.
func ForwardHeader(in http.Header) http.Header {
	h := in.Clone()
	if h == nil {
		h = http.Header{}
	}
	for _, k := range append([]string{"Host", "Content-Length", "Accept-Encoding", "Authorization", "X-Api-Key", "X-Goog-Api-Key"}, hopByHop...) {
		h.Del(k)
	}
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", "application/json")
	}
	return h
}

// WriteError writes an error in the wire's own JSON shape.
func WriteError(w http.ResponseWriter, wire plugin.Wire, status int, msg string) {
	var v any
	switch wire {
	case plugin.WireAnthropic:
		v = map[string]any{"type": "error", "error": map[string]any{"type": "api_error", "message": msg}}
	case plugin.WireGemini:
		v = map[string]any{"error": map[string]any{"code": status, "message": msg, "status": "UNAVAILABLE"}}
	default:
		v = map[string]any{"error": map[string]any{"message": msg, "type": "api_error", "code": "upstream_error"}}
	}
	b, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(b)
}

// Do POSTs body to url and relays the response to w. SSE responses are relayed
// event by event through onEvent; other 2xx bodies are buffered and passed to
// onBody. Non-2xx statuses and bodies are passed through untouched.
func Do(ctx context.Context, c *http.Client, wire plugin.Wire, url string, hdr http.Header, body []byte, w http.ResponseWriter,
	onEvent func(Event), onBody func([]byte)) error {
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(string(body)))
	if err != nil {
		WriteError(w, wire, http.StatusInternalServerError, err.Error())
		return err
	}
	hr.Header = hdr
	resp, err := c.Do(hr)
	if err != nil {
		WriteError(w, wire, http.StatusBadGateway, "upstream request failed: "+err.Error())
		return err
	}
	defer resp.Body.Close()
	streaming := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
	CopyHeaders(w.Header(), resp.Header, streaming)
	w.WriteHeader(resp.StatusCode)
	if streaming {
		if resp.StatusCode/100 != 2 {
			onEvent = nil
		}
		return Relay(w, resp.Body, onEvent)
	}
	b, err := io.ReadAll(resp.Body)
	w.Write(b)
	if err == nil && resp.StatusCode/100 == 2 && onBody != nil {
		onBody(b)
	}
	return err
}

// RewriteModel sets the top-level "model" field of a JSON body to model when it
// differs; otherwise (or if the body is not a JSON object) body is returned as is.
func RewriteModel(body []byte, model string) []byte {
	if model == "" {
		return body
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil {
		return body
	}
	var cur string
	if raw, ok := m["model"]; ok && json.Unmarshal(raw, &cur) == nil && cur == model {
		return body
	}
	if _, ok := m["model"]; !ok {
		return body
	}
	m["model"], _ = json.Marshal(model)
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}
