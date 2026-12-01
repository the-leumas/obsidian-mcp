package vault

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var templateVarRe = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_.-]+)\s*\}\}`)

// ListTemplatesParams configures template discovery.
type ListTemplatesParams struct {
	Folder string `json:"folder,omitempty"`
}

// TemplateInfo describes one Markdown template in the vault.
type TemplateInfo struct {
	Name      string   `json:"name"`
	Path      string   `json:"path"`
	Variables []string `json:"variables,omitempty"`
}

// ListTemplatesResult is returned by ListTemplates.
type ListTemplatesResult struct {
	Folder        string         `json:"folder"`
	DailyTemplate string         `json:"daily_template,omitempty"`
	Count         int            `json:"count"`
	Templates     []TemplateInfo `json:"templates"`
}

// ListTemplates lists Markdown templates in the configured (or specified)
// templates folder along with any {{variable}} placeholders each contains.
func (v *Vault) ListTemplates(p ListTemplatesParams) (ListTemplatesResult, error) {
	explicitFolder := strings.TrimSpace(p.Folder)
	folder := explicitFolder
	if folder == "" {
		folder = v.effectiveTemplatesFolder()
	}
	dailyTpl := ""
	if explicitFolder == "" {
		_, _, dailyTpl = v.effectiveDailySettings()
	}
	startDir, normFolder, err := v.guard.ResolveFolder(folder)
	if err != nil {
		return ListTemplatesResult{}, err
	}
	info, err := os.Stat(startDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ListTemplatesResult{
				Folder:        normFolder,
				DailyTemplate: dailyTpl,
				Count:         0,
				Templates:     []TemplateInfo{},
			}, nil
		}
		return ListTemplatesResult{}, err
	}
	if !info.IsDir() {
		return ListTemplatesResult{}, fmt.Errorf("templates path is not a directory: %s", normFolder)
	}

	templates := []TemplateInfo{}
	err = v.walkMarkdown(startDir, func(absPath, relSlash string, _ fs.DirEntry) error {
		rawBytes, rErr := os.ReadFile(absPath)
		if rErr != nil {
			return nil
		}
		vars := extractTemplateVars(string(rawBytes))
		name := strings.TrimSuffix(path.Base(relSlash), ".md")
		templates = append(templates, TemplateInfo{
			Name:      name,
			Path:      relSlash,
			Variables: vars,
		})
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return ListTemplatesResult{}, err
	}

	sort.Slice(templates, func(i, j int) bool { return templates[i].Path < templates[j].Path })
	return ListTemplatesResult{
		Folder:        normFolder,
		DailyTemplate: dailyTpl,
		Count:         len(templates),
		Templates:     templates,
	}, nil
}

func extractTemplateVars(raw string) []string {
	seen := map[string]struct{}{}
	out := []string{}
	for _, m := range templateVarRe.FindAllStringSubmatch(raw, -1) {
		if len(m) > 1 {
			k := m[1]
			if _, ok := seen[k]; !ok {
				seen[k] = struct{}{}
				out = append(out, k)
			}
		}
	}
	return out
}

// resolveTemplate locates a template by vault-relative path or by name inside
// the configured TemplatesFolder.
func (v *Vault) resolveTemplate(spec string) (absPath, normRel string, err error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return "", "", errors.New("template name or path is required")
	}

	candidates := []string{}
	if strings.Contains(spec, "/") || strings.Contains(spec, `\`) {
		candidates = append(candidates, spec)
	} else {
		if tf := v.effectiveTemplatesFolder(); tf != "" {
			candidates = append(candidates, path.Join(filepath.ToSlash(tf), spec))
		}
		candidates = append(candidates, spec)
	}

	var lastErr error
	for _, c := range candidates {
		abs, rel, rErr := v.guard.ResolveNote(c, true, writeExts)
		if rErr != nil {
			lastErr = rErr
			continue
		}
		if _, statErr := os.Stat(abs); statErr == nil {
			return abs, rel, nil
		} else {
			lastErr = statErr
		}
	}
	if lastErr != nil {
		return "", "", fmt.Errorf("template %q not found: %w", spec, lastErr)
	}
	return "", "", fmt.Errorf("template %q not found", spec)
}

// renderTemplate loads a template, substitutes {{title}}, {{date}}, {{time}},
// and any caller-supplied vars, and returns its parsed frontmatter and body.
func (v *Vault) renderTemplate(spec, targetRel string, now time.Time, extraVars map[string]string) (map[string]any, string, error) {
	absPath, _, err := v.resolveTemplate(spec)
	if err != nil {
		return nil, "", err
	}
	rawBytes, err := os.ReadFile(absPath)
	if err != nil {
		return nil, "", err
	}

	vars := map[string]string{
		"title": strings.TrimSuffix(path.Base(targetRel), path.Ext(targetRel)),
		"date":  now.Format("2006-01-02"),
		"time":  now.Format("15:04"),
	}
	for k, val := range extraVars {
		vars[k] = val
	}

	substituted := templateVarRe.ReplaceAllStringFunc(string(rawBytes), func(match string) string {
		m := templateVarRe.FindStringSubmatch(match)
		if len(m) > 1 {
			if val, ok := vars[m[1]]; ok {
				return val
			}
		}
		return match
	})

	props, body, _ := SplitFrontmatter(substituted)
	return props, body, nil
}
