package agent

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Managed MCP delivery for GitHub Copilot CLI.
//
// Copilot takes extra servers for one session through
// `--additional-mcp-config @<file>`, which every supported version has (it
// predates 1.0.0, the floor in MinVersions). It adds to the servers Copilot
// loads on its own. The flag repeats and the last definition of a name wins,
// so the daemon passes its file after custom_args: a server configured in
// Multica replaces a same-named one from ~/.copilot/mcp-config.json or from an
// --additional-mcp-config in custom_args, and the others keep loading.
//
// Copilot validates the file as a whole and exits when one entry does not fit
// its schema, so entries are translated instead of passed through, and one that
// cannot be translated is left out of the run. `${VAR}` references stay as
// they are: Copilot resolves them from its own environment, which includes the
// agent's custom_env, and resolving them here would have it expand a
// credential containing `$` a second time.

// prepareCopilotMcp writes the managed set for one run. path is "" when there
// is nothing to load; otherwise the caller removes it with cleanupMcpConfigTemp.
// notice is appended to the prompt and names the servers left out, since the
// brief may still point the agent at their tools.
func (b *copilotBackend) prepareCopilotMcp(raw json.RawMessage) (path, notice string, err error) {
	if !hasManagedMcpConfig(raw) {
		return "", "", nil
	}
	servers, dropped, err := copilotMcpServers(raw)
	if err != nil {
		return "", "", err
	}
	if len(dropped) > 0 {
		b.cfg.Logger.Warn("copilot cannot load these MCP servers; left out of this run", "servers", dropped)
		notice = mcpServersUnavailableNotice(dropped)
	}
	if len(servers) == 0 {
		warnNonCanonicalMcpConfigKey(raw, b.cfg.Logger)
		return "", notice, nil
	}
	data, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		return "", "", fmt.Errorf("marshal copilot mcp_config: %w", err)
	}
	path, err = writeMcpConfigToTemp(data)
	if err != nil {
		return "", "", err
	}
	return path, notice, nil
}

// copilotMcpServers translates the managed set into Copilot's schema. Disabled
// entries are left out silently, because Copilot starts a server marked
// `enabled: false`, and older versions one marked `disabled: true`. Entries
// Copilot would reject are returned in dropped.
func copilotMcpServers(raw json.RawMessage) (servers map[string]any, dropped []string, err error) {
	var doc struct {
		McpServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, fmt.Errorf("parse mcp_config: %w", err)
	}
	servers = make(map[string]any, len(doc.McpServers))
	for name, rawEntry := range doc.McpServers {
		var state struct {
			Enabled  *bool `json:"enabled"`
			Disabled bool  `json:"disabled"`
		}
		if json.Unmarshal(rawEntry, &state) == nil && (state.Disabled || (state.Enabled != nil && !*state.Enabled)) {
			continue
		}
		server, ok := copilotMcpServer(rawEntry)
		if !ok || strings.TrimSpace(name) == "" {
			dropped = append(dropped, name)
			continue
		}
		servers[name] = server
	}
	sort.Strings(dropped)
	return servers, dropped, nil
}

// copilotMcpEntry is the part of a managed entry Copilot understands. Other
// keys belong to other runtimes and are not forwarded.
type copilotMcpEntry struct {
	Type              string            `json:"type"`
	Command           string            `json:"command"`
	Args              []string          `json:"args"`
	Env               map[string]string `json:"env"`
	Cwd               string            `json:"cwd"`
	URL               string            `json:"url"`
	Headers           map[string]string `json:"headers"`
	OAuthClientID     string            `json:"oauthClientId"`
	OAuthPublicClient *bool             `json:"oauthPublicClient"`
	Tools             []string          `json:"tools"`
	Timeout           float64           `json:"timeout"`
}

// copilotMcpServer translates one entry; ok is false for one that is
// malformed or has neither a command nor a URL. Older versions require
// `args` on a local server and `type` on a remote one, so both are always set.
func copilotMcpServer(raw json.RawMessage) (server map[string]any, ok bool) {
	var entry copilotMcpEntry
	if json.Unmarshal(raw, &entry) != nil || entry.Timeout < 0 {
		return nil, false
	}
	server = map[string]any{"tools": []string{"*"}}
	if entry.Tools != nil {
		server["tools"] = entry.Tools
	}
	if entry.Timeout > 0 {
		server["timeout"] = entry.Timeout
	}
	if command := strings.TrimSpace(entry.Command); command != "" {
		server["type"] = "stdio"
		server["command"] = command
		server["args"] = []string{}
		if entry.Args != nil {
			server["args"] = entry.Args
		}
		if len(entry.Env) > 0 {
			server["env"] = entry.Env
		}
		if entry.Cwd != "" {
			server["cwd"] = entry.Cwd
		}
		return server, true
	}
	url := strings.TrimSpace(entry.URL)
	if url == "" {
		return nil, false
	}
	// Copilot knows "http" and "sse". Streamable HTTP has several spellings
	// across runtimes, all of which mean "http" here, as for ACP runtimes.
	server["type"] = "http"
	if strings.EqualFold(strings.TrimSpace(entry.Type), "sse") {
		server["type"] = "sse"
	}
	server["url"] = url
	if len(entry.Headers) > 0 {
		server["headers"] = entry.Headers
	}
	if entry.OAuthClientID != "" {
		server["oauthClientId"] = entry.OAuthClientID
	}
	if entry.OAuthPublicClient != nil {
		server["oauthPublicClient"] = *entry.OAuthPublicClient
	}
	return server, true
}
