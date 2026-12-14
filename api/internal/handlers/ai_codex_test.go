package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	kubefake "k8s.io/client-go/kubernetes/fake"

	"github.com/GameplanePanel/gameplane/api/internal/kube"
)

func TestCodexSubscription(t *testing.T) {
	f := newAIFixture(t, true)
	f.h.codex.root = t.TempDir()
	k := &kube.Client{Typed: kubefake.NewClientset()}
	f.h.codex.secrets = k.Secrets(notifNS)
	f.h.key = AIKeyReader(k, notifNS)
	MountAISecret(f.r, k, notifNS)
	put := func(token string) int {
		return f.do(http.MethodPut, "/admin/ai/codex", "", map[string]string{"accessToken": token}).Code
	}
	if put("sk-proj-test") != 422 || put("workspace-token") != 204 {
		t.Fatal("invalid Codex credential handling")
	}
	syncSecretData(t, k, notifNS, codexSecret)
	status := f.do(http.MethodGet, "/ai/status", "", nil).Body.String()
	if !strings.Contains(status, `"configured":true`) || !strings.Contains(status, `"defaultModel":"gpt-6.3-astra"`) || strings.Contains(status, "workspace-token") {
		t.Fatalf("Codex-only status: %s", status)
	}
	if rr := f.do(http.MethodPost, "/ai/warm", "", map[string]string{"model": "claude-sonnet-5-5"}); rr.Code != 503 {
		t.Fatal("Codex credential accepted for Claude")
	}
	writeCodexLogin(t, f.h.codex.home(1))
	if token, personal := f.h.codexCredential(t.Context(), 1); !personal || token != "" {
		t.Error("personal login did not take priority")
	}
	if token, personal := f.h.codexCredential(t.Context(), 2); personal || token != "workspace-token" {
		t.Error("personal login crossed users")
	}
	if f.do(http.MethodDelete, "/ai/chatgpt/login", "", nil).Code != 204 {
		t.Fatal("disconnect failed")
	}
	if f.do(http.MethodDelete, "/admin/ai/codex", "", nil).Code != 204 {
		t.Fatal("delete token failed")
	}
	if token, personal := f.h.codexCredential(t.Context(), 1); personal || token != "" {
		t.Error("credentials still present")
	}
}

func TestCodexSharedDisconnectBeforeTurn(t *testing.T) {
	f := newAIFixture(t, true)
	f.h.codex.root = t.TempDir()
	writeCodexLogin(t, f.h.codex.home(sharedCodexUser))
	k := &kube.Client{Typed: kubefake.NewClientset()}
	f.h.codex.secrets = k.Secrets(notifNS)
	MountAISecret(f.r, k, notifNS)
	if f.do(http.MethodPut, "/admin/ai/codex", "admin", map[string]string{"accessToken": "workspace-token"}).Code != 204 {
		t.Fatal("could not configure fallback token")
	}
	syncSecretData(t, k, notifNS, codexSecret)
	f.routes["GET /repositories/site"] = func() (int, string) {
		if f.do(http.MethodDelete, "/admin/ai/chatgpt/login", "admin", nil).Code != 204 {
			t.Fatal("could not disconnect before the run started")
		}
		return 200, "{}"
	}
	f.h.codex.start = func(_ context.Context, home, token string) (*codexRPC, error) {
		if token != "workspace-token" || !strings.HasPrefix(filepath.Base(home), "run-") {
			t.Error("missing token fallback after shared disconnect")
		}
		events := strings.NewReader(`
{"id":1,"result":{"thread":{"id":"thread"},"model":"gpt-6.2-sol"}}
{"id":2,"result":{}}
{"method":"turn/completed","params":{"threadId":"thread","turn":{"status":"completed"}}}
`)
		return &codexRPC{read: json.NewDecoder(events), write: json.NewEncoder(io.Discard), close: func() {}}, nil
	}
	conv := f.create(map[string]any{"prompt": "inspect", "model": "gpt-6.2-sol", "repository": "site", "namespace": "games"})
	f.wait(conv.ID, aiIdle)
}

func TestCodexTurn(t *testing.T) {
	t.Run("personal", func(t *testing.T) { testCodexTurn(t, true, false) })
	t.Run("shared only", func(t *testing.T) { testCodexTurn(t, false, true) })
	t.Run("shared overrides personal", func(t *testing.T) { testCodexTurn(t, true, true) })
}

func testCodexTurn(t *testing.T, personal, shared bool) {
	f := newAIFixture(t, true)
	f.h.codex.root = t.TempDir()
	home := f.h.codex.home(1)
	if personal {
		writeCodexLogin(t, home)
	}
	if shared {
		home = filepath.Join(f.h.codex.root, "shared")
		writeCodexLogin(t, home)
	}
	f.routes["GET /repositories/site"] = func() (int, string) { return 200, "{}" }
	f.routes["GET /repositories/site/files/read"] = func() (int, string) { return 200, "Use tabs here." }
	var wire bytes.Buffer
	closed := make(chan struct{})
	f.h.codex.start = func(_ context.Context, dir, token string) (*codexRPC, error) {
		if dir != home || token != "" {
			t.Error("wrong ChatGPT credential")
		}
		events := strings.NewReader(`
{"id":1,"result":{"thread":{"id":"thread"},"model":"gpt-6.2-sol"}}
{"id":2,"result":{}}
{"id":3,"method":"item/tool/call","params":{"threadId":"thread","callId":"call_1","namespace":"gameplane","tool":"write_file","arguments":{"file_path":"/test","content":"unsafe"}}}
{"method":"item/agentMessage/delta","params":{"threadId":"thread","delta":"Hello"}}
{"method":"item/completed","params":{"threadId":"thread","item":{"type":"agentMessage","text":"Hello"}}}
{"method":"thread/tokenUsage/updated","params":{"threadId":"thread","tokenUsage":{"total":{"inputTokens":12,"outputTokens":5}}}}
{"method":"turn/completed","params":{"threadId":"thread","turn":{"status":"completed"}}}
`)
		return &codexRPC{read: json.NewDecoder(events), write: json.NewEncoder(&wire), close: func() { close(closed) }}, nil
	}
	conv := f.create(map[string]any{"prompt": "inspect", "model": "gpt-6.2-sol", "effort": "high", "repository": "site", "namespace": "games", "mode": "plan"})
	done := f.wait(conv.ID, aiIdle)
	<-closed
	if done.InputTokens != 12 || done.OutputTokens != 5 {
		t.Errorf("usage = %d/%d", done.InputTokens, done.OutputTokens)
	}
	for _, want := range []string{`"model":"gpt-6.2-sol"`, `"effort":"high"`, `"environments":[]`, "Use tabs here.", `"success":false`, "Plan mode"} {
		if !strings.Contains(wire.String(), want) {
			t.Errorf("Codex exchange missing %q", want)
		}
	}
	_, msgs, _ := f.detail(conv.ID, "")
	if len(msgs) != 4 || !strings.Contains(string(msgs[3]), "Hello") || !strings.Contains(string(msgs[2]), "call_1") {
		t.Fatalf("messages = %s", msgs)
	}
}

func TestCodexInput(t *testing.T) {
	msgs := []json.RawMessage{
		json.RawMessage(`{"role":"user","content":[{"type":"text","text":"earlier"}]}`),
		json.RawMessage(`{"role":"assistant","content":[{"type":"thinking","thinking":"private"},{"type":"text","text":"reply"}]}`),
		json.RawMessage(`{"role":"user","content":[{"type":"document","title":"a","source":{"type":"text","data":"notes"}},{"type":"image","source":{"media_type":"image/png","data":"AQ=="}},{"type":"text","text":"next"}]}`),
	}
	input, err := codexInput(msgs)
	if err != nil || len(input) != 4 || input[2]["url"] != "data:image/png;base64,AQ==" || input[3]["text"] != "next" {
		t.Fatalf("input = %v, %v", input, err)
	}
	history := input[0]["text"].(string)
	if !strings.Contains(history, "earlier") || !strings.Contains(history, "reply") || strings.Contains(history, "private") {
		t.Errorf("history = %s", history)
	}
}

func writeCodexLogin(t *testing.T, home string) {
	t.Helper()
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func completeDeviceLogin(t *testing.T, f *aiFixture, path, user string) {
	t.Helper()
	f.h.codex.root = t.TempDir()
	f.h.codex.slots = make(chan struct{}, 1)
	reader, writer := io.Pipe()
	defer writer.Close()
	var requests bytes.Buffer
	f.h.codex.start = func(_ context.Context, home, token string) (*codexRPC, error) {
		if token != "" {
			t.Fatal("device login used the workspace token")
		}
		if err := os.MkdirAll(home, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte("private"), 0o600); err != nil {
			t.Fatal(err)
		}
		reply := strings.NewReader(`{"id":1,"result":{"verificationUrl":"https://auth.openai.com/codex/device","userCode":"test-code"}}`)
		return &codexRPC{read: json.NewDecoder(io.MultiReader(reply, reader)), write: json.NewEncoder(&requests), close: func() { reader.Close() }}, nil
	}
	for range 2 {
		rr := f.do(http.MethodPost, path, user, nil)
		if rr.Code != 200 || !strings.Contains(rr.Body.String(), "test-code") || strings.Contains(rr.Body.String(), "private") || rr.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("device login = %d %s", rr.Code, rr.Body.String())
		}
	}
	if strings.Count(requests.String(), "chatgptDeviceCode") != 1 {
		t.Fatal("duplicate login session")
	}
	if path == "/admin/ai/chatgpt/login" {
		if rr := f.do(http.MethodPost, path, "bob", nil); rr.Code != http.StatusConflict || strings.Contains(rr.Body.String(), "test-code") {
			t.Fatal("shared login exposed a device code to another administrator")
		}
	}
	if rr := f.do(http.MethodGet, "/ai/status", "", nil); strings.Contains(rr.Body.String(), `"chatgptShared":true`) || strings.Contains(rr.Body.String(), `"chatgptConnected":true`) {
		t.Fatal("accepted incomplete login")
	}
	if _, err := io.WriteString(writer, `{"method":"account/login/completed","params":{"success":true}}`); err != nil {
		t.Fatal(err)
	}
	select {
	case f.h.codex.slots <- struct{}{}:
	case <-time.After(3 * time.Second):
		t.Fatal("login did not finish")
	}
}

func TestChatGPTDeviceLogin(t *testing.T) {
	f := newAIFixture(t, true)
	completeDeviceLogin(t, f, "/ai/chatgpt/login", "")
	if _, connected := f.h.codexCredential(t.Context(), 1); !connected {
		t.Fatal("missing personal login")
	}
	if _, connected := f.h.codexCredential(t.Context(), 2); connected {
		t.Fatal("login crossed accounts")
	}
}

func TestSharedChatGPTDeviceLogin(t *testing.T) {
	const path = "/admin/ai/chatgpt/login"
	f := newAIFixture(t, false)
	completeDeviceLogin(t, f, path, "admin")
	writeCodexLogin(t, f.h.codex.home(1))
	status := func(user string, shared, personal bool) {
		t.Helper()
		rr := f.do(http.MethodGet, "/ai/status", user, nil)
		var state struct{ ChatGPTShared, ChatGPTConnected bool }
		if rr.Code != 200 || json.Unmarshal(rr.Body.Bytes(), &state) != nil || state.ChatGPTShared != shared || state.ChatGPTConnected != personal || strings.Contains(rr.Body.String(), "private") {
			t.Fatalf("unexpected status for %q: %s", user, rr.Body)
		}
	}
	status("", true, true)
	status("bob", true, false)
	if f.do(http.MethodPost, path, "admin", nil).Code != http.StatusConflict {
		t.Fatal("replaced shared login without disconnecting")
	}
	if f.do(http.MethodDelete, "/ai/chatgpt/login", "bob", nil).Code != 204 {
		t.Fatal("personal disconnect failed")
	}
	status("bob", true, false)
	done := make(chan struct{})
	f.h.track(&aiLive{conv: aiConversation{UserID: 2, Model: "gpt-6.2-sol"}, done: done})
	if f.do(http.MethodDelete, path, "admin", nil).Code != http.StatusConflict {
		t.Fatal("disconnected shared account during another user's GPT turn")
	}
	close(done)
	if f.do(http.MethodDelete, path, "admin", nil).Code != 204 {
		t.Fatal("shared disconnect failed")
	}
	status("", false, true)
	status("bob", false, false)
}
