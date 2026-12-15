package gateway

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Enforc3rr/agent-proxy/internal/plugin"
	"github.com/Enforc3rr/agent-proxy/internal/store"
)

// m-one: input $2/M, output $10/M. max_tokens 100000 => ~$1.00 reserved per request.
func post(e *env, key, body string) int {
	req, _ := http.NewRequest("POST", e.ts.URL+"/v1/messages", strings.NewReader(body))
	req.Header.Set("x-api-key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return -1
	}
	resp.Body.Close()
	return resp.StatusCode
}

const big = `{"model":"m-one","max_tokens":100000}`

func waitLedgerEmpty(t *testing.T, e *env) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if e.srv.ledger.outstanding() == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("ledger leaked", e.srv.ledger.outstanding())
}

func TestReservationConcurrent(t *testing.T) {
	e := setup(t, true)
	e.prov.usage.InputTokens, e.prov.usage.OutputTokens = 0, 0
	e.prov.usage.CacheReadTokens, e.prov.usage.CacheWriteTokens = 0, 0
	e.prov.block = make(chan struct{})
	key := e.user(t, &store.User{Name: "r", Models: []string{"*"}, BudgetUSD: 2.5, BudgetPeriod: "day"})
	var mu sync.Mutex
	codes := map[int]int{}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := post(e, key, big)
			mu.Lock()
			codes[c]++
			mu.Unlock()
		}()
	}
	// rejected ones return quickly; wait for them, then release the admitted ones
	for i := 0; i < 400 && e.srv.ledger.outstanding() < 2; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if n := e.srv.ledger.outstanding(); n != 2 {
		t.Fatal("outstanding", n)
	}
	close(e.prov.block)
	wg.Wait()
	if codes[200] != 2 || codes[429] != 4 {
		t.Fatal(codes)
	}
	waitLedgerEmpty(t, e)
}

func TestReservationMessageAndRetryAfter(t *testing.T) {
	e := setup(t, true)
	e.prov.block = make(chan struct{})
	e.prov.in = make(chan struct{}, 4)
	key := e.user(t, &store.User{Name: "r", Models: []string{"*"}, BudgetUSD: 1.5, BudgetPeriod: "day"})
	done := make(chan int)
	go func() { done <- post(e, key, big) }()
	<-e.prov.in
	r, b := e.do(t, "POST", "/v1/messages", map[string]string{"x-api-key": key}, big)
	if r.StatusCode != 429 || r.Header.Get("Retry-After") != "1" || !strings.Contains(b, "reserved by in-flight") || !strings.Contains(b, "rate_limit_error") {
		t.Fatal(r.StatusCode, r.Header, b)
	}
	close(e.prov.block)
	<-done
}

type errProv struct{ *fakeProv }

func (errProv) Serve(ctx context.Context, req *plugin.Request, w http.ResponseWriter) (plugin.Usage, error) {
	return plugin.Usage{}, context.DeadlineExceeded
}

func TestReservationReleasedOnError(t *testing.T) {
	e := setup(t, true)
	e.srv.provs["fk"] = errProv{e.prov}
	key := e.user(t, &store.User{Name: "r", Models: []string{"*"}, BudgetUSD: 1.5, BudgetPeriod: "day"})
	for i := 0; i < 3; i++ {
		if c := post(e, key, big); c != 502 {
			t.Fatal(i, c)
		}
	}
	waitLedgerEmpty(t, e)
}

func TestReservationReleasedOnCancel(t *testing.T) {
	e := setup(t, true)
	e.prov.block = make(chan struct{})
	e.prov.in = make(chan struct{}, 4)
	key := e.user(t, &store.User{Name: "r", Models: []string{"*"}, BudgetUSD: 1.5, BudgetPeriod: "day"})
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", e.ts.URL+"/v1/messages", strings.NewReader(big))
	req.Header.Set("x-api-key", key)
	go http.DefaultClient.Do(req)
	<-e.prov.in
	if e.srv.ledger.outstanding() != 1 {
		t.Fatal("not held")
	}
	cancel()
	close(e.prov.block) // fake provider ignores ctx; unblock it as a real one would
	waitLedgerEmpty(t, e)
}

func TestReservationLastDollars(t *testing.T) {
	e := setup(t, true)
	e.prov.block = make(chan struct{})
	e.prov.in = make(chan struct{}, 4)
	// estimate ~$1 but budget is only $0.50: alone it is admitted, a second is not.
	key := e.user(t, &store.User{Name: "r", Models: []string{"*"}, BudgetUSD: 0.5, BudgetPeriod: "day"})
	done := make(chan int, 2)
	go func() { done <- post(e, key, big) }()
	<-e.prov.in
	if c := post(e, key, big); c != 429 {
		t.Fatal("second should be rejected", c)
	}
	close(e.prov.block)
	if c := <-done; c != 200 {
		t.Fatal(c)
	}
	waitLedgerEmpty(t, e)
}

func TestReservationTokenLimit(t *testing.T) {
	e := setup(t, true)
	e.prov.block = make(chan struct{})
	e.prov.in = make(chan struct{}, 4)
	key := e.user(t, &store.User{Name: "r", Models: []string{"*"}, TokenLimit: 150000, TokenPeriod: "day"})
	body := `{"model":"m-one","max_tokens":100000}`
	done := make(chan int, 2)
	go func() { done <- post(e, key, body) }()
	<-e.prov.in
	// 100k reserved; second needs 100k more > 150k, but first is outstanding
	r, b := e.do(t, "POST", "/v1/messages", map[string]string{"x-api-key": key}, body)
	if r.StatusCode != 429 || !strings.Contains(b, "token limit reserved") {
		t.Fatal(r.StatusCode, b)
	}
	close(e.prov.block)
	<-done
	waitLedgerEmpty(t, e)
}

func TestReservationNoLeak(t *testing.T) {
	e := setup(t, true)
	key := e.user(t, &store.User{Name: "r", Models: []string{"*"}, BudgetUSD: 100000, BudgetPeriod: "day"})
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); post(e, key, `{"model":"m-one","max_tokens":10}`) }()
	}
	wg.Wait()
	waitLedgerEmpty(t, e)
}

func TestEstimateMaxTokenFields(t *testing.T) {
	e := setup(t, true)
	p := e.srv.cfg.Models[0].Price
	a := e.srv.estimate("", []byte(`{"max_tokens":1000}`), p)
	b := e.srv.estimate("", []byte(`{"max_output_tokens":1000}`), p)
	c := e.srv.estimate("", []byte(`{"generationConfig":{"maxOutputTokens":1000}}`), p)
	d := e.srv.estimate("", []byte(`{}`), p)
	if a.tokens < 1000 || a.tokens > 1010 || b.tokens < 1000 || b.tokens > 1015 || c.tokens < 1000 || c.tokens > 1030 {
		t.Fatal(a, b, c)
	}
	if d.tokens < 4096 {
		t.Fatal(d)
	}
}
