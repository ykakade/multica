package agent

import (
	"encoding/json"
	"log/slog"
	"reflect"
	"testing"
)

func TestCopilotMcpServersTranslatesEntries(t *testing.T) {
	t.Parallel()

	servers, dropped, err := copilotMcpServers(json.RawMessage(`{"mcpServers":{
		"bare":     {"command":"npx"},
		"local":    {"type":"stdio","command":"npx","args":["-y","pkg"],"env":{"TOKEN":"${TOKEN}"},"cwd":"/srv","timeout":30000,"tools":["read"]},
		"untyped":  {"url":"https://a.example/mcp","env_http_headers":{"X":"Y"}},
		"stream":   {"type":"streamable-http","url":"https://b.example/mcp","headers":{"Authorization":"Bearer ${TOKEN}"}},
		"legacy":   {"type":"SSE","url":"https://c.example/sse"},
		"oauth":    {"type":"http","url":"https://d.example/mcp","oauthClientId":"id","oauthPublicClient":false},
		"off":      {"command":"npx","enabled":false},
		"disabled": {"command":"npx","disabled":true},
		"empty":    {},
		"badenv":   {"command":"npx","env":{"PORT":3000}},
		"badargs":  {"command":"npx","args":"-y"},
		"scalar":   "npx"
	}}`))
	if err != nil {
		t.Fatalf("copilotMcpServers: %v", err)
	}

	raw, err := json.Marshal(servers)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got, want any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal got: %v", err)
	}
	if err := json.Unmarshal([]byte(`{
		"bare":    {"type":"stdio","command":"npx","args":[],"tools":["*"]},
		"local":   {"type":"stdio","command":"npx","args":["-y","pkg"],"env":{"TOKEN":"${TOKEN}"},"cwd":"/srv","timeout":30000,"tools":["read"]},
		"untyped": {"type":"http","url":"https://a.example/mcp","tools":["*"]},
		"stream":  {"type":"http","url":"https://b.example/mcp","headers":{"Authorization":"Bearer ${TOKEN}"},"tools":["*"]},
		"legacy":  {"type":"sse","url":"https://c.example/sse","tools":["*"]},
		"oauth":   {"type":"http","url":"https://d.example/mcp","oauthClientId":"id","oauthPublicClient":false,"tools":["*"]}
	}`), &want); err != nil {
		t.Fatalf("unmarshal want: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("servers =\n%v\nwant\n%v", got, want)
	}
	// Servers the user switched off are not reported as failures.
	if want := []string{"badargs", "badenv", "empty", "scalar"}; !reflect.DeepEqual(dropped, want) {
		t.Errorf("dropped = %v, want %v", dropped, want)
	}
}

func TestPrepareCopilotMcpWritesNothingWithoutServers(t *testing.T) {
	t.Parallel()

	b := &copilotBackend{cfg: Config{Logger: slog.Default()}}
	for _, raw := range []string{"", "null", "{}", `{"mcpServers":{}}`, `{"mcpServers":{"off":{"command":"npx","disabled":true}}}`} {
		path, notice, err := b.prepareCopilotMcp(json.RawMessage(raw))
		if path != "" || notice != "" || err != nil {
			t.Errorf("prepareCopilotMcp(%q) = %q, %q, %v; want nothing", raw, path, notice, err)
		}
	}
	if _, _, err := b.prepareCopilotMcp(json.RawMessage(`{"mcpServers":[]}`)); err == nil {
		t.Error("expected an error for a malformed mcpServers value")
	}
}
