# Rules for agents working in this repo

- Read `docs/spec.md` first. `internal/plugin` is the shared contract; change it only together with the spec.
- Go only, standard library first. Allowed deps: `modernc.org/sqlite`, `gopkg.in/yaml.v3`, and for the TUI `github.com/charmbracelet/bubbletea`, `bubbles`, `lipgloss` (plus their transitive deps).
- `go vet ./... && go test -race ./...` must pass before every commit.
- Tests never hit real vendor APIs; use `httptest` upstreams.
- Commits: author and committer `Prateek Kumar <59215581+Enforc3rr@users.noreply.github.com>`; no Co-Authored-By, Claude-Session or "Generated with" lines.
- Processes: kill only PIDs you started yourself and recorded (`$!`). Never use `pgrep`, `pkill`, `killall`, `ps | grep` patterns, or `tmux kill-server` without `-L <your-own-name>`.
- Never put real API keys in the repo, tests or logs.
