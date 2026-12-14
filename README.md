# agentproxy

A self-hosted gateway in front of coding agents (Claude Code, Codex CLI, Gemini CLI, OpenCode). It holds the upstream credentials, gives each person a virtual key, enforces per-person limits (model allowlist, budget, token limit, rpm, concurrency) and logs usage and cost. People point their own harness at it and work normally. Full design: [docs/spec.md](docs/spec.md).

## Terms guardrail

Pooling one consumer subscription (Claude Pro/Max, ChatGPT Plus/Pro, Antigravity) across several people breaches those vendors' terms. agentproxy ships no plugin that does that. Every provider declares `MultiUser()`. When it is false, at most one enabled user may be allowed to reach it. This is checked on `user add`/`user set` and again at `serve` start, and the command fails if it would be violated.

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
  - name: claude-sonnet-4-5
    provider: anthropic-main
    price: { input: 3, output: 15, cache_read: 0.3, cache_write: 3.75 }
```

```sh
./agentproxy user add alice --models 'claude-*' --budget 20 --period month --rpm 60
./agentproxy key new alice                       # prints the key once
./agentproxy snippet alice --harness claude-code --key ap-...
./agentproxy serve --config agentproxy.yaml
./agentproxy usage --by model
```

Other commands: `user set|list`, `key revoke`, `providers`. Every command takes `--config FILE` (or `$AGENTPROXY_CONFIG`).

## License
MIT
