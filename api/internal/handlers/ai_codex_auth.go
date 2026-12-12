package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/GameplanePanel/gameplane/api/internal/auth"
	"github.com/GameplanePanel/gameplane/api/internal/httperr"
	"github.com/GameplanePanel/gameplane/api/internal/kube"
	"github.com/GameplanePanel/gameplane/api/internal/messages"
)

const codexSecret = "gameplane-ai-codex"

type codexLogin struct {
	VerificationURL string `json:"verificationUrl"`
	UserCode        string `json:"userCode"`
	cancel          context.CancelFunc
}

type codexState struct {
	secrets kube.SecretStore
	root    string
	start   func(context.Context, string, string) (*codexRPC, error)
	mu      sync.Mutex
	logins  map[int64]*codexLogin
	slots   chan struct{}
}

func mountCodexSecret(r chi.Router, k *kube.Client, ns string) {
	r.Put("/admin/ai/codex", func(w http.ResponseWriter, req *http.Request) {
		var body struct{ AccessToken string }
		if !aiDecode(w, req, &body) {
			return
		}
		token := strings.TrimSpace(body.AccessToken)
		if token == "" || strings.HasPrefix(token, "sk-") || strings.ContainsAny(token, " \r\n\t\x00") || len(token) > 16384 {
			httperr.WriteMessage(w, req, messages.New("server.ai.codex_token", nil))
			return
		}
		err := upsertLabelledSecret(req.Context(), k, ns, codexSecret, aiSecretLabel, map[string]string{"accessToken": token})
		if errors.Is(err, errNotManagedSecret) {
			httperr.WriteMessage(w, req, messages.New("server.ai.codex_unmanaged", nil))
			return
		}
		if err != nil {
			httperr.Write(w, req, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	r.Delete("/admin/ai/codex", func(w http.ResponseWriter, req *http.Request) {
		if err := deleteManagedSecret(req.Context(), k, ns, codexSecret, aiSecretLabel); err != nil {
			httperr.Write(w, req, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func (c *codexState) home(user int64) string {
	return filepath.Join(c.root, strconv.FormatInt(user, 10))
}

func (h *aiHandler) codexCredential(ctx context.Context, userID int64) (string, bool) {
	if _, err := os.Stat(filepath.Join(h.codex.home(userID), "auth.json")); err == nil {
		return "", true
	}
	secrets := h.codex.secrets
	if secrets != nil {
		secret, err := secrets.Get(ctx, codexSecret, metav1.GetOptions{})
		if err == nil && secret.Labels[aiSecretLabel] == "true" {
			return string(secret.Data["accessToken"]), false
		}
	}
	return "", false
}

func (h *aiHandler) mountChatGPT(r chi.Router) {
	h.codex.root = "/data/codex"
	h.codex.start = startCodex
	h.codex.slots = make(chan struct{}, aiCLIMax)
	h.codex.logins = make(map[int64]*codexLogin)
	r.Post("/ai/chatgpt/login", h.loginChatGPT)
	r.Delete("/ai/chatgpt/login", h.disconnectChatGPT)
}

func (h *aiHandler) loginChatGPT(w http.ResponseWriter, req *http.Request) {
	if !h.settings(req.Context()).Enabled {
		httperr.WriteMessage(w, req, messages.New("server.ai.disabled", nil))
		return
	}
	user := auth.UserFromContext(req.Context()).ID
	h.codex.mu.Lock()
	w.Header().Set("Cache-Control", "no-store")
	if pending := h.codex.logins[user]; pending != nil {
		code := *pending
		h.codex.mu.Unlock()
		if code.UserCode == "" {
			httperr.WriteMessage(w, req, messages.New("server.ai.login_starting", nil))
			return
		}
		writeJSON(w, code)
		return
	}
	select {
	case h.codex.slots <- struct{}{}:
	default:
		h.codex.mu.Unlock()
		http.Error(w, "Codex is busy. Try again later.", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), 15*time.Minute)
	login := &codexLogin{cancel: cancel}
	h.codex.logins[user] = login
	h.codex.mu.Unlock()
	home := h.codex.home(user)
	pending := home + "-login"
	finish := func() {
		cancel()
		_ = os.RemoveAll(pending)
		h.codex.mu.Lock()
		delete(h.codex.logins, user)
		h.codex.mu.Unlock()
		<-h.codex.slots
	}
	_ = os.RemoveAll(pending)
	timer := time.AfterFunc(30*time.Second, cancel)
	c, err := h.codex.start(ctx, pending, "")
	var code codexLogin
	if err == nil {
		err = c.call("account/login/start", map[string]string{"type": "chatgptDeviceCode"}, &code)
	}
	timer.Stop()
	if err != nil || !strings.HasPrefix(code.VerificationURL, "https://") || code.UserCode == "" {
		if c != nil {
			c.close()
		}
		finish()
		http.Error(w, "Could not start ChatGPT sign-in. Check that device code login is available.", http.StatusBadGateway)
		return
	}
	h.codex.mu.Lock()
	login.UserCode, login.VerificationURL = code.UserCode, code.VerificationURL
	h.codex.mu.Unlock()
	go func() {
		defer finish()
		defer c.close()
		for {
			var event codexEvent
			if c.read.Decode(&event) != nil {
				return
			}
			if event.Method != "account/login/completed" {
				continue
			}
			var result struct{ Success bool }
			if json.Unmarshal(event.Params, &result) == nil && result.Success {
				h.codex.mu.Lock()
				if ctx.Err() == nil {
					err := os.MkdirAll(home, 0o700)
					if err == nil {
						err = os.Rename(filepath.Join(pending, "auth.json"), filepath.Join(home, "auth.json"))
					}
					if err != nil {
						slog.Warn("save ChatGPT login", "err", err)
					}
				}
				h.codex.mu.Unlock()
			}
			return
		}
	}()
	writeJSON(w, code)
}

func (h *aiHandler) disconnectChatGPT(w http.ResponseWriter, req *http.Request) {
	user := auth.UserFromContext(req.Context()).ID
	h.codex.mu.Lock()
	defer h.codex.mu.Unlock()
	if login := h.codex.logins[user]; login != nil {
		login.cancel()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, run := range h.live {
		if run.conv.UserID == user && aiIsGPT(run.conv.Model) && !run.ended() {
			httperr.WriteMessage(w, req, messages.New("server.ai.codex_active", nil))
			return
		}
	}
	if err := os.RemoveAll(h.codex.home(user)); err != nil {
		http.Error(w, "Could not disconnect ChatGPT.", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
