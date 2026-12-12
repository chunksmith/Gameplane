package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

type codexRPC struct {
	write *json.Encoder
	read  *json.Decoder
	close func()
	next  int
}

type codexEvent struct {
	ID     json.RawMessage
	Method string
	Params json.RawMessage
	Result json.RawMessage
	Error  json.RawMessage
}

func startCodex(ctx context.Context, home, token string) (*codexRPC, error) {
	work := filepath.Join(home, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		return nil, fmt.Errorf("codex work directory: %w", err)
	}
	cmd := exec.CommandContext(ctx, "/opt/codex/bin/codex", "app-server", "--stdio", "-c", `cli_auth_credentials_store="file"`, "-c", `web_search="disabled"`)
	for _, feature := range []string{"apps", "plugins", "multi_agent", "multi_agent_v2", "image_generation", "computer_use", "shell_tool", "memories"} {
		cmd.Args = append(cmd.Args, "-c", "features."+feature+"=false")
	}
	cmd.Dir = work
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + home, "CODEX_HOME=" + home, "TMPDIR=" + work}
	if token != "" {
		cmd.Env = append(cmd.Env, "CODEX_ACCESS_TOKEN="+token)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("codex stdin: %w", err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return nil, fmt.Errorf("codex stdout: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start codex: %w", err)
	}
	c := &codexRPC{write: json.NewEncoder(in), read: json.NewDecoder(out), close: func() {
		_ = in.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}}
	err = c.call("initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "gameplane", "version": "1.0.0"},
		"capabilities": map[string]bool{"experimentalApi": true, "requestAttestation": false},
	}, nil)
	if err == nil {
		err = c.write.Encode(map[string]string{"method": "initialized"})
	}
	if err != nil {
		c.close()
		return nil, fmt.Errorf("initialize codex: %w", err)
	}
	return c, nil
}

func (c *codexRPC) call(method string, params, result any) error {
	c.next++
	if err := c.write.Encode(map[string]any{"id": c.next, "method": method, "params": params}); err != nil {
		return fmt.Errorf("write %s: %w", method, err)
	}
	for {
		var event codexEvent
		if err := c.read.Decode(&event); err != nil {
			return fmt.Errorf("read %s: %w", method, err)
		}
		if len(event.ID) == 0 {
			continue
		}
		if event.Method != "" || string(event.ID) != fmt.Sprint(c.next) || len(event.Error) > 0 {
			return errors.New("codex rejected " + method)
		}
		if result != nil {
			if err := json.Unmarshal(event.Result, result); err != nil {
				return fmt.Errorf("decode %s: %w", method, err)
			}
		}
		return nil
	}
}
