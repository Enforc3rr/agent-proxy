package gateway

import (
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/Enforc3rr/agent-proxy/internal/config"
	"github.com/Enforc3rr/agent-proxy/internal/plugin"
	"github.com/Enforc3rr/agent-proxy/internal/store"
)

// BuildProviders instantiates every provider in the config.
func BuildProviders(cfg *config.Config) (map[string]plugin.Provider, error) {
	out := map[string]plugin.Provider{}
	for _, pc := range cfg.Providers {
		p, err := plugin.New(pc.Type, pc.Name, plugin.Settings(pc.Settings))
		if err != nil {
			for _, q := range out {
				q.Close()
			}
			return nil, fmt.Errorf("provider %q: %w", pc.Name, err)
		}
		out[pc.Name] = p
	}
	return out, nil
}

// overlap reports whether two glob patterns can match a common name
// (conservative: patterns sharing a literal-prefix relationship overlap).
func overlap(a, b string) bool {
	if ok, _ := path.Match(a, b); ok {
		return true
	}
	if ok, _ := path.Match(b, a); ok {
		return true
	}
	pa, pb := literalPrefix(a), literalPrefix(b)
	return strings.HasPrefix(pa, pb) || strings.HasPrefix(pb, pa)
}

func literalPrefix(s string) string {
	if i := strings.IndexAny(s, "*?["); i >= 0 {
		return s[:i]
	}
	return s
}

func active(u *store.User, now time.Time) bool {
	return !u.Disabled && (u.ExpiresAt.IsZero() || u.ExpiresAt.After(now))
}

// CheckMultiUser errors if a provider with MultiUser()==false is reachable by
// more than one enabled user's allowlist. Used at serve start and on user add/set.
func CheckMultiUser(cfg *config.Config, provs map[string]plugin.Provider, users []*store.User) error {
	now := time.Now()
	reach := map[string][]string{} // provider -> user names
	for _, u := range users {
		if !active(u, now) {
			continue
		}
		hit := map[string]bool{}
		for _, m := range cfg.Models {
			p := provs[m.Provider]
			if p == nil || p.MultiUser() {
				continue
			}
			for _, g := range u.Models {
				if overlap(g, m.Name) {
					hit[m.Provider] = true
					break
				}
			}
		}
		for p := range hit {
			reach[p] = append(reach[p], u.Name)
		}
	}
	var names []string
	for p := range reach {
		names = append(names, p)
	}
	sort.Strings(names)
	for _, p := range names {
		if us := reach[p]; len(us) > 1 {
			return fmt.Errorf("provider %q does not allow multiple users (terms guardrail) but is reachable by: %s", p, strings.Join(us, ", "))
		}
	}
	return nil
}
