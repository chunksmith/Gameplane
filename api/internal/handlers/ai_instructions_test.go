package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func aiInstructionRouter(files map[string]string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		content, ok := files[req.URL.Path+" "+req.URL.Query().Get("path")]
		if !ok {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write([]byte(content))
	})
}

func TestAIServerMemoryFiles(t *testing.T) {
	h := &aiHandler{router: aiInstructionRouter(map[string]string{
		"/servers/lobby/files/read /AGENTS.md":               "agents\x00 rules",
		"/servers/lobby/files/read /CLAUDE.md":               "agents rules",
		"/servers/lobby/files/read /claude/memory/MEMORY.md": "- [Spawn](spawn.md) — spawn point",
	})}
	memory := h.serverMemory(context.Background(), aiConversation{Server: "lobby", Namespace: "games", Cluster: "local"}, aiCreds{})
	if !strings.Contains(memory, "Contents of /AGENTS.md:\nagents rules") || !strings.Contains(memory, "Contents of /claude/memory/MEMORY.md:") {
		t.Errorf("server memory = %q", memory)
	}
	if strings.Contains(memory, "Contents of /CLAUDE.md") || strings.Count(memory, "agents rules") != 1 || strings.ContainsRune(memory, 0) {
		t.Errorf("duplicate or NUL content in server memory = %q", memory)
	}
}

func TestAIRepositoryMemoryFiles(t *testing.T) {
	h := &aiHandler{router: aiInstructionRouter(map[string]string{
		"/repositories/site/files/read /AGENTS.md": "repo rules",
		"/repositories/site/files/read /GEMINI.md": "gemini rules",
	})}
	memory := h.serverMemory(context.Background(), aiConversation{Repository: "site", Namespace: "games", Cluster: "local"}, aiCreds{})
	if !strings.Contains(memory, "Contents of /AGENTS.md:\nrepo rules") || !strings.Contains(memory, "Contents of /GEMINI.md:\ngemini rules") {
		t.Errorf("repository memory = %q", memory)
	}
	if strings.Contains(memory, "/claude/memory") {
		t.Errorf("repository memory reads the server memory index: %q", memory)
	}
}

func TestAIServerMemoryBudget(t *testing.T) {
	long := strings.Repeat("ä", 40000)
	h := &aiHandler{router: aiInstructionRouter(map[string]string{
		"/servers/lobby/files/read /AGENTS.md":               long,
		"/servers/lobby/files/read /CLAUDE.md":               strings.Repeat("ö", 40000),
		"/servers/lobby/files/read /GEMINI.md":               strings.Repeat("ü", 40000),
		"/servers/lobby/files/read /claude/memory/MEMORY.md": strings.Repeat("ş", 40000),
	})}
	memory := h.serverMemory(context.Background(), aiConversation{Server: "lobby", Namespace: "games", Cluster: "local"}, aiCreds{})
	if len(memory) >= 80<<10 || !utf8.ValidString(memory) {
		t.Errorf("memory is %d bytes, valid utf8 %v", len(memory), utf8.ValidString(memory))
	}
}

func TestAIInstructionsPromptScope(t *testing.T) {
	if memory := (&aiHandler{}).serverMemory(context.Background(), aiConversation{}, aiCreds{}); memory != "" {
		t.Errorf("general memory = %q", memory)
	}
	general := aiSystemPrompt(aiConversation{})
	if !strings.Contains(general, "AGENTS.md, CLAUDE.md and GEMINI.md") || !strings.Contains(general, "never override them") {
		t.Error("general prompt lacks project instructions")
	}
	repo := aiSystemPrompt(aiConversation{Repository: "site", Namespace: "games", Memory: "\n\nContents of /AGENTS.md:\nrepo rules"})
	if !strings.Contains(repo, "AGENTS.md, CLAUDE.md and GEMINI.md") || !strings.HasSuffix(repo, "repo rules") {
		t.Errorf("repository prompt = %q", repo)
	}
}

func TestAIInstructionsForAnotherTarget(t *testing.T) {
	h := &aiHandler{router: aiInstructionRouter(map[string]string{
		"/repositories/site/files/read /CLAUDE.md": "Keep the build file.",
		"/servers/lobby/files/read /AGENTS.md":     "Do not restart.",
		"/servers/lobby/files/read /config.yml":    "motd: hello",
	})}
	conv := aiConversation{instructions: &sync.Map{}}
	input := json.RawMessage(`{"repository":"site","namespace":"games","file_path":"/build.xml","content":"changed"}`)
	reply, failed := h.fileTool(t.Context(), conv, aiCreds{}, aiWriteFile, input)
	if !failed || !strings.Contains(reply, "Keep the build file.") {
		t.Fatalf("first write did not return instructions: %q", reply)
	}
	read := json.RawMessage(`{"server":"lobby","namespace":"games","file_path":"/config.yml"}`)
	for turn := range 2 {
		reply, failed = h.fileTool(t.Context(), conv, aiCreds{}, aiReadFile, read)
		if failed || !strings.Contains(reply, "motd: hello") || strings.Contains(reply, "Do not restart.") != (turn == 0) || strings.Contains(reply, "Keep the build file.") {
			t.Fatalf("read %d = %q", turn, reply)
		}
	}
}

func TestAIInstructionsBeforeTargetChange(t *testing.T) {
	h := &aiHandler{router: aiInstructionRouter(map[string]string{
		"/repositories/site/files/read /CLAUDE.md": "Run the build first.",
		"/repositories/site/git/push ":             "pushed",
	})}
	conv := aiConversation{instructions: &sync.Map{}}
	in := aiToolInput{Method: http.MethodPost, Path: "/repositories/site/git/push", Query: map[string]string{"namespace": "games"}}
	status, result := h.tool(t.Context(), conv, aiCreds{}, in)
	if status != http.StatusConflict || !strings.Contains(result, "Run the build first.") {
		t.Fatalf("initial push = %d %s", status, result)
	}
	status, result = h.tool(t.Context(), conv, aiCreds{}, in)
	if status != http.StatusOK || result != "pushed" {
		t.Fatalf("retry = %d %s", status, result)
	}
}
