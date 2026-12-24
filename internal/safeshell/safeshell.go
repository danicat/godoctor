// Copyright 2025 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package safeshell provides a secure wrapper for subprocess command execution to prevent shell injection.
package safeshell

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// CommandContext creates a validated, secure exec.Cmd wrapper.
// It checks the command name for control characters and null bytes, and validates arguments against null bytes.
func CommandContext(ctx context.Context, name string, args ...string) (*exec.Cmd, error) {
	if err := ValidateCommandName(name); err != nil {
		return nil, fmt.Errorf("invalid command name: %w", err)
	}

	for _, arg := range args {
		if err := Validate(arg); err != nil {
			return nil, fmt.Errorf("invalid argument %q: %w", arg, err)
		}
	}
	// #nosec G204 -- safeshell.CommandContext is the single validated subprocess wrapper
	return exec.CommandContext(ctx, name, args...), nil
}

// ValidateCommandName checks a command executable name for control characters, newlines, and null bytes.
func ValidateCommandName(name string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("command name cannot be empty")
	}
	if strings.Contains(name, "\x00") {
		return fmt.Errorf("command name contains null byte")
	}
	for _, r := range name {
		if r < 32 || r == 127 {
			return fmt.Errorf("command name contains control character %q", r)
		}
	}
	return nil
}

// Validate checks a string argument for safety indicators (e.g. null bytes).
// Note: In direct execve subprocess execution, operators like |, &, ;, <, >, `, $
// and newlines are safe in arguments as they are passed directly without shell interpretation.
func Validate(val string) error {
	if strings.Contains(val, "\x00") {
		return fmt.Errorf("value contains null byte")
	}
	return nil
}

// ValidatePackagePattern rejects Go package patterns that could be interpreted as CLI flags
// (for example, -toolexec=...) or contain whitespace/control characters.
func ValidatePackagePattern(pattern string) error {
	if strings.TrimSpace(pattern) == "" {
		return fmt.Errorf("invalid package pattern %q: package pattern cannot be empty", pattern)
	}
	if err := Validate(pattern); err != nil {
		return fmt.Errorf("invalid package pattern %q: %w", pattern, err)
	}
	for _, r := range pattern {
		if r < 32 || r == 127 {
			return fmt.Errorf("invalid package pattern %q: contains control character %q", pattern, r)
		}
		if r == ' ' {
			return fmt.Errorf("invalid package pattern %q: contains whitespace", pattern)
		}
	}
	if strings.HasPrefix(pattern, "-") {
		return fmt.Errorf("invalid package pattern %q: package patterns must not start with '-'", pattern)
	}
	return nil
}

// ValidatePackagePatterns validates every Go package pattern in patterns.
func ValidatePackagePatterns(patterns []string) error {
	if len(patterns) == 0 {
		return fmt.Errorf("package patterns cannot be empty")
	}
	for _, p := range patterns {
		if err := ValidatePackagePattern(p); err != nil {
			return err
		}
	}
	return nil
}

// ConfinePath resolves targetPath relative to workspaceDir and ensures that neither lexical
// traversal ("..") nor symlinks allow the resolved path to escape workspaceDir.
// It returns the canonical absolute path inside the resolved workspace root.
func ConfinePath(workspaceDir, targetPath string) (string, error) {
	ws := strings.TrimSpace(workspaceDir)
	if !filepath.IsAbs(ws) {
		return "", fmt.Errorf("workspace directory %q must be an absolute path", workspaceDir)
	}
	wsClean := filepath.Clean(ws)

	target := strings.TrimSpace(targetPath)
	if target == "" {
		return "", fmt.Errorf("path cannot be empty")
	}
	if err := Validate(target); err != nil {
		return "", fmt.Errorf("invalid path %q: %w", targetPath, err)
	}
	for _, r := range target {
		if r < 32 || r == 127 {
			return "", fmt.Errorf("invalid path %q: contains control character %q", targetPath, r)
		}
	}
	if !filepath.IsAbs(target) && strings.HasPrefix(target, "-") {
		return "", fmt.Errorf("invalid path %q: relative path must not start with '-'", targetPath)
	}

	realWorkspace, err := filepath.EvalSymlinks(wsClean)
	if err != nil {
		return "", fmt.Errorf("failed to resolve workspace %q: %w", workspaceDir, err)
	}
	realWorkspace = filepath.Clean(realWorkspace)

	var candidate string
	if filepath.IsAbs(target) {
		candidate = filepath.Clean(target)
	} else {
		candidate = filepath.Clean(filepath.Join(wsClean, target))
	}

	if !isWithinDir(candidate, wsClean) && !isWithinDir(candidate, realWorkspace) {
		return "", fmt.Errorf("path %q escapes workspace root %q", targetPath, wsClean)
	}

	realTarget, err := resolvePathAllowMissing(candidate)
	if err != nil {
		return "", fmt.Errorf("failed to resolve path %q: %w", targetPath, err)
	}
	if !isWithinDir(realTarget, realWorkspace) {
		return "", fmt.Errorf("path %q escapes workspace root %q via symlink or traversal", targetPath, wsClean)
	}

	return realTarget, nil
}

func resolvePathAllowMissing(path string) (string, error) {
	curr := filepath.Clean(path)
	var missing []string
	for {
		if _, err := os.Lstat(curr); err == nil {
			resolved, evalErr := filepath.EvalSymlinks(curr)
			if evalErr != nil {
				return "", evalErr
			}
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved), nil
		}
		parent := filepath.Dir(curr)
		if parent == curr {
			return "", fmt.Errorf("no existing ancestor for %q", path)
		}
		missing = append(missing, filepath.Base(curr))
		curr = parent
	}
}

func isWithinDir(target, root string) bool {
	rel, err := filepath.Rel(root, target)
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
