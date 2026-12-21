package handlers

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestAIModelPreference(t *testing.T) {
	f := newAIFixture(t, true)
	if rr := f.do(http.MethodPut, "/ai/model", "", map[string]any{"model": "gpt-9"}); rr.Code != http.StatusBadRequest {
		t.Errorf("unknown model = %d", rr.Code)
	}
	if rr := f.do(http.MethodPut, "/ai/effort", "", map[string]any{"effort": "max"}); rr.Code != http.StatusNoContent {
		t.Fatalf("put effort = %d %s", rr.Code, rr.Body.String())
	}
	if rr := f.do(http.MethodPut, "/ai/model", "", map[string]any{"model": "claude-haiku-5-5"}); rr.Code != http.StatusNoContent {
		t.Fatalf("put model = %d %s", rr.Code, rr.Body.String())
	}
	if rr := f.do(http.MethodGet, "/ai/status", "", nil); !strings.Contains(rr.Body.String(), `"defaultModel":"claude-haiku-5-5"`) || !strings.Contains(rr.Body.String(), `"defaultEffort":"max"`) {
		t.Errorf("alice status after model = %s", rr.Body.String())
	}
	if rr := f.do(http.MethodPut, "/ai/effort", "", map[string]any{"effort": "low"}); rr.Code != http.StatusNoContent {
		t.Fatalf("put effort again = %d", rr.Code)
	}
	if rr := f.do(http.MethodGet, "/ai/status", "", nil); !strings.Contains(rr.Body.String(), `"defaultModel":"claude-haiku-5-5"`) {
		t.Errorf("model changed by effort = %s", rr.Body.String())
	}
	if rr := f.do(http.MethodGet, "/ai/status", "bob", nil); !strings.Contains(rr.Body.String(), `"defaultModel":"claude-opus-5-6"`) || !strings.Contains(rr.Body.String(), `"defaultEffort":"medium"`) {
		t.Errorf("bob status = %s", rr.Body.String())
	}
	if rr := f.do(http.MethodPut, "/ai/model", "", map[string]any{"model": "gpt-6.3-astra"}); rr.Code != http.StatusNoContent {
		t.Fatalf("put gpt model = %d", rr.Code)
	}
	if rr := f.do(http.MethodGet, "/ai/status", "", nil); !strings.Contains(rr.Body.String(), `"defaultModel":"gpt-6.3-astra"`) || !strings.Contains(rr.Body.String(), `"chatgptConnected":false`) {
		t.Errorf("gpt preference status = %s", rr.Body.String())
	}
	if rr := f.do(http.MethodPost, "/ai/conversations", "", map[string]any{"prompt": "hi"}); rr.Code != http.StatusServiceUnavailable {
		t.Errorf("gpt preference without account = %d, want no silent fallback", rr.Code)
	}
}

func TestAIModelDefaults(t *testing.T) {
	f := newAIFixture(t, true)
	if rr := f.do(http.MethodGet, "/ai/status", "", nil); !strings.Contains(rr.Body.String(), `"models":["claude-opus-5-6","claude-sonnet-5-6","claude-haiku-5-5","claude-fable-5-2"]`) {
		t.Errorf("connected claude models = %s", rr.Body.String())
	}
	f.h.key = func(context.Context) (string, bool) { return "", false }
	if rr := f.do(http.MethodGet, "/ai/status", "", nil); !strings.Contains(rr.Body.String(), `"models":[]`) || !strings.Contains(rr.Body.String(), `"defaultModel":"claude-opus-5-6"`) {
		t.Errorf("no provider status = %s", rr.Body.String())
	}
	if rr := f.do(http.MethodPost, "/ai/conversations", "", map[string]any{"prompt": "hi"}); rr.Code != http.StatusServiceUnavailable {
		t.Errorf("no provider create = %d", rr.Code)
	}
}

func TestAIModelGuards(t *testing.T) {
	f := newAIFixture(t, true)
	if rr := f.do(http.MethodPost, "/ai/conversations", "", map[string]any{"prompt": "hi", "model": "gpt-6.2-sol"}); rr.Code != http.StatusServiceUnavailable {
		t.Errorf("gpt create without credential = %d", rr.Code)
	}
	if rr := f.do(http.MethodPost, "/ai/warm", "", map[string]any{"model": "gpt-6.2-sol"}); rr.Code != http.StatusServiceUnavailable {
		t.Errorf("gpt warm without credential = %d", rr.Code)
	}
	for _, body := range []map[string]any{
		{"server": "lobby", "namespace": "g", "repository": "repo"},
		{"repository": "Bad_Name", "namespace": "g"},
		{"repository": "repo"},
	} {
		if rr := f.do(http.MethodPost, "/ai/warm", "", body); rr.Code != http.StatusBadRequest {
			t.Errorf("warm %v = %d", body, rr.Code)
		}
	}
	if rr := f.do(http.MethodPost, "/ai/warm", "", map[string]any{"repository": "repo", "namespace": "g"}); rr.Code != http.StatusNoContent {
		t.Errorf("warm repository = %d %s", rr.Code, rr.Body.String())
	}
	pdf := []aiAttachment{{Name: "doc.pdf", MediaType: "application/pdf", Data: "JVBERi0="}}
	if err := aiCheckPDF("gpt-6.3-astra", pdf); err == nil {
		t.Error("gpt accepted a PDF attachment")
	}
	if err := aiCheckPDF("claude-opus-5-6", pdf); err != nil {
		t.Errorf("claude rejected a PDF attachment: %v", err)
	}
}
