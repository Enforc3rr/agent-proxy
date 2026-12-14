package gateway

import (
	"encoding/json"
	"net/http"

	"github.com/Enforc3rr/agent-proxy/internal/plugin"
)

type errKind struct{ anthropic, openai, gemini string }

func kindFor(status int) errKind {
	switch status {
	case 400:
		return errKind{"invalid_request_error", "invalid_request_error", "INVALID_ARGUMENT"}
	case 401:
		return errKind{"authentication_error", "invalid_request_error", "UNAUTHENTICATED"}
	case 403:
		return errKind{"permission_error", "permission_error", "PERMISSION_DENIED"}
	case 404:
		return errKind{"not_found_error", "invalid_request_error", "NOT_FOUND"}
	case 405:
		return errKind{"invalid_request_error", "invalid_request_error", "INVALID_ARGUMENT"}
	case 429:
		return errKind{"rate_limit_error", "rate_limit_error", "RESOURCE_EXHAUSTED"}
	case 502, 503:
		return errKind{"api_error", "api_error", "UNAVAILABLE"}
	}
	return errKind{"api_error", "api_error", "INTERNAL"}
}

// writeError writes an error in the wire's own JSON shape.
func writeError(w http.ResponseWriter, wire plugin.Wire, status int, code, msg string) {
	k := kindFor(status)
	var body any
	switch wire {
	case plugin.WireOpenAIResponses:
		body = map[string]any{"error": map[string]any{"message": msg, "type": k.openai, "code": code}}
	case plugin.WireGemini:
		body = map[string]any{"error": map[string]any{"code": status, "message": msg, "status": k.gemini}}
	default:
		body = map[string]any{"type": "error", "error": map[string]any{"type": k.anthropic, "message": msg}}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

// recorder wraps the ResponseWriter handed to providers.
type recorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *recorder) WriteHeader(code int) {
	if r.wrote {
		return
	}
	r.wrote = true
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if !r.wrote {
		r.WriteHeader(http.StatusOK)
	}
	return r.ResponseWriter.Write(b)
}

func (r *recorder) Flush() {
	if !r.wrote {
		r.WriteHeader(http.StatusOK)
	}
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
