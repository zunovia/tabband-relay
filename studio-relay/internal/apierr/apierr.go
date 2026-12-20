// Package apierr writes the relay's JSON error replies:
// {"error":"<short English text>","code":"<machine code>"}.
package apierr

import (
	"encoding/json"
	"net/http"
)

// Codes the relay uses (upstream errors are passed through unchanged).
const (
	Unauthorized   = "unauthorized"
	RateLimited    = "rate_limited"
	NotAllowed     = "not_allowed"
	TooLarge       = "too_large"
	UpstreamDown   = "upstream_down"
	PairingClosed  = "pairing_closed"
	PairingInvalid = "pairing_invalid"
	BadRequest     = "bad_request"
	RequestTimeout = "request_timeout"
)

// Body is the JSON shape.
type Body struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

// Write sends an error reply.
func Write(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Body{Error: msg, Code: code})
}

// JSON sends a 200-style JSON reply.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
