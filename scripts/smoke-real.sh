#!/usr/bin/env bash
# Real-vendor smoke test: runs one gateway on a temp dir and sends a few small
# requests through it to every vendor whose API key is set in the environment.
# Keys are read from the env only; nothing is written to disk except a temp
# config (env var names) and a temp SQLite DB. Cost: a few cents at most.
#
#   ANTHROPIC_API_KEY=... OPENAI_API_KEY=... GEMINI_API_KEY=... scripts/smoke-real.sh
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
dir=$(mktemp -d)
port=${SMOKE_PORT:-18999}
pass=0 fail=0
ok()   { echo "PASS  $*"; pass=$((pass+1)); }
bad()  { echo "FAIL  $*"; fail=$((fail+1)); }

go build -o "$dir/agentproxy" "$root/cmd/agentproxy"

{
  echo "listen: 127.0.0.1:$port"
  echo "db: $dir/ap.db"
  echo "providers:"
  [ -n "${ANTHROPIC_API_KEY:-}" ] && echo "  - {name: anthropic, type: anthropic, settings: {api_key_env: ANTHROPIC_API_KEY}}"
  [ -n "${OPENAI_API_KEY:-}" ]    && echo "  - {name: openai, type: openai, settings: {api_key_env: OPENAI_API_KEY}}"
  [ -n "${GEMINI_API_KEY:-}" ]    && echo "  - {name: gemini, type: gemini, settings: {api_key_env: GEMINI_API_KEY}}"
  echo "models:"
  [ -n "${ANTHROPIC_API_KEY:-}" ] && echo "  - {name: 'claude-*', provider: anthropic, price: {input: 4, output: 20, cache_read: 0.2, cache_write: 5}}"
  [ -n "${OPENAI_API_KEY:-}" ]    && echo "  - {name: 'gpt-*', provider: openai, price: {input: 2, output: 10, cache_read: 0.2}}"
  [ -n "${GEMINI_API_KEY:-}" ]    && echo "  - {name: 'gemini-*', provider: gemini, price: {input: 1, output: 5, cache_read: 0.1}}"
  true
} > "$dir/agentproxy.yaml"

if ! grep -q "type:" "$dir/agentproxy.yaml"; then
  echo "No vendor key set. Export ANTHROPIC_API_KEY, OPENAI_API_KEY and/or GEMINI_API_KEY."; exit 2
fi

export AGENTPROXY_CONFIG="$dir/agentproxy.yaml"
"$dir/agentproxy" user add smoke --models 'claude-*,gpt-*,gemini-*' --budget 1 --period day >/dev/null
key=$("$dir/agentproxy" key new smoke | grep -o 'ap-[A-Za-z0-9_-]*' | head -1)

"$dir/agentproxy" serve >"$dir/serve.log" 2>&1 &
pid=$!
trap 'kill $pid 2>/dev/null; wait $pid 2>/dev/null; rm -rf "$dir"' EXIT
for _ in $(seq 50); do curl -sf "127.0.0.1:$port/healthz" >/dev/null && break; sleep 0.1; done
base="http://127.0.0.1:$port"

if [ -n "${ANTHROPIC_API_KEY:-}" ]; then
  m=${SMOKE_CLAUDE_MODEL:-claude-haiku-5-5}
  out=$(curl -s "$base/v1/messages" -H "x-api-key: $key" -H 'anthropic-version: 2023-06-01' -H 'content-type: application/json' \
    -d "{\"model\":\"$m\",\"max_tokens\":32,\"messages\":[{\"role\":\"user\",\"content\":\"Reply with the word pong.\"}]}")
  echo "$out" | grep -qi pong && ok "anthropic /v1/messages ($m)" || bad "anthropic /v1/messages: $out"
  out=$(curl -sN "$base/v1/messages" -H "x-api-key: $key" -H 'anthropic-version: 2023-06-01' -H 'content-type: application/json' \
    -d "{\"model\":\"$m\",\"max_tokens\":32,\"stream\":true,\"messages\":[{\"role\":\"user\",\"content\":\"Reply with the word pong.\"}]}")
  echo "$out" | grep -q message_stop && ok "anthropic streaming" || bad "anthropic streaming: ${out:0:300}"
  if command -v claude >/dev/null; then
    out=$(ANTHROPIC_BASE_URL=$base ANTHROPIC_AUTH_TOKEN=$key ANTHROPIC_API_KEY= timeout 120 \
      claude -p --model "$m" "Reply with the word pong and nothing else." 2>&1 || true)
    echo "$out" | grep -qi pong && ok "Claude Code via gateway" || bad "Claude Code via gateway: ${out:0:300}"
  fi
fi

if [ -n "${OPENAI_API_KEY:-}" ]; then
  m=${SMOKE_OPENAI_MODEL:-gpt-5-mini}
  out=$(curl -s "$base/v1/responses" -H "Authorization: Bearer $key" -H 'content-type: application/json' \
    -d "{\"model\":\"$m\",\"input\":\"Reply with the word pong.\"}")
  echo "$out" | grep -qi pong && ok "openai /v1/responses ($m)" || bad "openai /v1/responses: ${out:0:300}"
fi

if [ -n "${GEMINI_API_KEY:-}" ]; then
  m=${SMOKE_GEMINI_MODEL:-gemini-2.5-flash}
  out=$(curl -s "$base/v1beta/models/$m:generateContent" -H "x-goog-api-key: $key" -H 'content-type: application/json' \
    -d '{"contents":[{"parts":[{"text":"Reply with the word pong."}]}]}')
  echo "$out" | grep -qi pong && ok "gemini generateContent ($m)" || bad "gemini generateContent: ${out:0:300}"
fi

echo; "$dir/agentproxy" usage --by model
echo; echo "$pass passed, $fail failed"
[ "$fail" -eq 0 ]
