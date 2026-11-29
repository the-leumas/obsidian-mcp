package mcp

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/the-leumas/obsidian-mcp/internal/vault"
)

func TestMCPStdioHandshakeAndTools(t *testing.T) {
	v, err := vault.New(t.TempDir(), vault.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	srv := NewServer(v, &out)

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"create_note","arguments":{"path":"Hello","content":"# Hi\n"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read_note","arguments":{"path":"Hello"}}}`,
	}, "\n") + "\n"

	if err := srv.Serve(strings.NewReader(input)); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 responses, got %d: %s", len(lines), out.String())
	}

	var initResp struct {
		Result struct {
			ServerInfo struct {
				Name  string `json:"name"`
				Icons []struct {
					Src      string `json:"src"`
					MimeType string `json:"mimeType"`
				} `json:"icons"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &initResp); err != nil {
		t.Fatalf("unmarshal initialize: %v", err)
	}
	if len(initResp.Result.ServerInfo.Icons) == 0 || !strings.HasPrefix(initResp.Result.ServerInfo.Icons[0].Src, "data:image/svg+xml;base64,") {
		t.Fatalf("expected SVG data URI icon in serverInfo, got %+v", initResp.Result.ServerInfo.Icons)
	}

	var listResp struct {
		Result struct {
			Tools []ToolDef `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	if len(listResp.Result.Tools) != 22 {
		t.Fatalf("expected 22 tools, got %d", len(listResp.Result.Tools))
	}

	readOnlyCount := 0
	for _, td := range listResp.Result.Tools {
		if td.Annotations.ReadOnlyHint {
			readOnlyCount++
		}
	}
	if readOnlyCount != 13 {
		t.Fatalf("expected 13 readOnlyHint=true tools, got %d", readOnlyCount)
	}

	var readResp struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[3]), &readResp); err != nil {
		t.Fatalf("unmarshal read_note: %v", err)
	}
	if readResp.Result.IsError || len(readResp.Result.Content) == 0 || !strings.Contains(readResp.Result.Content[0].Text, "Hello.md") {
		t.Fatalf("unexpected read_note response: %+v", readResp)
	}
}
