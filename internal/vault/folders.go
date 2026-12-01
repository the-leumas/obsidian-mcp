package vault

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
)

const MaxCreateFolders = 50

// CreateFolderParams creates one or more vault-relative folders (including any
// missing parent folders) without creating dummy notes.
type CreateFolderParams struct {
	Path  string   `json:"path,omitempty"`
	Paths []string `json:"paths,omitempty"`
}

// CreateFolderResult reports which folders were newly created vs already present.
type CreateFolderResult struct {
	Created        []string `json:"created"`
	AlreadyExisted []string `json:"already_existed,omitempty"`
}

// CreateFolder creates one or more guarded folders inside the vault.
func (v *Vault) CreateFolder(p CreateFolderParams) (CreateFolderResult, error) {
	rawPaths := make([]string, 0, len(p.Paths)+1)
	if strings.TrimSpace(p.Path) != "" {
		rawPaths = append(rawPaths, p.Path)
	}
	rawPaths = append(rawPaths, p.Paths...)
	if len(rawPaths) == 0 {
		return CreateFolderResult{}, errors.New("path or paths is required")
	}
	if len(rawPaths) > MaxCreateFolders {
		return CreateFolderResult{}, fmt.Errorf("paths exceeds maximum of %d", MaxCreateFolders)
	}

	seen := map[string]struct{}{}
	type target struct {
		abs string
		rel string
	}
	targets := make([]target, 0, len(rawPaths))
	for _, raw := range rawPaths {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || trimmed == "." || trimmed == "/" {
			return CreateFolderResult{}, errors.New("folder path must be a non-empty vault-relative path")
		}
		abs, normRel, err := v.guard.ResolveFolder(trimmed)
		if err != nil {
			return CreateFolderResult{}, err
		}
		if normRel == "" {
			return CreateFolderResult{}, errors.New("folder path must not be vault root")
		}
		if _, dup := seen[normRel]; dup {
			continue
		}
		seen[normRel] = struct{}{}
		targets = append(targets, target{abs: abs, rel: normRel})
	}

	res := CreateFolderResult{Created: []string{}}
	for _, t := range targets {
		if info, err := os.Stat(t.abs); err == nil {
			if !info.IsDir() {
				return CreateFolderResult{}, fmt.Errorf("path exists and is not a directory: %s", t.rel)
			}
			res.AlreadyExisted = append(res.AlreadyExisted, t.rel)
			continue
		}
		if err := os.MkdirAll(t.abs, 0o755); err != nil {
			return CreateFolderResult{}, fmt.Errorf("create folder %s: %w", t.rel, err)
		}
		res.Created = append(res.Created, t.rel)
	}
	sort.Strings(res.Created)
	sort.Strings(res.AlreadyExisted)
	return res, nil
}
