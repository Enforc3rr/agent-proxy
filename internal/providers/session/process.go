package session

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"time"

	"github.com/Enforc3rr/agent-proxy/internal/plugin"
)

// msg is one adapter -> gateway line.
type msg struct {
	ID         string       `json:"id"`
	Type       string       `json:"type"`
	Text       string       `json:"text"`
	Message    string       `json:"message"`
	StopReason string       `json:"stop_reason"`
	Usage      plugin.Usage `json:"usage"`
	Name       string       `json:"name"`
	MultiUser  bool         `json:"multi_user"`
	Models     []string     `json:"models"`
}

// call is one in-flight request. Its queue is unbounded so the reader
// goroutine never blocks on a slow consumer.
type call struct {
	mu  sync.Mutex
	q   []msg
	sig chan struct{} // cap 1, poked on push
}

func (c *call) push(m msg) {
	c.mu.Lock()
	c.q = append(c.q, m)
	c.mu.Unlock()
	select {
	case c.sig <- struct{}{}:
	default:
	}
}

func (c *call) pop() (msg, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.q) == 0 {
		return msg{}, false
	}
	m := c.q[0]
	c.q[0] = msg{}
	c.q = c.q[1:]
	return m, true
}

// proc is one running adapter process.
type proc struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	wmu     sync.Mutex // guards stdin writes
	mu      sync.Mutex // guards pending and nextID
	pending map[string]*call
	nextID  int
	dead    chan struct{} // closed when the process has exited
	hello   msg
}

// adapterEnv is the minimal environment handed to adapters: no upstream API
// keys unless their names are listed in the provider's `env` setting.
func adapterEnv(extra []string) []string {
	var env []string
	for _, k := range append([]string{"PATH", "HOME", "LANG", "TMPDIR"}, extra...) {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func startProc(command string, args, envNames []string) (*proc, error) {
	cmd := exec.Command(command, args...)
	cmd.Env = adapterEnv(envNames)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &proc{cmd: cmd, stdin: in, pending: map[string]*call{}, dead: make(chan struct{})}
	helloCh := make(chan msg, 1)
	go func() {
		defer close(p.dead)
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		gotHello := false
		for sc.Scan() {
			var m msg
			if json.Unmarshal(sc.Bytes(), &m) != nil {
				continue
			}
			if !gotHello {
				if m.Type == "hello" {
					gotHello = true
					helloCh <- m
				}
				continue
			}
			p.mu.Lock()
			c := p.pending[m.ID]
			p.mu.Unlock()
			if c == nil {
				continue
			}
			c.push(m)
		}
		cmd.Wait()
	}()
	select {
	case h := <-helloCh:
		p.hello = h
		return p, nil
	case <-p.dead:
		return nil, fmt.Errorf("adapter %s exited before hello", command)
	case <-time.After(15 * time.Second):
		p.kill()
		return nil, fmt.Errorf("adapter %s sent no hello within 15s", command)
	}
}

func (p *proc) alive() bool {
	select {
	case <-p.dead:
		return false
	default:
		return true
	}
}

func (p *proc) kill() {
	p.stdin.Close()
	if p.cmd.Process != nil {
		p.cmd.Process.Kill()
	}
	<-p.dead
}

// send registers a request and writes it. The returned release func must be called.
func (p *proc) send(req map[string]any) (*call, func(), error) {
	c := &call{sig: make(chan struct{}, 1)}
	p.mu.Lock()
	p.nextID++
	id := "r" + strconv.Itoa(p.nextID)
	p.pending[id] = c
	p.mu.Unlock()
	release := func() {
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
	}
	req["id"], req["type"] = id, "request"
	b, _ := json.Marshal(req)
	p.wmu.Lock()
	_, err := p.stdin.Write(append(b, '\n'))
	p.wmu.Unlock()
	if err != nil {
		release()
		return nil, nil, fmt.Errorf("write to adapter: %w", err)
	}
	return c, release, nil
}
