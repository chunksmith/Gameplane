package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

const (
	aiInterrupted     = "interrupted"
	aiInterruptedText = "Interrupted by an API restart."
	aiResumePrompt    = "Automatic message: the panel restarted and cut off your last turn. Check what your last step actually did, then continue from there."
	aiResumeWait      = 10 * time.Second
	aiSessionCookie   = "gameplane_session"
)

func (h *aiHandler) interrupt(ctx context.Context) {
	if _, err := h.store.DB.ExecContext(ctx, `UPDATE ai_conversations SET status = ? WHERE (session_id <> '' OR model LIKE 'gpt-%') AND status IN (?, ?)`, aiInterrupted, aiRunning, aiAwaiting); err != nil {
		slog.Warn("mark interrupted ai runs", "err", err)
	}
}

func (h *aiHandler) resume(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, aiResumeWait)
	defer cancel()
	owners, err := h.takeInterrupted(ctx)
	if err != nil {
		slog.Warn("load interrupted ai runs", "err", err)
		return
	}
	body, _ := json.Marshal(map[string]string{"prompt": aiResumePrompt})
	for id, userID := range owners {
		session, csrf, err := h.sessions.Create(ctx, userID)
		if err != nil {
			slog.Warn("open session to resume ai run", "id", id, "err", err)
			continue
		}
		creds := aiCreds{cookie: aiSessionCookie + "=" + session, csrf: csrf, remoteAddr: "127.0.0.1:0"}
		status, out := routerCall(ctx, h.router, creds, http.MethodPost, "/ai/conversations/"+id+"/messages", body, "application/json")
		if status != http.StatusOK {
			slog.Warn("resume ai run", "id", id, "status", status, "response", aiClip(string(out), 300))
			continue
		}
		slog.Info("resumed ai run", "id", id)
	}
}

func (h *aiHandler) takeInterrupted(ctx context.Context) (map[string]int64, error) {
	rows, err := h.store.DB.QueryContext(ctx, `SELECT c.id, c.user_id FROM ai_conversations c WHERE c.status = ? AND EXISTS (SELECT 1 FROM sessions s WHERE s.user_id = c.user_id AND s.expires_at > ?)`,
		aiInterrupted, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return nil, fmt.Errorf("find interrupted ai runs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	owners := map[string]int64{}
	for rows.Next() {
		var id string
		var userID int64
		if err := rows.Scan(&id, &userID); err != nil {
			return nil, fmt.Errorf("scan interrupted ai run: %w", err)
		}
		owners[id] = userID
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read interrupted ai runs: %w", err)
	}
	if _, err := h.store.DB.ExecContext(ctx, `UPDATE ai_conversations SET status = ?, error = ? WHERE status = ?`, aiFailed, aiInterruptedText, aiInterrupted); err != nil {
		return nil, fmt.Errorf("reset interrupted ai runs: %w", err)
	}
	return owners, nil
}
