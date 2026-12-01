package vault

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	ErrOutsideVault  = errors.New("path escapes vault root")
	ErrProtectedPath = errors.New("path is in a protected directory")
	ErrIgnoredPath   = errors.New("path is excluded by .agentignore")
	ErrInvalidExt    = errors.New("unsupported file extension")
)

// protectedDirs are never readable or writable via MCP tools.
var protectedDirs = map[string]bool{
	".obsidian": true,
	".git":      true,
	".trash":    true,
}

var ignoreFileNames = [2]string{".agentignore", ".obsidianmcpignore"}

type ignoreFileStamp struct {
	exists  bool
	modTime time.Time
	size    int64
}

// Guard enforces vault root confinement, symlink escape checks, protected
// directory blocking, and .agentignore privacy rules.
type Guard struct {
	root           string
	mu             sync.RWMutex
	ignoreStamps   [2]ignoreFileStamp
	ignorePatterns []string
}

// NewGuard resolves and validates the vault root directory.
func NewGuard(vaultRoot string) (*Guard, error) {
	if strings.TrimSpace(vaultRoot) == "" {
		return nil, errors.New("vault path is required")
	}
	abs, err := filepath.Abs(vaultRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve vault path: %w", err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("resolve vault symlinks: %w", err)
	}
	info, err := os.Stat(real)
	if err != nil {
		return nil, fmt.Errorf("stat vault root: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("vault path is not a directory: %s", real)
	}
	g := &Guard{root: real}
	g.refreshIgnoreFiles()
	return g, nil
}

// Root returns the canonical absolute path of the vault root.
func (g *Guard) Root() string {
	return g.root
}

func (g *Guard) statIgnoreFiles() [2]ignoreFileStamp {
	var stamps [2]ignoreFileStamp
	for i, name := range ignoreFileNames {
		if info, err := os.Stat(filepath.Join(g.root, name)); err == nil && !info.IsDir() {
			stamps[i] = ignoreFileStamp{
				exists:  true,
				modTime: info.ModTime(),
				size:    info.Size(),
			}
		}
	}
	return stamps
}

// refreshIgnoreFiles reloads .agentignore and .obsidianmcpignore only when
// either file has been created, deleted, or modified since the last load.
func (g *Guard) refreshIgnoreFiles() []string {
	cur := g.statIgnoreFiles()

	g.mu.RLock()
	if cur == g.ignoreStamps {
		pats := g.ignorePatterns
		g.mu.RUnlock()
		return pats
	}
	g.mu.RUnlock()

	g.mu.Lock()
	defer g.mu.Unlock()
	if cur == g.ignoreStamps {
		return g.ignorePatterns
	}
	var pats []string
	for _, name := range ignoreFileNames {
		pats = append(pats, readIgnoreFile(filepath.Join(g.root, name))...)
	}
	g.ignoreStamps = cur
	g.ignorePatterns = pats
	return pats
}

func readIgnoreFile(fullPath string) []string {
	f, err := os.Open(fullPath)
	if err != nil {
		return nil
	}
	defer f.Close()
	var pats []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pats = append(pats, filepath.ToSlash(line))
	}
	return pats
}

// ResolveNote validates a vault-relative note path (appending .md if no extension
// is provided when defaultMD is true) and returns both the canonical absolute
// path and the normalized vault-relative slash path.
func (g *Guard) ResolveNote(relPath string, defaultMD bool, allowedExts []string) (absPath, normRel string, err error) {
	cleaned, err := normalizeRel(relPath)
	if err != nil {
		return "", "", err
	}
	if defaultMD && path.Ext(cleaned) == "" {
		cleaned += ".md"
	}
	if len(allowedExts) > 0 {
		ext := strings.ToLower(path.Ext(cleaned))
		ok := false
		for _, a := range allowedExts {
			if ext == a {
				ok = true
				break
			}
		}
		if !ok {
			return "", "", fmt.Errorf("%w: %s", ErrInvalidExt, ext)
		}
	}
	if g.isProtected(cleaned) {
		return "", "", fmt.Errorf("%w: %s", ErrProtectedPath, cleaned)
	}
	if g.isIgnored(cleaned) {
		return "", "", fmt.Errorf("%w: %s", ErrIgnoredPath, cleaned)
	}

	candidate := filepath.Join(g.root, filepath.FromSlash(cleaned))
	if err := g.verifyWithinRoot(candidate); err != nil {
		return "", "", err
	}
	return candidate, cleaned, nil
}

// ResolveFolder validates a vault-relative folder path (empty string means vault root).
func (g *Guard) ResolveFolder(relFolder string) (absPath, normRel string, err error) {
	if strings.TrimSpace(relFolder) == "" || relFolder == "." || relFolder == "/" {
		return g.root, "", nil
	}
	cleaned, err := normalizeRel(relFolder)
	if err != nil {
		return "", "", err
	}
	if g.isProtected(cleaned) {
		return "", "", fmt.Errorf("%w: %s", ErrProtectedPath, cleaned)
	}
	if g.isIgnored(cleaned) {
		return "", "", fmt.Errorf("%w: %s", ErrIgnoredPath, cleaned)
	}
	candidate := filepath.Join(g.root, filepath.FromSlash(cleaned))
	if err := g.verifyWithinRoot(candidate); err != nil {
		return "", "", err
	}
	return candidate, cleaned, nil
}

// IsExcluded reports whether a vault-relative slash path should be skipped
// during vault traversal.
func (g *Guard) IsExcluded(relSlash string) bool {
	if relSlash == "" || relSlash == "." {
		return false
	}
	return g.isProtected(relSlash) || g.isIgnored(relSlash)
}

func (g *Guard) isProtected(relSlash string) bool {
	for _, seg := range strings.Split(relSlash, "/") {
		if protectedDirs[seg] {
			return true
		}
	}
	return false
}

func (g *Guard) isIgnored(relSlash string) bool {
	for _, pat := range g.refreshIgnoreFiles() {
		dirOnly := strings.HasSuffix(pat, "/")
		trimmed := strings.TrimSuffix(pat, "/")
		if trimmed == "" {
			continue
		}
		if dirOnly {
			if relSlash == trimmed || strings.HasPrefix(relSlash, trimmed+"/") {
				return true
			}
			for _, seg := range strings.Split(relSlash, "/") {
				if seg == trimmed {
					return true
				}
			}
			continue
		}
		if relSlash == trimmed || strings.HasPrefix(relSlash, trimmed+"/") {
			return true
		}
		if ok, _ := path.Match(trimmed, relSlash); ok {
			return true
		}
		if ok, _ := path.Match(trimmed, path.Base(relSlash)); ok {
			return true
		}
	}
	return false
}

func normalizeRel(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("path is required")
	}
	if strings.ContainsRune(p, 0) {
		return "", errors.New("path contains null byte")
	}
	p = strings.ReplaceAll(p, "\\", "/")
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("%w: absolute paths are not allowed", ErrOutsideVault)
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("%w: %s", ErrOutsideVault, p)
	}
	return cleaned, nil
}

// verifyWithinRoot resolves symlinks for candidate (or its nearest existing
// ancestor if the file does not exist yet) and checks that it stays inside root.
func (g *Guard) verifyWithinRoot(candidate string) error {
	abs, err := filepath.Abs(candidate)
	if err != nil {
		return err
	}
	cur := abs
	var tail []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			realCur, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return fmt.Errorf("%w: %v", ErrOutsideVault, err)
			}
			resolved := realCur
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			if !isWithin(resolved, g.root) {
				return fmt.Errorf("%w: symlink resolves outside vault", ErrOutsideVault)
			}
			return nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ErrOutsideVault
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func isWithin(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
