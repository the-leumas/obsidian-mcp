package mcp

import (
	"embed"
	"fmt"
	"strings"
)

//go:embed skills/instructions.md skills/obsidian-vault/SKILL.md skills/obsidian-vault/references/workflows.md
var embeddedSkillsFS embed.FS

// ResourceDef describes an MCP resource advertised by resources/list.
type ResourceDef struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

// ResourceContent is one item returned by resources/read.
type ResourceContent struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
}

type embeddedResource struct {
	def      ResourceDef
	embedLoc string
}

var bundledResources = []embeddedResource{
	{
		def: ResourceDef{
			URI:         "obsidian://instructions",
			Name:        "instructions.md",
			Description: "Lean system prompt defining the Obsidian vault steward identity and core operating principles.",
			MimeType:    "text/markdown",
		},
		embedLoc: "skills/instructions.md",
	},
	{
		def: ResourceDef{
			URI:         "obsidian://skills/obsidian-vault/SKILL.md",
			Name:        "SKILL.md",
			Description: "Obsidian vault stewardship skill: orientation, frontmatter discipline, graph linking, surgical edits with expected_hash, templates, and hygiene.",
			MimeType:    "text/markdown",
		},
		embedLoc: "skills/obsidian-vault/SKILL.md",
	},
	{
		def: ResourceDef{
			URI:         "obsidian://skills/obsidian-vault/references/workflows.md",
			Name:        "workflows.md",
			Description: "Companion workflow patterns for PARA, Maps of Content, daily capture, safe batch refactors, and attachment cleanup.",
			MimeType:    "text/markdown",
		},
		embedLoc: "skills/obsidian-vault/references/workflows.md",
	},
}

// ServerInstructions returns the lean system guidance advertised in
// initialize.instructions.
func ServerInstructions() string {
	b, err := embeddedSkillsFS.ReadFile("skills/instructions.md")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Resources returns all bundled MCP resource definitions.
func Resources() []ResourceDef {
	out := make([]ResourceDef, len(bundledResources))
	for i, r := range bundledResources {
		out[i] = r.def
	}
	return out
}

// ReadResource resolves a bundled MCP resource URI and returns its text content.
func ReadResource(uri string) (ResourceContent, error) {
	want := strings.TrimSpace(uri)
	for _, r := range bundledResources {
		if r.def.URI == want {
			b, err := embeddedSkillsFS.ReadFile(r.embedLoc)
			if err != nil {
				return ResourceContent{}, err
			}
			return ResourceContent{
				URI:      r.def.URI,
				MimeType: r.def.MimeType,
				Text:     string(b),
			}, nil
		}
	}
	return ResourceContent{}, fmt.Errorf("resource not found: %s", uri)
}
