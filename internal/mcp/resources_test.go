package mcp

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/the-leumas/obsidian-mcp/internal/vault"
)

func TestInitializeIncludesResourcesAndInstructions(t *testing.T) {
	v, err := vault.New(t.TempDir(), vault.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	srv := NewServer(v, &out)

	req := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n"
	if err := srv.Serve(strings.NewReader(req)); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	var resp struct {
		Result struct {
			Instructions string `json:"instructions"`
			Capabilities struct {
				Resources map[string]any `json:"resources"`
			} `json:"capabilities"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal initialize response: %v", err)
	}
	if resp.Result.Capabilities.Resources == nil {
		t.Fatalf("expected resources capability in initialize response")
	}
	if strings.TrimSpace(resp.Result.Instructions) == "" {
		t.Fatalf("expected non-empty initialize.instructions")
	}
}

func TestResourcesListTemplatesAndRead(t *testing.T) {
	v, err := vault.New(t.TempDir(), vault.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	srv := NewServer(v, &out)

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"resources/templates/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"obsidian://skills/obsidian-vault/SKILL.md"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"obsidian://does-not-exist"}}`,
	}, "\n") + "\n"

	if err := srv.Serve(strings.NewReader(input)); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 responses, got %d: %s", len(lines), out.String())
	}

	// 1. resources/list contains SKILL.md and instructions.
	var listResp struct {
		Result struct {
			Resources []ResourceDef `json:"resources"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &listResp); err != nil {
		t.Fatal(err)
	}
	foundSkill := false
	foundInstructions := false
	for _, r := range listResp.Result.Resources {
		if strings.HasSuffix(r.URI, "/SKILL.md") && r.Name == "SKILL.md" {
			foundSkill = true
		}
		if r.URI == "obsidian://instructions" {
			foundInstructions = true
		}
	}
	if !foundSkill || !foundInstructions {
		t.Fatalf("expected SKILL.md and instructions resources, got %+v", listResp.Result.Resources)
	}

	// 2. resources/templates/list returns empty array.
	var tplResp struct {
		Result struct {
			ResourceTemplates []any `json:"resourceTemplates"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &tplResp); err != nil {
		t.Fatal(err)
	}
	if tplResp.Result.ResourceTemplates == nil || len(tplResp.Result.ResourceTemplates) != 0 {
		t.Fatalf("expected empty resourceTemplates, got %+v", tplResp.Result.ResourceTemplates)
	}

	// 3. resources/read returns SKILL.md with valid YAML frontmatter (name + description).
	var readResp struct {
		Result struct {
			Contents []ResourceContent `json:"contents"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[2]), &readResp); err != nil {
		t.Fatal(err)
	}
	if len(readResp.Result.Contents) != 1 {
		t.Fatalf("expected 1 content item, got %+v", readResp.Result.Contents)
	}
	text := readResp.Result.Contents[0].Text
	fm, _, hasFM := vault.SplitFrontmatter(text)
	if !hasFM || fm == nil {
		t.Fatalf("SKILL.md frontmatter failed to parse as valid YAML")
	}
	if fm["name"] != "obsidian-vault" {
		t.Fatalf("SKILL.md frontmatter name = %v, want obsidian-vault", fm["name"])
	}
	if desc, ok := fm["description"].(string); !ok || strings.TrimSpace(desc) == "" {
		t.Fatalf("SKILL.md frontmatter missing valid description: %+v", fm)
	}

	// 4. unknown URI returns JSON-RPC error -32002.
	var errResp struct {
		Error *rpcError `json:"error"`
	}
	if err := json.Unmarshal([]byte(lines[3]), &errResp); err != nil {
		t.Fatal(err)
	}
	if errResp.Error == nil || errResp.Error.Code != -32002 {
		t.Fatalf("expected -32002 resource not found error, got %+v", errResp.Error)
	}
}
