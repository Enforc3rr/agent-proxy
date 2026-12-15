// Package gateway is the HTTP server: auth, routing, limits, metering, logging.
package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Enforc3rr/agent-proxy/internal/config"
	"github.com/Enforc3rr/agent-proxy/internal/plugin"
	"github.com/Enforc3rr/agent-proxy/internal/store"
)

const maxBody = 64 << 20

type Server struct {
	cfg   *config.Config
	st    *store.Store
	provs map[string]plugin.Provider
	now   func() time.Time

	mu        sync.Mutex
	rpm       map[int64][]time.Time
	inflight  map[int64]int
	reach     map[string]reachEntry
	retryUnit time.Duration
	insert    func(*store.Usage) error
	ledger    ledger
}

// New builds a server. It fails if the multi-user guardrail is violated.
func New(cfg *config.Config, st *store.Store, provs map[string]plugin.Provider) (*Server, error) {
	users, err := st.ListUsers()
	if err != nil {
		return nil, err
	}
	if err := CheckMultiUser(cfg, provs, users); err != nil {
		return nil, err
	}
	srv := &Server{cfg: cfg, st: st, provs: provs, now: time.Now, rpm: map[int64][]time.Time{}, inflight: map[int64]int{}, reach: map[string]reachEntry{}, retryUnit: time.Millisecond}
	srv.insert = st.InsertUsage
	return srv, nil
}

// Close closes all providers.
func (s *Server) Close() error {
	var first error
	for _, p := range s.provs {
		if err := p.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"status":"ok"}`)
	})
	mux.HandleFunc("/v1/models", s.handleModels)
	mux.HandleFunc("/v1/messages", s.proxy(plugin.WireAnthropic))
	mux.HandleFunc("/v1/messages/count_tokens", s.proxy(plugin.WireAnthropic))
	mux.HandleFunc("/v1/responses", s.proxy(plugin.WireOpenAIResponses))
	mux.HandleFunc("/v1beta/models/", s.proxy(plugin.WireGemini))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, plugin.WireAnthropic, 404, "not_found", "unknown endpoint "+r.URL.Path)
	})
	return mux
}

func credential(r *http.Request) string {
	if v := r.Header.Get("x-api-key"); v != "" {
		return v
	}
	if h := r.Header.Get("Authorization"); len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	if v := r.Header.Get("x-goog-api-key"); v != "" {
		return v
	}
	return r.URL.Query().Get("key")
}

func (s *Server) authenticate(r *http.Request) (*store.User, *store.Key, error) {
	c := credential(r)
	if c == "" {
		return nil, nil, fmt.Errorf("missing API key")
	}
	u, k, err := s.st.LookupKey(c)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid API key")
	}
	if u.Disabled {
		return nil, nil, fmt.Errorf("user is disabled")
	}
	if !u.ExpiresAt.IsZero() && !u.ExpiresAt.After(s.now()) {
		return nil, nil, fmt.Errorf("user access has expired")
	}
	return u, k, nil
}

func allowed(u *store.User, model string) bool {
	for _, g := range u.Models {
		if ok, _ := path.Match(g, model); ok {
			return true
		}
	}
	return false
}

// takeRPM records a request; returns retry-after seconds when over the limit.
func (s *Server) takeRPM(u *store.User) (int, bool) {
	if u.RPM <= 0 {
		return 0, true
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	win := s.rpm[u.ID]
	cut := now.Add(-time.Minute)
	i := 0
	for i < len(win) && !win[i].After(cut) {
		i++
	}
	win = win[i:]
	if len(win) >= u.RPM {
		s.rpm[u.ID] = win
		wait := win[0].Add(time.Minute).Sub(now)
		secs := int((wait + time.Second - 1) / time.Second)
		if secs < 1 {
			secs = 1
		}
		return secs, false
	}
	s.rpm[u.ID] = append(win, now)
	return 0, true
}

func (s *Server) acquire(u *store.User) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u.MaxConcurrent > 0 && s.inflight[u.ID] >= u.MaxConcurrent {
		return false
	}
	s.inflight[u.ID]++
	return true
}

func (s *Server) release(u *store.User) {
	s.mu.Lock()
	s.inflight[u.ID]--
	s.mu.Unlock()
}

// checkSpent enforces period budget and token limit; returns a message if exceeded.
func (s *Server) checkSpent(u *store.User) (string, error) {
	now := s.now()
	if u.BudgetUSD > 0 {
		cost, _, err := s.st.Spent(u.ID, store.PeriodStart(u.BudgetPeriod, now))
		if err != nil {
			return "", err
		}
		if cost >= u.BudgetUSD {
			return fmt.Sprintf("budget exhausted: $%.4f of $%.2f used this %s", cost, u.BudgetUSD, u.BudgetPeriod), nil
		}
	}
	if u.TokenLimit > 0 {
		_, tok, err := s.st.Spent(u.ID, store.PeriodStart(u.TokenPeriod, now))
		if err != nil {
			return "", err
		}
		if tok >= u.TokenLimit {
			return fmt.Sprintf("token limit exhausted: %d of %d tokens used this %s", tok, u.TokenLimit, u.TokenPeriod), nil
		}
	}
	return "", nil
}

var (
	modelRe       = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	geminiModelRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
)

// parseRequest determines model and streaming for the wire.
func parseRequest(wire plugin.Wire, p string, body []byte) (model string, stream bool, err error) {
	if wire == plugin.WireGemini {
		rest := strings.TrimPrefix(p, "/v1beta/models/")
		i := strings.LastIndex(rest, ":")
		if i <= 0 {
			return "", false, fmt.Errorf("expected /v1beta/models/{model}:generateContent|streamGenerateContent")
		}
		model = rest[:i]
		if !geminiModelRe.MatchString(model) {
			return "", false, fmt.Errorf("invalid model name")
		}
		switch rest[i+1:] {
		case "generateContent", "countTokens":
		case "streamGenerateContent":
			stream = true
		default:
			return "", false, fmt.Errorf("unsupported method %q", rest[i+1:])
		}
		return model, stream, nil
	}
	var b struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if err := json.Unmarshal(body, &b); err != nil {
		return "", false, fmt.Errorf("invalid JSON body: %v", err)
	}
	if b.Model == "" {
		return "", false, fmt.Errorf("missing model")
	}
	if !modelRe.MatchString(b.Model) {
		return "", false, fmt.Errorf("invalid model name")
	}
	return b.Model, b.Stream, nil
}

func (s *Server) proxy(wire plugin.Wire) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := s.now()
		fail := func(status int, code, msg string) { writeError(w, wire, status, code, msg) }
		if r.Method != http.MethodPost {
			fail(405, "method_not_allowed", "use POST")
			return
		}
		u, k, err := s.authenticate(r)
		if err != nil {
			fail(401, "invalid_api_key", err.Error())
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			fail(400, "invalid_body", "cannot read body: "+err.Error())
			return
		}
		model, stream, err := parseRequest(wire, r.URL.Path, body)
		if err != nil {
			fail(400, "invalid_request", err.Error())
			return
		}
		res, ok := s.cfg.Resolve(model)
		if !ok {
			fail(404, "model_not_found", fmt.Sprintf("model %q is not configured", model))
			return
		}
		if !allowed(u, model) {
			fail(403, "model_not_allowed", fmt.Sprintf("model %q is not allowed for this key", model))
			return
		}
		prov := s.provs[res.Model.Provider]
		if prov == nil || !hasWire(prov, wire) {
			fail(400, "unsupported_wire", fmt.Sprintf("provider %q cannot serve the %s API", res.Model.Provider, wire))
			return
		}
		if !prov.MultiUser() {
			ok, err := s.singleUserOK(res.Model.Provider)
			if err != nil {
				fail(500, "internal_error", "user lookup failed")
				return
			}
			if !ok {
				fail(403, "multi_user_forbidden", fmt.Sprintf("provider %q does not allow multiple users (terms guardrail) but several users can reach it; the administrator must remove the extra grants", res.Model.Provider))
				return
			}
		}
		if !s.acquire(u) {
			w.Header().Set("Retry-After", "1")
			fail(429, "concurrency_limit_exceeded", fmt.Sprintf("too many concurrent requests (limit %d)", u.MaxConcurrent))
			return
		}
		defer s.release(u)
		var rsv *reservation
		if !strings.HasSuffix(r.URL.Path, "/count_tokens") && !strings.HasSuffix(r.URL.Path, ":countTokens") {
			rsv = s.estimate(wire, body, res.Model.Price)
		}
		msg, reserved, err := s.admit(u, rsv)
		if err != nil {
			fail(500, "internal_error", "usage lookup failed")
			return
		}
		if rsv != nil {
			// Released after the usage row is written (deferred), on every path.
			defer s.ledger.release(u.ID, rsv)
		}
		if msg != "" {
			if reserved {
				w.Header().Set("Retry-After", "1")
			}
			fail(429, "quota_exceeded", msg)
			return
		}
		// RPM last, so rejected requests do not burn a slot.
		if secs, ok := s.takeRPM(u); !ok {
			w.Header().Set("Retry-After", fmt.Sprint(secs))
			fail(429, "rate_limit_exceeded", fmt.Sprintf("rate limit of %d requests per minute exceeded; retry in %ds", u.RPM, secs))
			return
		}

		hdr := r.Header.Clone()
		for _, h := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
			hdr.Del(h)
		}
		q := r.URL.Query()
		q.Del("key")
		preq := &plugin.Request{
			Wire: wire, Model: res.Upstream, Path: r.URL.Path, Query: q.Encode(),
			Header: hdr, Body: body, Stream: stream, UserID: u.Name,
		}
		rec := &recorder{ResponseWriter: w}
		usage, serr := prov.Serve(r.Context(), preq, rec)
		if serr != nil && !rec.wrote {
			fail(502, "upstream_error", "upstream error: "+serr.Error())
			rec.status = 502
		}
		status := rec.status
		if status == 0 {
			status = 200
		}
		row := &store.Usage{
			Time: s.now().UTC(), UserID: u.ID, KeyID: k.ID, Provider: prov.Name(), Model: model,
			Wire: string(wire), Path: r.URL.Path, Status: status,
			InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens,
			CacheReadTokens: usage.CacheReadTokens, CacheWriteTokens: usage.CacheWriteTokens,
			LatencyMS: s.now().Sub(start).Milliseconds(),
		}
		if !strings.HasSuffix(r.URL.Path, "/count_tokens") && !strings.HasSuffix(r.URL.Path, ":countTokens") {
			row.CostUSD = res.Model.Price.Cost(usage)
		}
		if serr != nil {
			row.Error = serr.Error()
		}
		s.insertUsage(row)
	}
}

// insertUsage writes the row, retrying with backoff; if it still fails the full
// row goes to stderr as JSON so the spend is not lost.
func (s *Server) insertUsage(row *store.Usage) {
	var err error
	for i := 0; i < 3; i++ {
		if err = s.insert(row); err == nil {
			return
		}
		time.Sleep(time.Duration(50<<i) * s.retryUnit)
	}
	b, _ := json.Marshal(row)
	fmt.Fprintf(os.Stderr, "agentproxy: usage insert failed after retries: %v; row=%s\n", err, b)
}

func hasWire(p plugin.Provider, w plugin.Wire) bool {
	for _, x := range p.Wires() {
		if x == w {
			return true
		}
	}
	return false
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	openai := r.URL.Query().Get("format") == "openai"
	wire := plugin.WireAnthropic
	if openai {
		wire = plugin.WireOpenAIResponses
	}
	if r.Method != http.MethodGet {
		writeError(w, wire, 405, "method_not_allowed", "use GET")
		return
	}
	u, _, err := s.authenticate(r)
	if err != nil {
		writeError(w, wire, 401, "invalid_api_key", err.Error())
		return
	}
	var names []config.Model
	for _, m := range s.cfg.Models {
		ok := false
		for _, g := range u.Models {
			if (!m.IsGlob() && matches(g, m.Name)) || (m.IsGlob() && overlap(g, m.Name)) {
				ok = true
				break
			}
		}
		if ok {
			names = append(names, m)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if openai {
		data := []map[string]any{}
		for _, m := range names {
			data = append(data, map[string]any{"id": m.Name, "object": "model", "created": 0, "owned_by": m.Provider})
		}
		json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
		return
	}
	data := []map[string]any{}
	for _, m := range names {
		data = append(data, map[string]any{"type": "model", "id": m.Name, "display_name": m.Name, "created_at": "1970-01-01T00:00:00Z"})
	}
	out := map[string]any{"data": data, "has_more": false, "first_id": nil, "last_id": nil}
	if len(names) > 0 {
		out["first_id"], out["last_id"] = names[0].Name, names[len(names)-1].Name
	}
	var buf bytes.Buffer
	json.NewEncoder(&buf).Encode(out)
	w.Write(buf.Bytes())
}

func matches(g, name string) bool { ok, _ := path.Match(g, name); return ok }

// UserMayUse reports whether the user's allowlist matches the model name.
func UserMayUse(u *store.User, model string) bool { return allowed(u, model) }
