//go:build unix

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// copilotMcpFakeScript is a fake Copilot CLI that records its argv, its prompt,
// and the content and mode of the last --additional-mcp-config file, then runs
// tail.
func copilotMcpFakeScript(dir, tail string) string {
	return fmt.Sprintf(`#!/bin/sh
prev=""
for a in "$@"; do
  printf '%%s\n' "$a" >> %[1]q/argv
  if [ "$prev" = "--additional-mcp-config" ]; then file="${a#@}"; fi
  prev="$a"
done
cat > %[1]q/prompt
if [ -n "$file" ]; then
  cat "$file" > %[1]q/config
  ls -l "$file" | cut -c1-10 > %[1]q/mode
fi
touch %[1]q/ready
%[2]s`, dir, tail)
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return strings.TrimSpace(string(raw))
}

// managedMcpFile returns the path of the file the daemon passed.
func managedMcpFile(t *testing.T, argv []string) string {
	t.Helper()
	if len(argv) < 2 || argv[len(argv)-2] != "--additional-mcp-config" || !strings.HasPrefix(argv[len(argv)-1], "@/") {
		t.Fatalf("expected argv to end with --additional-mcp-config @<absolute path>, got %v", argv)
	}
	return strings.TrimPrefix(argv[len(argv)-1], "@")
}

func TestCopilotExecuteDeliversManagedMcp(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, tail, status string
	}{
		{name: "completed run", tail: copilotStreamTail, status: "completed"},
		{name: "failed run", tail: "exit 3\n", status: "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			result := runCopilotFakeWithConfig(t, copilotMcpFakeScript(dir, tc.tail), Config{}, ExecOptions{
				McpConfig: json.RawMessage(`{"mcpServers":{
					"docs":{"url":"https://docs.example/mcp","headers":{"Authorization":"Bearer secret-token"}},
					"broken":{}
				}}`),
				CustomArgs: []string{"--additional-mcp-config", "@/custom.json"},
			})
			if result.Status != tc.status {
				t.Fatalf("status = %q (%s), want %q", result.Status, result.Error, tc.status)
			}

			argv := readArgv(t, filepath.Join(dir, "argv"))
			file := managedMcpFile(t, argv)
			// The user's own file still loads, ahead of the managed one: Copilot
			// lets the last definition of a name win.
			if i := slices.Index(argv, "@/custom.json"); i < 0 || i > len(argv)-3 {
				t.Errorf("expected the custom_args config before the managed one, got %v", argv)
			}
			if strings.Contains(strings.Join(argv, " "), "secret-token") {
				t.Errorf("credential leaked into argv: %v", argv)
			}
			if got := readTestFile(t, filepath.Join(dir, "mode")); got != "-rw-------" {
				t.Errorf("config file mode = %s, want -rw-------", got)
			}
			var config struct {
				McpServers map[string]map[string]any `json:"mcpServers"`
			}
			if err := json.Unmarshal([]byte(readTestFile(t, filepath.Join(dir, "config"))), &config); err != nil {
				t.Fatalf("parse delivered config: %v", err)
			}
			if len(config.McpServers) != 1 || config.McpServers["docs"]["type"] != "http" {
				t.Errorf("delivered servers = %v, want only docs over http", config.McpServers)
			}
			if prompt := readTestFile(t, filepath.Join(dir, "prompt")); !strings.HasPrefix(prompt, "Reply with just OK") || !strings.Contains(prompt, "`broken`") {
				t.Errorf("expected the prompt to name the server left out, got %q", prompt)
			}
			if _, err := os.Stat(filepath.Dir(file)); !os.IsNotExist(err) {
				t.Errorf("expected the config directory to be removed, stat err = %v", err)
			}
		})
	}
}

func TestCopilotExecuteRemovesMcpConfigOnCancel(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	fakePath := filepath.Join(t.TempDir(), "copilot")
	writeTestExecutable(t, fakePath, []byte(copilotMcpFakeScript(dir, "exec sleep 60\n")))
	backend, err := New("copilot", Config{ExecutablePath: fakePath, Logger: slog.Default()})
	if err != nil {
		t.Fatalf("New(copilot): %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	session, err := backend.Execute(ctx, "Reply with just OK", ExecOptions{
		McpConfig: json.RawMessage(`{"mcpServers":{"local":{"command":"npx"}}}`),
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	go func() {
		for range session.Messages {
		}
	}()

	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fake copilot never started")
		}
	}
	file := managedMcpFile(t, readArgv(t, filepath.Join(dir, "argv")))
	// Copilot can read the file again during the session, so it stays.
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("expected the config file while the run is active: %v", err)
	}

	cancel()
	select {
	case result := <-session.Result:
		if result.Status != "aborted" {
			t.Errorf("status = %q, want aborted", result.Status)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("cancelled run never produced a result")
	}
	if _, err := os.Stat(filepath.Dir(file)); !os.IsNotExist(err) {
		t.Errorf("expected the config directory to be removed, stat err = %v", err)
	}
}

func TestCopilotExecuteKeepsArgvWithoutManagedMcp(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	result := runCopilotFakeWithConfig(t, copilotMcpFakeScript(dir, copilotStreamTail), Config{}, ExecOptions{})
	if result.Status != "completed" {
		t.Fatalf("status = %q (%s), want completed", result.Status, result.Error)
	}
	if argv := readArgv(t, filepath.Join(dir, "argv")); slices.Contains(argv, "--additional-mcp-config") {
		t.Errorf("expected no --additional-mcp-config, got %v", argv)
	}
}
