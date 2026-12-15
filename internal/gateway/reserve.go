package gateway

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"sync"

	"github.com/Enforc3rr/agent-proxy/internal/config"
	"github.com/Enforc3rr/agent-proxy/internal/plugin"
	"github.com/Enforc3rr/agent-proxy/internal/store"
)

// reservation is one request's worst-case cost and tokens.
type reservation struct {
	cost   float64
	tokens int64
	held   bool
}

type held struct {
	cost   float64
	tokens int64
	n      int
}

// ledger tracks outstanding reservations per user. mu guards by and locks
// only; the per-user lock serializes one user's spent-lookup + admit step (so
// concurrent requests cannot both pass) without blocking other users behind
// a SQLite query.
type ledger struct {
	mu    sync.Mutex
	by    map[int64]*held
	locks map[int64]*sync.Mutex
}

func (l *ledger) userLock(uid int64) *sync.Mutex {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.locks == nil {
		l.locks = map[int64]*sync.Mutex{}
	}
	m := l.locks[uid]
	if m == nil {
		m = &sync.Mutex{}
		l.locks[uid] = m
	}
	return m
}

func (l *ledger) release(uid int64, r *reservation) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !r.held {
		return
	}
	r.held = false
	h := l.by[uid]
	h.cost -= r.cost
	h.tokens -= r.tokens
	h.n--
	if h.n <= 0 {
		delete(l.by, uid)
	}
}

// outstanding returns the number of reservations held (for tests).
func (l *ledger) outstanding() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, h := range l.by {
		n += h.n
	}
	return n
}

// maxTokenClamp bounds parsed and estimated token counts so the arithmetic
// below cannot overflow.
const maxTokenClamp = 1 << 31

// tokenField parses a JSON number (integer or float) into [0, maxTokenClamp].
// ok is false when the field is absent, not a number, or not positive.
func tokenField(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, false
	}
	f, err := strconv.ParseFloat(string(n), 64)
	if err != nil && !math.IsInf(f, 0) { // out-of-range parses to +-Inf, which clamps
		return 0, false
	}
	if !(f >= 1) { // also rejects NaN
		return 0, false
	}
	if f > maxTokenClamp {
		return maxTokenClamp, true
	}
	return int64(f), true
}

// estimate computes the worst-case cost of a request: input ~ len(body)/4
// tokens, output = the wire's max-token field or the configured default.
func (s *Server) estimate(wire plugin.Wire, body []byte, p config.Price) *reservation {
	var b struct {
		MaxTokens           json.RawMessage `json:"max_tokens"`
		MaxCompletionTokens json.RawMessage `json:"max_completion_tokens"`
		MaxOutputTokens     json.RawMessage `json:"max_output_tokens"`
		Gen                 struct {
			Max json.RawMessage `json:"maxOutputTokens"`
		} `json:"generationConfig"`
	}
	_ = json.Unmarshal(body, &b)
	var fields []json.RawMessage
	switch wire {
	case plugin.WireAnthropic:
		fields = []json.RawMessage{b.MaxTokens}
	case plugin.WireOpenAIResponses:
		fields = []json.RawMessage{b.MaxOutputTokens, b.MaxCompletionTokens, b.MaxTokens}
	case plugin.WireGemini:
		fields = []json.RawMessage{b.Gen.Max}
	default:
		fields = []json.RawMessage{b.MaxTokens, b.MaxCompletionTokens, b.MaxOutputTokens, b.Gen.Max}
	}
	out := min(s.cfg.ReserveOutput(), maxTokenClamp)
	for _, f := range fields {
		if v, ok := tokenField(f); ok {
			out = v
			break
		}
	}
	in := min(int64(len(body))/4+1, maxTokenClamp)
	return &reservation{cost: p.EstimateCost(in, out), tokens: in + out}
}

// spent returns the user's spend for the budget and token periods, querying
// once when both limits share a period.
func (s *Server) spent(u *store.User) (cost float64, tok int64, err error) {
	now := s.now()
	if u.BudgetUSD > 0 {
		cost, tok, err = s.st.Spent(u.ID, store.PeriodStart(u.BudgetPeriod, now))
		if err != nil {
			return
		}
	}
	if u.TokenLimit > 0 {
		if u.BudgetUSD > 0 && u.TokenPeriod == u.BudgetPeriod {
			return
		}
		_, tok, err = s.st.Spent(u.ID, store.PeriodStart(u.TokenPeriod, now))
	}
	return
}

// admit enforces spent limits and reserves rsv (may be nil: spent check only).
// On rejection it returns a message; reserved is true when in-flight
// reservations (not the request alone) caused it. A request whose own
// worst-case estimate does not fit the remaining budget or token headroom is
// always rejected, whether or not anything else is outstanding.
func (s *Server) admit(u *store.User, rsv *reservation) (msg string, reserved bool, err error) {
	l := &s.ledger
	ul := l.userLock(u.ID)
	ul.Lock()
	defer ul.Unlock()
	cost, tok, err := s.spent(u)
	if err != nil {
		return "", false, err
	}
	if u.BudgetUSD > 0 && cost >= u.BudgetUSD {
		return fmt.Sprintf("budget exhausted: $%.4f of $%.2f used this %s", cost, u.BudgetUSD, u.BudgetPeriod), false, nil
	}
	if u.TokenLimit > 0 && tok >= u.TokenLimit {
		return fmt.Sprintf("token limit exhausted: %d of %d tokens used this %s", tok, u.TokenLimit, u.TokenPeriod), false, nil
	}
	if rsv == nil {
		return "", false, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.by == nil {
		l.by = map[int64]*held{}
	}
	h := l.by[u.ID]
	if h == nil {
		h = &held{}
	}
	if u.BudgetUSD > 0 {
		if left := u.BudgetUSD - cost; rsv.cost > left {
			return fmt.Sprintf("request's worst-case cost $%.4f exceeds the remaining budget $%.4f this %s; lower max_tokens", rsv.cost, left, u.BudgetPeriod), false, nil
		}
		if cost+h.cost+rsv.cost > u.BudgetUSD {
			return fmt.Sprintf("budget reserved by in-flight requests: $%.4f used + $%.4f reserved + $%.4f estimated exceeds $%.2f this %s; retry shortly", cost, h.cost, rsv.cost, u.BudgetUSD, u.BudgetPeriod), true, nil
		}
	}
	if u.TokenLimit > 0 {
		if left := u.TokenLimit - tok; rsv.tokens > left {
			return fmt.Sprintf("request's worst-case size %d tokens exceeds the remaining token limit %d this %s; lower max_tokens", rsv.tokens, left, u.TokenPeriod), false, nil
		}
		if tok+h.tokens+rsv.tokens > u.TokenLimit {
			return fmt.Sprintf("token limit reserved by in-flight requests: %d used + %d reserved + %d estimated exceeds %d this %s; retry shortly", tok, h.tokens, rsv.tokens, u.TokenLimit, u.TokenPeriod), true, nil
		}
	}
	h.cost += rsv.cost
	h.tokens += rsv.tokens
	h.n++
	l.by[u.ID] = h
	rsv.held = true
	return "", false, nil
}
