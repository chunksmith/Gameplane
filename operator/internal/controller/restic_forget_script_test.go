package controller

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const fakeResticScript = `restic() {
  echo "call $*" >&2
  case "$1" in
    list) echo "$REMAINING" ;;
    forget)
      [ "$LOCKED" = false ] || return 11
      for arg do
        [ "$arg" != "$FAIL" ] || return 1
        if [ "$arg" = "$MISSING" ]; then echo "Ignoring absent snapshot $arg" >&2; fi
      done ;;
  esac
}
`

func TestForgetScript(t *testing.T) {
	const idA = "abcdef12"
	const idB = "deadbeef"
	cases := []struct {
		name        string
		ids         string
		missing     string
		remaining   string
		fail        string
		locked      bool
		wantErr     bool
		wantForgets int
	}{
		{name: "single id", ids: idA, wantForgets: 1},
		{name: "batch success", ids: idA + " " + idB, wantForgets: 1},
		{name: "single missing counts as success", ids: idB, missing: idB, wantForgets: 1},
		{name: "mixed batch ignores absent id", ids: idA + " " + idB, missing: idB, wantForgets: 1},
		{name: "mixed batch with genuine failure", ids: idA + " " + idB, missing: idB, fail: idA, wantErr: true, wantForgets: 1},
		{name: "reported success but snapshot still present", ids: idA + " " + idB, remaining: idB + "01234567", wantErr: true, wantForgets: 1},
		{name: "single genuine failure", ids: idA, fail: idA, wantErr: true, wantForgets: 1},
		{name: "locked repository propagates", ids: idA + " " + idB, locked: true, wantErr: true, wantForgets: 1},
		{name: "empty", ids: "", wantErr: true},
		{name: "whitespace only", ids: "   ", wantErr: true},
		{name: "non hex", ids: "zzzzzzzz", wantErr: true},
		{name: "shell metacharacters", ids: "abcdef12;rm", wantErr: true},
		{name: "too short", ids: "abc", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			script := strings.ReplaceAll(forgetScript, "/tmp/snapshots", filepath.Join(dir, "snapshots"))
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", fakeResticScript+script)
			cmd.Env = []string{"FORGET_SNAPSHOT_ID=" + tc.ids, "FAIL=" + tc.fail, "MISSING=" + tc.missing,
				"REMAINING=" + tc.remaining, "LOCKED=" + strconv.FormatBool(tc.locked)}
			out, err := cmd.CombinedOutput()
			if gotErr := err != nil; gotErr != tc.wantErr {
				t.Fatalf("exit error = %v, want error %v; output: %s", err, tc.wantErr, out)
			}
			if count := strings.Count(string(out), "call forget "); count != tc.wantForgets {
				t.Fatalf("got %d forget calls, want %d: %s", count, tc.wantForgets, out)
			}
			if tc.wantForgets > 0 && !strings.Contains(string(out), "call forget "+tc.ids+" --retry-lock "+resticRetryLock+" "+resticStuckRequestTimeout) {
				t.Fatalf("unexpected forget arguments: %s", out)
			}
		})
	}
}
