package handlers

import (
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/GameplanePanel/gameplane/api/internal/auth"
)

func TestAIResumeAfterRestart(t *testing.T) {
	f, spawns := newCLIFixture(t, func(call *aiSpawn, emit func(string)) {
		emit(cliInit)
		for prompt := range call.in {
			if prompt == aiResumePrompt {
				emit(cliAssistant(`{"type":"text","text":"Picked up."}`))
				emit(cliDone)
			}
		}
	})
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.h.store.DB.ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for id, name := range map[int64]string{1: "alice", 2: "bob"} {
		exec(`INSERT INTO users(id, username, display_name, email, role) VALUES (?, ?, '', '', 'admin')`, id, name)
	}
	sessions := auth.NewSessionStore(f.h.store)
	if _, _, err := sessions.Create(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	running := f.create(map[string]any{"prompt": "update the plugin"})
	deadline := time.Now().Add(5 * time.Second)
	for saved := ""; saved == ""; {
		if err := f.h.store.DB.QueryRowContext(t.Context(), `SELECT session_id FROM ai_conversations WHERE id = ?`, running.ID).Scan(&saved); err != nil || time.Now().After(deadline) {
			t.Fatalf("session not saved: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	for id, userID := range map[string]int64{"logged-out": 2, "finished": 1} {
		status := aiRunning
		if id == "finished" {
			status = aiIdle
		}
		exec(`INSERT INTO ai_conversations(id, user_id, title, cluster, namespace, server, model, effort, status, error, run_id, input_tokens, output_tokens, created_at, updated_at, session_id) VALUES (?, ?, '', '', '', '', 'claude-opus-5-5', 'medium', ?, '', 'r', 0, 0, ?, ?, 'sess-2')`, id, userID, status, aiNow(), aiNow())
	}

	f.h.interrupt(t.Context())

	router := chi.NewRouter()
	router.Use(sessions.Authenticate)
	restarted := &aiHandler{store: f.h.store, sessions: sessions, router: router, key: f.h.key, spawn: f.h.spawn}
	restarted.mount(t.Context(), router)
	restarted.resume(t.Context())

	f.wait(running.ID, aiIdle)
	if got := f.wait("logged-out", aiFailed); got.Error != aiInterruptedText {
		t.Errorf("logged-out error = %q", got.Error)
	}
	f.wait("finished", aiIdle)
	all := spawns()
	if len(all) != 2 || !slices.Equal(all[1].sent(), []string{aiResumePrompt}) || !hasArg(all[1].args, "--resume", "sess-1") {
		t.Fatalf("spawns = %d, last sent %v", len(all), all[len(all)-1].sent())
	}
	if _, msgs, _ := f.detail(running.ID, ""); len(msgs) != 3 {
		t.Errorf("messages = %s", msgs)
	}
}
