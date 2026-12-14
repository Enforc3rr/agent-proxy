// Package all registers every built-in provider.
package all

import (
	_ "github.com/Enforc3rr/agent-proxy/internal/providers/anthropic"
	_ "github.com/Enforc3rr/agent-proxy/internal/providers/gemini"
	_ "github.com/Enforc3rr/agent-proxy/internal/providers/openai"
	_ "github.com/Enforc3rr/agent-proxy/internal/providers/session"
)
