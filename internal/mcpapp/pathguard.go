package mcpapp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// blockedSystemDirs are OS system directories that must never be accessed as workspaces or targets.
var blockedSystemDirs = []string{
	"/etc",
	"/private/etc",
	"/System",
	"/usr",
	"/bin",
	"/sbin",
	"/proc",
	"/dev",
	"/Library/Keychains",
}

// blockedCredSegments are path components representing credential stores or sensitive dotfiles.
var blockedCredSegments = map[string]bool{
	".ssh":             true,
	".gnupg":           true,
	".aws":             true,
	".kube":            true,
	".docker":          true,
	".azure":           true,
	".gcp":             true,
	".git-credentials": true,
	".netrc":           true,
	".npmrc":           true,
}

func hasNullByte(s string) bool {
	return strings.ContainsRune(s, 0)
}

func hasDotDotSegment(raw string) bool {
	for _, seg := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == '/' || r == '\\'
	}) {
		if seg == ".." {
			return true
		}
	}
	return false
}

func checkBlockedPath(p string) error {
	clean := filepath.Clean(p)
	lowerClean := strings.ToLower(filepath.ToSlash(clean))

	for _, sysDir := range blockedSystemDirs {
		lowerSys := strings.ToLower(filepath.ToSlash(sysDir))
		if lowerClean == lowerSys || strings.HasPrefix(lowerClean, lowerSys+"/") {
			return fmt.Errorf("path %q is inside blocked system directory %q", p, sysDir)
		}
	}

	segs := strings.FieldsFunc(filepath.ToSlash(clean), func(r rune) bool {
		return r == '/'
	})
	for i, seg := range segs {
		lseg := strings.ToLower(seg)
		if blockedCredSegments[lseg] {
			return fmt.Errorf("path %q accesses blocked credential path segment %q", p, seg)
		}
		if lseg == ".config" && i+1 < len(segs) && strings.ToLower(segs[i+1]) == "gcloud" {
			return fmt.Errorf("path %q accesses blocked credential directory \".config/gcloud\"", p)
		}
		if lseg == "library" && i+1 < len(segs) && strings.ToLower(segs[i+1]) == "keychains" {
			return fmt.Errorf("path %q accesses blocked credential directory \"Library/Keychains\"", p)
		}
	}
	return nil
}

func isWithinRoot(target, canonRoot string) bool {
	rel, err := filepath.Rel(canonRoot, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

// resolveDeepestAncestor resolves symlinks on raw or its deepest existing ancestor.
func resolveDeepestAncestor(raw string) (string, error) {
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	cur := abs
	var tail []string
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Clean(filepath.Join(parts...)), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs), nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
	}
}

// RejectPluginRootWrite blocks writes targeting GODOCTOR_PLUGIN_ROOT or PLUGIN_ROOT when set.
func RejectPluginRootWrite(targetPath string) error {
	for _, envKey := range []string{"GODOCTOR_PLUGIN_ROOT", "PLUGIN_ROOT"} {
		rawRoot := strings.TrimSpace(os.Getenv(envKey))
		if rawRoot == "" || (strings.Contains(rawRoot, "${") && strings.Contains(rawRoot, "}")) {
			continue
		}
		canonPluginRoot, err := resolveDeepestAncestor(rawRoot)
		if err != nil {
			continue
		}
		canonTarget, err := resolveDeepestAncestor(targetPath)
		if err != nil {
			canonTarget = filepath.Clean(targetPath)
		}
		if isWithinRoot(canonTarget, canonPluginRoot) {
			return fmt.Errorf("writes inside read-only plugin root (%s=%q) are prohibited", envKey, canonPluginRoot)
		}
	}
	return nil
}

// ValidateWorkspacePath strictly validates and canonicalizes a workspace directory path.
// It uses denylist-only + symlink canonicalization so workspaces anywhere on the filesystem
// (including /workspace, external volumes, and linked worktrees) work without allowlist config,
// while rejecting empty paths, null bytes, raw ".." traversal, OS/credential denylists,
// dangling symlinks, and non-directories.
func ValidateWorkspacePath(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", errors.New("workspace path is required")
	}
	if hasNullByte(raw) {
		return "", errors.New("workspace path contains null byte")
	}
	if hasDotDotSegment(raw) {
		return "", fmt.Errorf("workspace path %q must not contain \"..\" traversal segments", raw)
	}
	if err := checkBlockedPath(raw); err != nil {
		return "", err
	}

	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("resolve workspace path %q: %w", raw, err)
	}
	if err := checkBlockedPath(abs); err != nil {
		return "", err
	}

	canonical, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("workspace directory does not exist or cannot be resolved: %w", err)
	}
	canonical = filepath.Clean(canonical)

	if err := checkBlockedPath(canonical); err != nil {
		return "", err
	}

	info, err := os.Stat(canonical)
	if err != nil {
		return "", fmt.Errorf("stat workspace directory %q: %w", canonical, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("workspace path is not a directory: %s", canonical)
	}
	return canonical, nil
}

// confinePath verifies that rel resolves strictly within root without traversing "..",
// escaping via symlinks, following dangling symlinks, or hitting OS/credential denylists.
// When allowMissing is true, rel must be relative to root and non-existent leaf/intermediate
// segments are permitted after verifying symlinks on every existing ancestor via os.Lstat.
// When allowMissing is false, rel (relative or absolute) must exist within root.
func confinePath(root, rel string, allowMissing bool) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", errors.New("confinement root is required")
	}
	if hasNullByte(root) {
		return "", errors.New("confinement root contains null byte")
	}
	if hasDotDotSegment(root) {
		return "", fmt.Errorf("confinement root %q must not contain \"..\" segments", root)
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve root %q: %w", root, err)
	}
	canonRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", fmt.Errorf("resolve root symlinks %q: %w", absRoot, err)
	}
	canonRoot = filepath.Clean(canonRoot)
	rootInfo, err := os.Stat(canonRoot)
	if err != nil || !rootInfo.IsDir() {
		return "", fmt.Errorf("confinement root is not an existing directory: %s", canonRoot)
	}

	if strings.TrimSpace(rel) == "" {
		return "", errors.New("target path is required")
	}
	if hasNullByte(rel) {
		return "", errors.New("target path contains null byte")
	}
	if hasDotDotSegment(rel) {
		return "", fmt.Errorf("target path %q must not contain \"..\" traversal segments", rel)
	}
	if err := checkBlockedPath(rel); err != nil {
		return "", err
	}

	if filepath.IsAbs(rel) {
		if allowMissing {
			return "", fmt.Errorf("target path %q must be relative to workspace root", rel)
		}
		resolved, err := filepath.EvalSymlinks(rel)
		if err != nil {
			return "", fmt.Errorf("resolve path %q: %w", rel, err)
		}
		resolved = filepath.Clean(resolved)
		if err := checkBlockedPath(resolved); err != nil {
			return "", err
		}
		if !isWithinRoot(resolved, canonRoot) {
			return "", fmt.Errorf("path %q escapes root %q", rel, canonRoot)
		}
		return resolved, nil
	}

	cleaned := filepath.Clean(rel)
	if cleaned == "." {
		if err := checkBlockedPath(canonRoot); err != nil {
			return "", err
		}
		return canonRoot, nil
	}

	segs := strings.Split(filepath.ToSlash(cleaned), "/")
	cur := canonRoot
	for i, seg := range segs {
		if seg == "" || seg == "." {
			continue
		}
		next := filepath.Join(cur, seg)
		fi, lErr := os.Lstat(next)
		if lErr != nil {
			if os.IsNotExist(lErr) {
				if !allowMissing {
					return "", fmt.Errorf("resolve path %q: %w", rel, lErr)
				}
				rem := make([]string, 0, len(segs)-i+1)
				rem = append(rem, cur)
				rem = append(rem, segs[i:]...)
				cur = filepath.Clean(filepath.Join(rem...))
				break
			}
			return "", fmt.Errorf("inspect path %q: %w", next, lErr)
		}

		if fi.Mode()&os.ModeSymlink != 0 {
			resolved, rErr := filepath.EvalSymlinks(next)
			if rErr != nil {
				return "", fmt.Errorf("path %q blocked by dangling symlink at %q", rel, next)
			}
			resolved = filepath.Clean(resolved)
			if !isWithinRoot(resolved, canonRoot) {
				return "", fmt.Errorf("path %q escapes root %q via symlink at %q", rel, canonRoot, next)
			}
			if err := checkBlockedPath(resolved); err != nil {
				return "", err
			}
			cur = resolved
		} else {
			cur = next
		}
	}

	if !isWithinRoot(cur, canonRoot) {
		return "", fmt.Errorf("path %q escapes root %q", rel, canonRoot)
	}
	if err := checkBlockedPath(cur); err != nil {
		return "", err
	}
	return cur, nil
}

// confineWritePath confines a relative write target under root and blocks writes inside PLUGIN_ROOT.
func confineWritePath(root, rel string) (string, error) {
	resolved, err := confinePath(root, rel, true)
	if err != nil {
		return "", err
	}
	if err := RejectPluginRootWrite(resolved); err != nil {
		return "", err
	}
	return resolved, nil
}
