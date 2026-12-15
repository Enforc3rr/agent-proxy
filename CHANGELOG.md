# Changelog

## v0.1.0

First release.

- Gateway with per-user API keys, spend budgets (day, week, month, total), token limits, requests per minute, concurrency limits, model allowlists, key expiry, and a durable usage log.
- Budget reservation: each request reserves its worst-case cost before it runs, so concurrent requests cannot overshoot a budget or token limit.
- Passthrough providers for Anthropic, OpenAI and Gemini.
- Session plugin contract and an echo adapter (`agentproxy-session-echo`).
- Terms guardrail.
- Terminal admin UI with a first-run setup wizard.
- `agentproxy version` / `--version`, release binaries for Linux and macOS (amd64, arm64) and Windows (amd64), and `install.sh`.
