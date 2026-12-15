# agentproxy

A self-hosted gateway in front of coding agents (Claude Code, Codex CLI, Gemini CLI, OpenCode). It holds the upstream credentials, gives each person a virtual key, enforces per-person limits (model allowlist, budget, token limit, rpm, concurrency) and logs usage and cost. People point their own harness at it and work normally. Full design: [docs/spec.md](docs/spec.md).

Budgets and token limits are reserved up front: each request reserves its worst-case cost (from `max_tokens`, or `reserve_output_tokens`, default 4096) so concurrent requests cannot overshoot a limit. A request whose worst-case estimate does not fit the remaining headroom is rejected with 429 (lower `max_tokens`); the only overshoot left is actual usage above the estimate.

## Terms guardrail

Pooling one consumer subscription (Claude Pro/Max, ChatGPT Plus/Pro, Antigravity) across several people breaches those vendors' terms. agentproxy ships no plugin that does that. Every provider declares `MultiUser()`. When it is false, at most one enabled user may be allowed to reach it. This is checked on `user add`/`user set` and again at `serve` start, and the command fails if it would be violated.

## Install

On Linux or macOS, one line:

```sh
curl -fsSL https://raw.githubusercontent.com/Enforc3rr/agent-proxy/main/install.sh | bash
```

It downloads the release for your OS and CPU, checks it against the release's `checksums.txt`, and installs `agentproxy` and `agentproxy-session-echo` to `/usr/local/bin` if you can write there, otherwise `~/.local/bin`. With no release yet it builds from source with `go install` (needs Go 1.27+). Settings: `AGENTPROXY_VERSION=v0.1.0` pins a version, `AGENTPROXY_INSTALL_DIR=...` picks the directory, `AGENTPROXY_FROM_SOURCE=1` always builds from source.

With Go:

```sh
go install github.com/Enforc3rr/agent-proxy/cmd/agentproxy@latest
```

Release archives for Linux and macOS (amd64, arm64) and Windows (amd64) are attached to each GitHub release. Check the install with `agentproxy --version`.

## Quickstart

```sh
go build -o agentproxy ./cmd/agentproxy
```

`agentproxy.yaml` (API keys come from env vars only):

```yaml
listen: 127.0.0.1:8787
db: ./agentproxy.db
# public_url: https://proxy.example.com   # used by `snippet`, default http://<listen>
providers:
  - name: anthropic-main
    type: anthropic
    settings: { api_key_env: ANTHROPIC_API_KEY, base_url: https://api.anthropic.com }
models:
  - name: claude-sonnet-5-5
    provider: anthropic-main
    price: { input: 2, output: 10, cache_read: 0.1, cache_write: 2.5 }
```

```sh
./agentproxy user add alice --models 'claude-*' --budget 20 --period month --rpm 60
./agentproxy key new alice                       # prints the key once
./agentproxy snippet alice --harness claude-code --key ap-...
./agentproxy serve --config agentproxy.yaml
./agentproxy usage --by model
```

Other commands: `user set|list`, `key revoke`, `providers`. Every command takes `--config FILE` (or `$AGENTPROXY_CONFIG`).

## Terminal UI

`agentproxy` with no arguments (or `agentproxy tui [--config FILE]`) opens an admin UI. If no config exists it runs a setup wizard first: listen address, public URL, DB path, which providers (anthropic, openai, gemini, session), the env var that holds each API key (never the key itself; the wizard shows whether it is set) and models with editable price presets. The result is validated with the same config loader the server uses, and warnings are shown before `agentproxy.yaml` is written.

Screens (tab or 1-6 to switch, `?` help, `q` quit): Users (spend vs budget, tokens vs limit, add/edit/disable, multi-user guardrail errors inline), Keys (new key shown once, revoke with confirm), Usage (live, every 2s), Providers, Snippets, Server (start/stop the gateway inside the TUI, or detects one already running on the port). The CLI commands still work and share the same code (`internal/admin`).

## License
MIT
