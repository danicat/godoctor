package mcpapp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/danicat/godoctor/internal/config"
	"github.com/danicat/godoctor/internal/versioncheck"
)

// ToolchainSummary provides compact Zone 1 badge stats + full Layer 1 Settings detail.
type ToolchainSummary struct {
	OKCount      int                       `json:"ok_count"`
	TotalCount   int                       `json:"total_count"`
	MissingCount int                       `json:"missing_count"`
	Tools        []versioncheck.ToolStatus `json:"tools"`
}

// SettingsPayload follows the Cat-Verse 3-layer Settings boundary.
type SettingsPayload struct {
	// Layer 1: Read-only host & toolchain health.
	Toolchain        ToolchainSummary `json:"toolchain"`
	ConfigLoadedFrom string           `json:"config_loaded_from"`
	// Layer 2: Per-workspace .godoctor.yaml status.
	WorkspaceDir          string       `json:"workspace_dir"`
	Worktree              WorktreeInfo `json:"worktree"`
	WorkspaceConfigExists bool         `json:"workspace_config_exists"`
	WorkspaceConfigPath   string       `json:"workspace_config_path"`
	// Layer 3: Local UI ergonomics (${PLUGIN_DATA}/preferences.json).
	Preferences     Preferences `json:"preferences"`
	PreferencesPath string      `json:"preferences_path"`
}

// loadWorkspaceConfig loads <workspaceDir>/.godoctor.yaml, falling back to <repoRoot>/.godoctor.yaml
// for linked Git worktrees, and finally config.NewDefaultConfig() when absent.
func loadWorkspaceConfig(workspaceDir, repoRoot string) *config.Config {
	if ws := strings.TrimSpace(workspaceDir); ws != "" {
		if resolved, err := confinePath(ws, ".godoctor.yaml", false); err == nil {
			if cfg, loadErr := config.Load(resolved); loadErr == nil && cfg != nil {
				return cfg
			}
		}
	}
	if root := strings.TrimSpace(repoRoot); root != "" && root != strings.TrimSpace(workspaceDir) {
		if resolved, err := confinePath(root, ".godoctor.yaml", false); err == nil {
			if cfg, loadErr := config.Load(resolved); loadErr == nil && cfg != nil {
				return cfg
			}
		}
	}
	return config.NewDefaultConfig()
}

func configuredToolSpecs(cfg *config.Config) []versioncheck.ToolSpec {
	specs := versioncheck.DefaultRegistry()
	active := make([]versioncheck.ToolSpec, 0, len(specs))
	for _, spec := range specs {
		if toolCfg, found := cfg.LookupTool(spec.ID); found {
			if toolCfg.Disabled {
				continue
			}
			if toolCfg.RecommendedVersion != "" {
				spec.DefaultRecommended = toolCfg.RecommendedVersion
			}
			if toolCfg.Package != "" {
				spec.PackagePath = toolCfg.Package
			}
			if toolCfg.Command != "" {
				spec.Binaries = []string{toolCfg.Command}
			}
			if toolCfg.Timeout > 0 {
				spec.Timeout = toolCfg.Timeout
			}
		}
		active = append(active, spec)
	}
	return active
}

// CheckToolchain probes all registered GoDoctor tools using workspace .godoctor.yaml config.
func CheckToolchain(ctx context.Context, workspaceDir, repoRoot string, noCache bool) ToolchainSummary {
	cfg := loadWorkspaceConfig(workspaceDir, repoRoot)
	var statuses []versioncheck.ToolStatus
	if noCache {
		checker := versioncheck.NewChecker(versioncheck.WithNoCache(true))
		statuses, _ = checker.CheckAll(ctx, configuredToolSpecs(cfg)...)
	} else {
		statuses, _ = versioncheck.CheckAll(ctx, cfg)
	}

	okCnt, missingCnt := 0, 0
	for _, st := range statuses {
		switch st.Status {
		case versioncheck.StatusOk:
			okCnt++
		case versioncheck.StatusMissing:
			missingCnt++
		}
	}
	return ToolchainSummary{
		OKCount:      okCnt,
		TotalCount:   len(statuses),
		MissingCount: missingCnt,
		Tools:        statuses,
	}
}

// GetSettingsPayload builds the complete 3-layer Settings response.
// When workspaceDir is empty, returns Layer 1 toolchain health (when probeToolchain is true)
// and Layer 3 preferences without touching cwd.
// For linked Git worktrees, resolves <workspaceDir>/.godoctor.yaml first, then falls back to <worktree.RepoRoot>/.godoctor.yaml.
func GetSettingsPayload(ctx context.Context, workspaceDir, dataDir string, fresh, probeToolchain bool) SettingsPayload {
	pPath := prefsPath(dataDir)
	prefs := LoadPreferences(dataDir)

	ws := strings.TrimSpace(workspaceDir)
	if ws == "" {
		var tc ToolchainSummary
		if probeToolchain {
			tc = CheckToolchain(ctx, "", "", fresh)
		}
		return SettingsPayload{
			Toolchain:        tc,
			ConfigLoadedFrom: "defaults",
			Preferences:      prefs,
			PreferencesPath:  pPath,
		}
	}

	wt := DetectWorktree(ctx, ws)
	repoRoot := ""
	if wt.Kind == "linked" {
		repoRoot = wt.RepoRoot
	}

	wsCfgPath := filepath.Join(ws, ".godoctor.yaml")
	wsExists := false
	if resolved, err := confinePath(ws, ".godoctor.yaml", false); err == nil {
		wsCfgPath = resolved
		wsExists = true
	} else if repoRoot != "" {
		if repoResolved, repoErr := confinePath(repoRoot, ".godoctor.yaml", false); repoErr == nil {
			wsCfgPath = repoResolved
			wsExists = true
		}
	}

	loadedFrom := "defaults"
	if cfg := loadWorkspaceConfig(ws, repoRoot); cfg != nil && cfg.LoadedFrom != "" {
		loadedFrom = cfg.LoadedFrom
	}

	var tc ToolchainSummary
	if probeToolchain {
		tc = CheckToolchain(ctx, ws, repoRoot, fresh)
	}

	return SettingsPayload{
		Toolchain:             tc,
		ConfigLoadedFrom:      loadedFrom,
		WorkspaceDir:          ws,
		Worktree:              wt,
		WorkspaceConfigExists: wsExists,
		WorkspaceConfigPath:   wsCfgPath,
		Preferences:           prefs,
		PreferencesPath:       pPath,
	}
}

// InitWorkspaceConfig creates a minimal .godoctor.yaml if one does not already exist.
// Target path is strictly confined with confineWritePath to prevent symlink escapes and PLUGIN_ROOT writes.
func InitWorkspaceConfig(workspaceDir string) (string, error) {
	wsCfgPath, err := confineWritePath(workspaceDir, ".godoctor.yaml")
	if err != nil {
		return "", fmt.Errorf("confine .godoctor.yaml: %w", err)
	}
	if _, err := os.Lstat(wsCfgPath); err == nil {
		return wsCfgPath, nil
	}
	if err := os.WriteFile(wsCfgPath, []byte(config.MinimalConfigTemplate), 0600); err != nil {
		return "", fmt.Errorf("write .godoctor.yaml: %w", err)
	}
	return wsCfgPath, nil
}
