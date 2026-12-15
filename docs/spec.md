# agentproxy v1 spec

A self-hosted gateway in front of coding agents. It holds upstream credentials,
gives each person a virtual key, enforces per-person limits and logs usage.
People point their own harness (Claude Code, Codex CLI, Gemini CLI, OpenCode)
at it and work normally.

## Terms guardrail
Pooling one consumer subscription (Claude Pro/Max, ChatGPT Plus/Pro, Antigravity)
across several people breaches those vendors' terms. agentproxy ships no plugin
that does that. Every provider declares `MultiUser()`; when it is false the
gateway lets at most one user hold a grant to it (enforced on `user add/set` and
at serve start).

## Layout
- `cmd/agentproxy` — the single binary (serve + admin subcommands).
- `internal/plugin` — provider contract and registry (do not change without updating this spec).
- `internal/providers/<type>` — built-in providers; `internal/providers/all` imports them.
- `internal/config` — YAML config loading.
- `internal/store` — SQLite (modernc.org/sqlite, pure Go): users, keys, usage log.
- `internal/admin` — logic shared by CLI and TUI: user form parsing, guardrail-checked save, snippets, provider info, setup-wizard config builder.
- `internal/tui` — bubbletea admin UI.
- `internal/gateway` — HTTP server: auth, routing, limits, metering, logging.

## Config (`agentproxy.yaml`)
```yaml
listen: 127.0.0.1:8787
db: ./agentproxy.db
providers:
  - name: anthropic-main
    type: anthropic            # api plugin
    settings: { api_key_env: ANTHROPIC_API_KEY, base_url: https://api.anthropic.com }
  - name: openai-main
    type: openai
    settings: { api_key_env: OPENAI_API_KEY, base_url: https://api.openai.com }
  - name: gemini-main
    type: gemini
    settings: { api_key_env: GEMINI_API_KEY, base_url: https://generativelanguage.googleapis.com }
  - name: echo
    type: session              # session plugin: runs an external CLI adapter
    settings: { command: agentproxy-session-echo, multi_user: "true" }
models:                        # name the harness asks for -> provider + pricing (USD per 1M tokens)
  - name: claude-sonnet-5-5
    provider: anthropic-main
    upstream: claude-sonnet-5-5   # optional, defaults to name
    price: { input: 3, output: 15, cache_read: 0.3, cache_write: 3.75 }
  - name: gpt-5-codex
    provider: openai-main
    price: { input: 1.25, output: 10, cache_read: 0.125 }
```
API keys come only from env vars named in config, never from the file.
Model `name` may be a glob (`claude-*`) to pass any matching model through; then
`upstream` must be empty and price applies to all matches.

## Users and limits (SQLite, managed by CLI)
User: id, name, disabled, expires_at, models allowlist (globs; empty = none),
budget_usd + budget_period (day|week|month|total), token_limit + token_period,
rpm, max_concurrent. Keys: `ap-` + 32 random bytes base64url; store SHA-256 only;
show once. A user may have several keys; keys can be revoked.

Usage log row per request: time, user, key id, provider, model, wire, path,
status, input/output/cache tokens, cost_usd, latency_ms, error. No bodies.

Periods are calendar UTC (day, ISO week starting Monday, month).

## Request path
1. Downstream auth: `x-api-key`, `Authorization: Bearer`, `x-goog-api-key`, or `?key=`.
   Unknown/revoked/disabled/expired → 401 in the wire's error shape.
2. Parse model: JSON `model` field (anthropic, openai-responses) or path
   `/v1beta/models/{model}:...` (gemini). Resolve via `models` config.
3. Check allowlist (403), rpm (429 + retry-after integer seconds), concurrency (429),
   period budget and token limit already spent (429 with a clear message).
   Budget reservation: before calling the provider the gateway reserves the request's
   worst-case cost (input ≈ len(body)/4 tokens at the input price, output = the request's
   `max_tokens` / `max_output_tokens` / `generationConfig.maxOutputTokens`, else config
   `reserve_output_tokens`, default 4096). Admitted only if spent + reserved by in-flight
   requests + estimate <= budget (same for the token limit); otherwise 429 with
   `retry-after: 1`. A request whose estimate alone does not fit the remaining budget or token headroom
   is rejected with 429 (message gives the remaining amount and the worst-case estimate, and
   suggests a lower `max_tokens`), even when nothing else is outstanding. The only overshoot
   left is actual usage above the estimate (input-token estimate error). Max-token fields are
   read per wire (anthropic `max_tokens`; openai `max_output_tokens` / `max_completion_tokens` /
   `max_tokens`; gemini `generationConfig.maxOutputTokens`), may be floats, and are clamped
   to [0, 2^31]. Admission is serialized per user, not globally. The reservation is released after the usage row
   is written, on every path (error, panic, client disconnect). In-memory, per process.
4. Build `plugin.Request` (strip downstream credentials), call `Provider.Serve`.
5. Price usage, write usage row, release concurrency slot.
Errors are returned in the wire's own error JSON shape:
- anthropic: `{"type":"error","error":{"type":"rate_limit_error","message":"..."}}`
- openai: `{"error":{"message":"...","type":"...","code":"..."}}`
- gemini: `{"error":{"code":429,"message":"...","status":"RESOURCE_EXHAUSTED"}}`

Endpoints: `POST /v1/messages`, `POST /v1/messages/count_tokens` (no cost),
`GET /v1/models` (models the key may use, Anthropic list shape; with
`?format=openai` OpenAI shape), `POST /v1/responses`,
`POST /v1beta/models/{model}:generateContent|streamGenerateContent`,
`GET /healthz`.

## API providers (passthrough)
Forward body bytes unchanged (except upstream model rename), forward
`anthropic-version`/`anthropic-beta`/`openai-beta` etc., stream SSE events as
they arrive with Flush, keep pings. Extract usage:
- anthropic: `message_start.message.usage` + `message_delta.usage` (stream) or `usage` (JSON);
  input_tokens, output_tokens, cache_read_input_tokens, cache_creation_input_tokens.
- openai responses: `response.completed` event `response.usage` (stream) or `usage`;
  input_tokens (minus input_tokens_details.cached_tokens), output_tokens, cached → cache_read.
- gemini: last `usageMetadata`: promptTokenCount (minus cachedContentTokenCount),
  candidatesTokenCount + thoughtsTokenCount, cachedContentTokenCount → cache_read.

## Session provider
Runs a long-lived external adapter process (`command`, args) that speaks JSON
lines on stdin/stdout. One process per provider instance; requests are
multiplexed by id. Protocol:
- gateway → adapter: `{"id":"r1","type":"request","model":"...","user":"u","system":"...","messages":[{"role":"user","content":"text"}],"stream":true}`
- adapter → gateway: `{"id":"r1","type":"delta","text":"..."}` (0+), then
  `{"id":"r1","type":"done","usage":{...},"stop_reason":"end_turn"}` or
  `{"id":"r1","type":"error","message":"..."}`.
- on start adapter prints `{"type":"hello","name":"...","multi_user":false,"models":["..."]}`;
  `MultiUser()` is the AND of the adapter's hello and the config setting.
The session provider translates text-only Anthropic Messages and OpenAI
Responses requests to this protocol and back (streaming and non-streaming).
Tool use is not supported in v1: tool definitions are ignored and the
adapter answers with text. `cmd/agentproxy-session-echo` is the
reference adapter used in tests.

## CLI
```
agentproxy serve [--config agentproxy.yaml]
agentproxy user add NAME [--models 'claude-*,gpt-5*'] [--budget 20 --period month] [--tokens 5000000 --token-period day] [--rpm 60] [--concurrency 4] [--expires 2027-01-31]
agentproxy user set NAME [same flags] [--disable|--enable]
agentproxy user list
agentproxy key new NAME          # prints key once
agentproxy key revoke KEYID
agentproxy usage [--user NAME] [--since 2026-12-01] [--by model|user|day]
agentproxy snippet NAME --harness claude-code|codex|gemini-cli|opencode [--key KEY]
agentproxy providers              # configured providers, kind, multi-user, models
```
All admin commands open the same DB the server uses (SQLite WAL, busy timeout).

## TUI
`agentproxy` (no args) or `agentproxy tui [--config FILE]` opens a bubbletea UI (bubbletea, bubbles, lipgloss).
- First run: when the config file does not exist a wizard collects listen, public_url, db, providers
  (anthropic|openai|gemini|session), each provider's `api_key_env` name (or session `command`) and models
  with prices (presets, editable as `name input output cache_read cache_write`). It builds the config via
  `admin.Setup.Build`, validates it with `config.Parse`, shows warnings, then writes the file (never
  overwriting an existing one). Keys are never requested or stored; the UI shows whether each env var is set.
- Screens: Users, Keys, Usage, Providers, Snippets, Server. Keys: tab/shift+tab or 1-6 switch, `?` help, `q` quit.
  - Users: spend this period vs budget, tokens vs limit, status; add/edit form covers every user flag;
    saves go through `admin.SaveUser` (same multi-user guardrail as the CLI) and errors show inline.
  - Keys: `n` creates a key shown once until dismissed; `r` revokes after a y/N confirm.
  - Usage: totals by user/model/day and the last 50 requests, re-read from SQLite every 2s.
  - Providers: kind, multi-user, env var set?, models and prices, config warnings.
  - Snippets: pick user and harness; optional key insertion (kept in memory only).
  - Server: `s` starts/stops the gateway in-process (request count shown); if the listen address already
    answers `/healthz` it reports an external server instead of starting a second one.
