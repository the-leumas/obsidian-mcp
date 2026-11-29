package vault

import (
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	wikiLinkRe  = regexp.MustCompile(`\[\[([^\[\]\n]+)\]\]`)
	inlineTagRe = regexp.MustCompile(`(?:^|[\s(])#([A-Za-z][A-Za-z0-9_/-]*)`)
	codeFenceRe = regexp.MustCompile("(?s)```.*?```")
)

// SplitFrontmatter separates leading YAML frontmatter (--- ... ---) from the
// Markdown body. If no valid frontmatter block is present, frontmatter is nil
// and body is the full original content.
func SplitFrontmatter(raw string) (map[string]any, string, bool) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return nil, raw, false
	}
	rest := normalized[4:]
	idx := strings.Index(rest, "\n---\n")
	endLen := 5
	if idx == -1 {
		if strings.HasSuffix(rest, "\n---") {
			idx = len(rest) - 4
			endLen = 4
		} else if rest == "---" {
			return map[string]any{}, "", true
		} else {
			return nil, raw, false
		}
	}
	yamlBlock := rest[:idx]
	body := rest[idx+endLen:]

	props := map[string]any{}
	if strings.TrimSpace(yamlBlock) != "" {
		if err := yaml.Unmarshal([]byte(yamlBlock), &props); err != nil {
			return nil, raw, false
		}
	}
	return props, body, true
}

// RenderNote serializes frontmatter (if non-empty) and body into a Markdown file.
func RenderNote(props map[string]any, body string) (string, error) {
	if len(props) == 0 {
		return body, nil
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(props); err != nil {
		return "", fmt.Errorf("marshal frontmatter: %w", err)
	}
	_ = enc.Close()

	fm := strings.TrimRight(buf.String(), "\n")
	if body == "" {
		return "---\n" + fm + "\n---\n", nil
	}
	if !strings.HasPrefix(body, "\n") {
		return "---\n" + fm + "\n---\n" + body, nil
	}
	return "---\n" + fm + "\n---" + body, nil
}

// ExtractTags returns deduplicated, sorted tags from both YAML frontmatter
// (`tags` / `tag`) and inline `#tag` tokens outside fenced code blocks.
func ExtractTags(props map[string]any, body string) []string {
	seen := map[string]struct{}{}
	add := func(t string) {
		t = strings.TrimPrefix(strings.TrimSpace(t), "#")
		if t != "" {
			seen[t] = struct{}{}
		}
	}

	if props != nil {
		for _, key := range []string{"tags", "tag"} {
			v, ok := props[key]
			if !ok || v == nil {
				continue
			}
			switch tv := v.(type) {
			case string:
				for _, part := range strings.FieldsFunc(tv, func(r rune) bool { return r == ',' || r == ' ' }) {
					add(part)
				}
			case []any:
				for _, item := range tv {
					if s, ok := item.(string); ok {
						add(s)
					}
				}
			case []string:
				for _, s := range tv {
					add(s)
				}
			}
		}
	}

	stripped := codeFenceRe.ReplaceAllString(body, "")
	for _, m := range inlineTagRe.FindAllStringSubmatch(stripped, -1) {
		if len(m) > 1 {
			add(m[1])
		}
	}

	out := make([]string, 0, len(seen))
	for t := range seen {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// ExtractWikiLinks returns deduplicated, sorted wikilink targets (stripped of
// `|alias` and `#heading` suffixes) from body outside fenced code blocks.
func ExtractWikiLinks(body string) []string {
	stripped := codeFenceRe.ReplaceAllString(body, "")
	seen := map[string]struct{}{}
	for _, m := range wikiLinkRe.FindAllStringSubmatch(stripped, -1) {
		if len(m) < 2 {
			continue
		}
		target := parseWikiTarget(m[1])
		if target != "" {
			seen[target] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for l := range seen {
		out = append(out, l)
	}
	sort.Strings(out)
	return out
}

func parseWikiTarget(inner string) string {
	if i := strings.IndexByte(inner, '|'); i >= 0 {
		inner = inner[:i]
	}
	if i := strings.IndexByte(inner, '#'); i >= 0 {
		inner = inner[:i]
	}
	return strings.TrimSpace(inner)
}
