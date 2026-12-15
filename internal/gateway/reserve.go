package gateway

import (
	"encoding/json"
	"fmt"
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

// ledger tracks outstanding reservations per user. mu also serializes the
// spent-lookup + admit step so concurrent requests cannot both pass.
type ledger struct {
	mu sync.Mutex
	by map[int64]*held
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

// estimate computes the worst-case cost of a request: input ~ len(body)/4
// tokens, output = the request's max-token field or the configured default.
func (s *Server) estimate(wire plugin.Wire, body []byte, p config.Price) *reservation {
	var b struct {
		MaxTokens       *int64 `json:"max_tokens"`
		MaxOutputTokens *int64 `json:"max_output_tokens"`
		Gen             struct {
			Max *int64 `json:"maxOutputTokens"`
		} `json:"generationConfig"`
	}
	_ = json.Unmarshal(body, &b)
	out := s.cfg.ReserveOutput()
	for _, v := range []*int64{b.MaxTokens, b.MaxOutputTokens, b.Gen.Max} {
		if v != nil && *v > 0 {
			out = *v
			break
		}
	}
	in := int64(len(body))/4 + 1
	return &reservation{cost: p.EstimateCost(in, out), tokens: in + out}
}

// admit enforces spent limits and reserves rsv (may be nil: spent check only).
// On rejection it returns a message; reserved is true when in-flight
// reservations (not spend alone) caused it. A request whose estimate does not
// fit is still admitted when the user has no other reservation outstanding, so
// the last dollars stay usable one request at a time.
func (s *Server) admit(u *store.User, rsv *reservation) (msg string, reserved bool, err error) {
	l := &s.ledger
	l.mu.Lock()
	defer l.mu.Unlock()
	if msg, err = s.checkSpent(u); err != nil || msg != "" {
		return msg, false, err
	}
	if l.by == nil {
		l.by = map[int64]*held{}
	}
	h := l.by[u.ID]
	if h == nil {
		h = &held{}
	}
	if rsv != nil {
		now := s.now()
		fits := true
		why := ""
		if u.BudgetUSD > 0 {
			cost, _, err := s.st.Spent(u.ID, store.PeriodStart(u.BudgetPeriod, now))
			if err != nil {
				return "", false, err
			}
			if cost+h.cost+rsv.cost > u.BudgetUSD {
				fits = false
				why = fmt.Sprintf("budget reserved by in-flight requests: $%.4f used + $%.4f reserved + $%.4f estimated exceeds $%.2f this %s; retry shortly", cost, h.cost, rsv.cost, u.BudgetUSD, u.BudgetPeriod)
			}
		}
		if fits && u.TokenLimit > 0 {
			_, tok, err := s.st.Spent(u.ID, store.PeriodStart(u.TokenPeriod, now))
			if err != nil {
				return "", false, err
			}
			if tok+h.tokens+rsv.tokens > u.TokenLimit {
				fits = false
				why = fmt.Sprintf("token limit reserved by in-flight requests: %d used + %d reserved + %d estimated exceeds %d this %s; retry shortly", tok, h.tokens, rsv.tokens, u.TokenLimit, u.TokenPeriod)
			}
		}
		if !fits && h.n > 0 {
			return why, true, nil
		}
		h.cost += rsv.cost
		h.tokens += rsv.tokens
		h.n++
		l.by[u.ID] = h
		rsv.held = true
	}
	return "", false, nil
}
