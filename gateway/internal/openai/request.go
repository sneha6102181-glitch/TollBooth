// Package openai parses and rewrites OpenAI-style chat completion requests.
// The request is kept as raw JSON fields so unknown parameters pass through
// to the model server untouched; only fields the gateway governs are rewritten.
package openai

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

type ChatRequest struct {
	fields           map[string]json.RawMessage
	Model            string
	Stream           bool
	ClientWantsUsage bool // client asked for stream_options.include_usage itself
	MaxTokens        int  // effective completion cap (defaulted, validated)
	Temperature      *float64
	N                int
	PromptChars      int
}

type RequestError struct{ Msg string }

func (e *RequestError) Error() string { return e.Msg }

func bad(format string, a ...any) error { return &RequestError{Msg: fmt.Sprintf(format, a...)} }

// ParseChat validates the request and applies gateway policy:
//   - max_tokens defaults to defMax and may not exceed capMax. Without a cap the
//     budget reservation would be meaningless (generation could run to ctx size).
//   - streaming requests always ask upstream for a final usage chunk, so every
//     request is billed from real token counts, not estimates.
func ParseChat(body []byte, defMax, capMax int) (*ChatRequest, error) {
	var f map[string]json.RawMessage
	if err := json.Unmarshal(body, &f); err != nil {
		return nil, bad("request body must be a JSON object: %v", err)
	}
	r := &ChatRequest{fields: f, N: 1}
	if err := json.Unmarshal(f["model"], &r.Model); err != nil || r.Model == "" {
		return nil, bad("'model' is required")
	}
	var msgs []json.RawMessage
	if err := json.Unmarshal(f["messages"], &msgs); err != nil || len(msgs) == 0 {
		return nil, bad("'messages' must be a non-empty array")
	}
	r.PromptChars = len(f["messages"])
	if raw, ok := f["stream"]; ok {
		if err := json.Unmarshal(raw, &r.Stream); err != nil {
			return nil, bad("'stream' must be a boolean")
		}
	}
	if raw, ok := f["temperature"]; ok && string(raw) != "null" {
		var t float64
		if err := json.Unmarshal(raw, &t); err != nil {
			return nil, bad("'temperature' must be a number")
		}
		r.Temperature = &t
	}
	if raw, ok := f["n"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &r.N); err != nil || r.N < 1 {
			return nil, bad("'n' must be a positive integer")
		}
		if r.N > 1 {
			return nil, bad("'n' > 1 is not supported by this gateway")
		}
	}

	// max_completion_tokens is the newer OpenAI name; accept either.
	r.MaxTokens = defMax
	for _, k := range []string{"max_completion_tokens", "max_tokens"} {
		if raw, ok := f[k]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &r.MaxTokens); err != nil || r.MaxTokens < 1 {
				return nil, bad("'%s' must be a positive integer", k)
			}
			break
		}
	}
	if r.MaxTokens > capMax {
		return nil, bad("max_tokens %d exceeds the gateway cap of %d", r.MaxTokens, capMax)
	}
	delete(f, "max_completion_tokens")
	f["max_tokens"] = json.RawMessage(fmt.Sprint(r.MaxTokens))

	if r.Stream {
		var so struct {
			IncludeUsage bool `json:"include_usage"`
		}
		_ = json.Unmarshal(f["stream_options"], &so)
		r.ClientWantsUsage = so.IncludeUsage
		f["stream_options"] = json.RawMessage(`{"include_usage":true}`)
	}
	return r, nil
}

// Body returns the rewritten request. json.Marshal sorts map keys, so equal
// requests always serialise identically (this is what makes cache keys stable).
func (r *ChatRequest) Body() []byte {
	b, _ := json.Marshal(r.fields)
	return b
}

// EstimatePromptTokens over-estimates on purpose (~3 chars/token, plus framing):
// the reservation is corrected to the real count after the response.
func (r *ChatRequest) EstimatePromptTokens() int { return r.PromptChars/3 + 16 }

// Cacheable: only deterministic, non-streaming, single-choice requests.
// Caching a temperature>0 request would silently remove the randomness the
// client asked for.
func (r *ChatRequest) Cacheable() bool {
	return !r.Stream && r.Temperature != nil && *r.Temperature == 0 && r.N == 1
}

// CacheKey is scoped per team: teams never see each other's cached answers.
func (r *ChatRequest) CacheKey(team string) (string, error) {
	if !r.Cacheable() {
		return "", errors.New("request is not cacheable")
	}
	f := make(map[string]json.RawMessage, len(r.fields))
	for k, v := range r.fields {
		if k == "user" { // end-user id does not change the answer
			continue
		}
		f[k] = v
	}
	b, _ := json.Marshal(f)
	h := sha256.Sum256(append([]byte(team+"\x00"), b...))
	return hex.EncodeToString(h[:]), nil
}

// Usage is the OpenAI usage block.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
}

func (u Usage) Total() int { return u.PromptTokens + u.CompletionTokens }

// ErrorBody renders an OpenAI-shaped error.
func ErrorBody(typ, code, msg string) []byte {
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"message": msg, "type": typ, "code": code}})
	return b
}
