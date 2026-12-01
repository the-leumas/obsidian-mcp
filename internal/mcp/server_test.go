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
	if len(listResp.Result.Tools) != 28 {
		t.Fatalf("expected 28 tools, got %d", len(listResp.Result.Tools))
	}

	readOnlyCount := 0
	for _, td := range listResp.Result.Tools {
		if td.Annotations.ReadOnlyHint {
			readOnlyCount++
		}
	}
	if readOnlyCount != 17 {
		t.Fatalf("expected 17 readOnlyHint=true tools, got %d", readOnlyCount)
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

func TestMultiVaultRoutingAndListVaults(t *testing.T) {
	v1, err := vault.New(t.TempDir(), vault.Options{})
	if err != nil {
		t.Fatal(err)
	}
	v2, err := vault.New(t.TempDir(), vault.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	srv := NewMultiServer([]VaultEntry{
		{Name: "personal", Path: v1.Guard().Root(), Default: true, Vault: v1},
		{Name: "work", Path: v2.Guard().Root(), Vault: v2},
	}, &out)

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_vaults","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"create_note","arguments":{"path":"Alpha","content":"in personal"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"create_note","arguments":{"vault":"work","path":"Beta","content":"in work"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read_note","arguments":{"vault":"work","path":"Beta"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"read_note","arguments":{"vault":"missing","path":"Beta"}}}`,
	}, "\n") + "\n"

	if err := srv.Serve(strings.NewReader(input)); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 responses, got %d", len(lines))
	}

	if !strings.Contains(lines[0], "personal") || !strings.Contains(lines[0], "work") {
		t.Fatalf("list_vaults missing expected vaults: %s", lines[0])
	}
	if !strings.Contains(lines[3], "in work") {
		t.Fatalf("expected read_note on work vault to return 'in work': %s", lines[3])
	}
	if !strings.Contains(lines[4], `"isError":true`) || !strings.Contains(lines[4], "unknown vault") {
		t.Fatalf("expected error for unknown vault: %s", lines[4])
	}
}

func TestZeroVaultStartupStillConnects(t *testing.T) {
	var out bytes.Buffer
	srv := NewMultiServer(nil, &out)

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_vaults","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"list_notes","arguments":{}}}`,
	}, "\n") + "\n"

	if err := srv.Serve(strings.NewReader(input)); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 responses, got %d: %s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], `"protocolVersion"`) {
		t.Fatalf("expected valid initialize response: %s", lines[0])
	}
	if !strings.Contains(lines[2], `\"count\": 0`) || !strings.Contains(lines[2], `\"vaults\": []`) {
		t.Fatalf("expected empty list_vaults response: %s", lines[2])
	}
	if !strings.Contains(lines[3], `"isError":true`) || !strings.Contains(lines[3], "no vaults configured") {
		t.Fatalf("expected actionable error for list_notes with 0 vaults: %s", lines[3])
	}
}

// Two vaults can share a label. Names are labels, so both keep their name, and
// targeting by path is unambiguous; targeting by the shared label must error
// rather than silently pick one.
func TestAmbiguousVaultNameErrorsInsteadOfGuessing(t *testing.T) {
	inner := t.TempDir()
	outer := t.TempDir()
	v1, err := vault.New(inner, vault.Options{})
	if err != nil {
		t.Fatal(err)
	}
	v2, err := vault.New(outer, vault.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v1.CreateNote(vault.CreateNoteParams{Path: "OnlyInner", Content: "from inner"}); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	srv := NewMultiServer([]VaultEntry{
		{Name: "Soul_Conduit", Path: v1.Guard().Root(), Default: true, Vault: v1},
		{Name: "Soul_Conduit", Path: v2.Guard().Root(), Vault: v2},
	}, &out)

	innerPath := v1.Guard().Root()
	outerPath := v2.Guard().Root()

	input := strings.Join([]string{
		// 1. list_vaults surfaces the ambiguity.
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_vaults","arguments":{}}}`,
		// 2. The ambiguous label is refused, not guessed.
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read_note","arguments":{"vault":"Soul_Conduit","path":"OnlyInner"}}}`,
		// 3. Targeting by full path still works.
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read_note","arguments":{"vault":"` + innerPath + `","path":"OnlyInner"}}}`,
		// 4. Case-insensitive label match is still unambiguous when unique.
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read_note","arguments":{"vault":"soul_conduit","path":"OnlyInner"}}}`,
	}, "\n") + "\n"

	if err := srv.Serve(strings.NewReader(input)); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 responses, got %d: %s", len(lines), out.String())
	}

	if !strings.Contains(lines[0], `\"note\"`) || !strings.Contains(lines[0], "Soul_Conduit") {
		t.Fatalf("expected list_vaults to flag the shared name: %s", lines[0])
	}
	if !strings.Contains(lines[0], outerPath) {
		t.Fatalf("expected list_vaults to list both paths: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"isError":true`) || !strings.Contains(lines[1], "ambiguous") {
		t.Fatalf("expected an ambiguity error, not a silent pick: %s", lines[1])
	}
	if strings.Contains(lines[1], "from inner") {
		t.Fatalf("ambiguous name must not resolve to any vault: %s", lines[1])
	}
	if !strings.Contains(lines[2], "from inner") {
		t.Fatalf("path targeting should work despite the shared name: %s", lines[2])
	}
	if !strings.Contains(lines[3], `"isError":true`) || !strings.Contains(lines[3], "ambiguous") {
		t.Fatalf("case-insensitive ambiguity must also error: %s", lines[3])
	}
}

// No note when every vault has its own label, so the field is not noise.
func TestNoAmbiguityNoteWhenNamesAreUnique(t *testing.T) {
	v1, err := vault.New(t.TempDir(), vault.Options{})
	if err != nil {
		t.Fatal(err)
	}
	v2, err := vault.New(t.TempDir(), vault.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	srv := NewMultiServer([]VaultEntry{
		{Name: "writing", Path: v1.Guard().Root(), Default: true, Vault: v1},
		{Name: "Soul_Conduit", Path: v2.Guard().Root(), Vault: v2},
	}, &out)

	if err := srv.Serve(strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_vaults","arguments":{}}}` + "\n",
	)); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	line := strings.TrimSpace(out.String())
	if strings.Contains(line, `\"note\"`) {
		t.Fatalf("note must be absent when names are unique: %s", line)
	}
	// Unique labels still resolve case-insensitively by name.
	if _, err := srv.resolveVault([]byte(`{"vault":"soul_conduit"}`)); err != nil {
		t.Fatalf("unique name should resolve case-insensitively: %v", err)
	}
	if strings.Contains(line, `\"default_vault\"`) {
		t.Fatalf("list_vaults should not include redundant default_vault field: %s", line)
	}
}

func TestAmbiguousNameNoteReportsAllDuplicateGroups(t *testing.T) {
	note, ok := ambiguousNameNote([]VaultEntry{
		{Name: "Soul_Conduit", Path: "/a/Soul_Conduit", Default: true},
		{Name: "Soul_Conduit", Path: "/b/Soul_Conduit"},
		{Name: "Soul_Conduit", Path: "/c/Soul_Conduit"},
		{Name: "writing", Path: "/a/writing"},
		{Name: "vault", Path: "/x/vault"},
		{Name: "vault", Path: "/y/vault"},
	})
	if !ok {
		t.Fatalf("expected ambiguity note")
	}
	wantPrefix := `3 vaults use the same name: "Soul_Conduit"; 2 vaults use the same name: "vault".`
	if !strings.HasPrefix(note, wantPrefix) {
		t.Fatalf("got note %q, want prefix %q", note, wantPrefix)
	}
}

func TestLiveVaultRefresh(t *testing.T) {
	v1, err := vault.New(t.TempDir(), vault.Options{})
	if err != nil {
		t.Fatal(err)
	}
	v2, err := vault.New(t.TempDir(), vault.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v2.CreateNote(vault.CreateNoteParams{Path: "Hello", Content: "from v2"}); err != nil {
		t.Fatal(err)
	}

	current := []VaultEntry{
		{Name: "Alpha", Path: v1.Guard().Root(), Default: true, Vault: v1},
	}
	var out bytes.Buffer
	srv := NewMultiServer(current, &out)
	srv.SetVaultRefresher(func() []VaultEntry { return current })

	// Add Beta dynamically without restarting Server.
	current = append(current, VaultEntry{Name: "Beta", Path: v2.Guard().Root(), Vault: v2})

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_vaults","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read_note","arguments":{"vault":"Beta","path":"Hello"}}}`,
	}, "\n") + "\n"

	if err := srv.Serve(strings.NewReader(input)); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 responses, got %d", len(lines))
	}
	if !strings.Contains(lines[0], "Beta") {
		t.Fatalf("list_vaults did not pick up dynamically added vault Beta: %s", lines[0])
	}
	if !strings.Contains(lines[1], "from v2") {
		t.Fatalf("read_note did not resolve dynamically added vault Beta: %s", lines[1])
	}
}

func TestInitializeProtocolVersionNegotiation(t *testing.T) {
	v, err := vault.New(t.TempDir(), vault.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		req  string
		want string
	}{
		{"2024-11-05", "2024-11-05"},
		{"2025-11-25", "2025-11-25"},
		{"2026-07-28", "2026-07-28"},
		{"2026-01-15", "2025-11-25"},
		{"", ProtocolVersion},
	}
	for _, tc := range cases {
		var out bytes.Buffer
		srv := NewServer(v, &out)
		req := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + tc.req + `"}}` + "\n"
		if err := srv.Serve(strings.NewReader(req)); err != nil {
			t.Fatalf("Serve(%q): %v", tc.req, err)
		}
		if !strings.Contains(out.String(), `"protocolVersion":"`+tc.want+`"`) {
			t.Fatalf("initialize(%q) = %s, want protocolVersion %q", tc.req, out.String(), tc.want)
		}
	}
}
