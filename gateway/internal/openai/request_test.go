package openai

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseChatDefaultsAndRewrites(t *testing.T) {
	r, err := ParseChat([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":true,"custom":1}`), 256, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if r.MaxTokens != 256 || !r.Stream || r.ClientWantsUsage {
		t.Fatalf("%+v", r)
	}
	var out map[string]any
	_ = json.Unmarshal(r.Body(), &out)
	if out["max_tokens"].(float64) != 256 || out["custom"].(float64) != 1 {
		t.Fatalf("body: %v", out)
	}
	if !out["stream_options"].(map[string]any)["include_usage"].(bool) {
		t.Fatal("include_usage must be forced on for streams")
	}
}

func TestParseChatValidation(t *testing.T) {
	cases := map[string]string{
		`not json`:                                        "JSON object",
		`{"messages":[{"role":"user"}]}`:                  "'model'",
		`{"model":"m","messages":[]}`:                     "'messages'",
		`{"model":"m","messages":[{}],"max_tokens":5000}`: "exceeds the gateway cap",
		`{"model":"m","messages":[{}],"max_tokens":0}`:    "positive integer",
		`{"model":"m","messages":[{}],"n":2}`:             "not supported",
	}
	for body, want := range cases {
		_, err := ParseChat([]byte(body), 256, 1024)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want error containing %q, got %v", body, want, err)
		}
	}
}

func TestMaxCompletionTokensAlias(t *testing.T) {
	r, err := ParseChat([]byte(`{"model":"m","messages":[{}],"max_completion_tokens":64}`), 256, 1024)
	if err != nil || r.MaxTokens != 64 {
		t.Fatalf("%v %v", r, err)
	}
	if strings.Contains(string(r.Body()), "max_completion_tokens") {
		t.Fatal("alias should be normalised to max_tokens")
	}
}

func TestCacheKey(t *testing.T) {
	a, _ := ParseChat([]byte(`{"model":"m","temperature":0,"messages":[{"role":"user","content":"x"}],"user":"u1"}`), 256, 1024)
	b, _ := ParseChat([]byte(`{"messages":[{"role":"user","content":"x"}],"user":"u2","temperature":0,"model":"m"}`), 256, 1024)
	ka, _ := a.CacheKey("search")
	kb, _ := b.CacheKey("search")
	if ka != kb {
		t.Fatal("field order and 'user' must not change the cache key")
	}
	if kc, _ := a.CacheKey("marketing"); kc == ka {
		t.Fatal("cache must be scoped per team")
	}
	hot, _ := ParseChat([]byte(`{"model":"m","temperature":0.7,"messages":[{}]}`), 256, 1024)
	none, _ := ParseChat([]byte(`{"model":"m","messages":[{}]}`), 256, 1024)
	if hot.Cacheable() || none.Cacheable() {
		t.Fatal("only explicit temperature=0 requests are cacheable")
	}
}
