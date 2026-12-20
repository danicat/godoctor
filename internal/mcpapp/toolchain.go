package mcpapp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/danicat/godoctor/internal/config"
	"github.com/danicat/godoctor/internal/versioncheck"
	"github.com/danicat/mcp-app-kit/pathguard"
	"github.com/danicat/mcp-app-kit/worktree"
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
	WorkspaceDir          string        `json:"workspace_dir"`
	Worktree              worktree.Info `json:"worktree"`
	WorkspaceConfigExists bool          `json:"workspace_config_exists"`
	WorkspaceConfigPath   string        `json:"workspace_config_path"`
	// Layer 3: Local UI ergonomics (${PLUGIN_DATA}/preferences.json).
	Preferences     Preferences `json:"preferences"`
	PreferencesPath string      `json:"preferences_path"`
}

func primaryRepoRoot(wt worktree.Info) string {
	if wt.CommonDir != "" && filepath.Base(wt.CommonDir) == ".git" {
		return filepath.Dir(wt.CommonDir)
	}
	return wt.Root
}

// resolveWorkspaceConfig resolves and loads <workspaceDir>/.godoctor.yaml once,
// falling back to <repoRoot>/.godoctor.yaml for linked Git worktrees, and finally
// config.NewDefaultConfig() when absent.
func resolveWorkspaceConfig(workspaceDir, repoRoot string) (cfg *config.Config, exists bool, cfgPath string) {
	ws := strings.TrimSpace(workspaceDir)
	if ws != "" {
		cfgPath = filepath.Join(ws, ".godoctor.yaml")
	}
	guard, err := newPathGuard()
	if err != nil {
		return config.NewDefaultConfig(), false, cfgPath
	}

	candidates := []string{ws}
	if root := strings.TrimSpace(repoRoot); root != "" && root != ws {
		candidates = append(candidates, root)
	}
	for _, dir := range candidates {
		if dir == "" {
			continue
		}
		resolved, err := guard.ResolveRead(dir, ".godoctor.yaml")
		if err != nil {
			continue
		}
		info, statErr := os.Stat(resolved)
		if statErr != nil || info.IsDir() {
			continue
		}
		exists = true
		cfgPath = resolved
		if loaded, loadErr := config.Load(resolved); loadErr == nil && loaded != nil {
			return loaded, true, resolved
		}
		break
	}
	return config.NewDefaultConfig(), exists, cfgPath
}

func loadWorkspaceConfig(workspaceDir, repoRoot string) *config.Config {
	cfg, _, _ := resolveWorkspaceConfig(workspaceDir, repoRoot)
	return cfg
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
	return checkToolchainWithConfig(ctx, loadWorkspaceConfig(workspaceDir, repoRoot), noCache)
}

func checkToolchainWithConfig(ctx context.Context, cfg *config.Config, noCache bool) ToolchainSummary {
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
			Worktree:         worktree.Info{Kind: worktree.KindNone},
			Preferences:      prefs,
			PreferencesPath:  pPath,
		}
	}

	wt, _ := worktree.Detect(ctx, ws)
	repoRoot := ""
	if wt.Kind == worktree.KindLinked {
		repoRoot = primaryRepoRoot(wt)
	}

	cfg, wsExists, wsCfgPath := resolveWorkspaceConfig(ws, repoRoot)
	loadedFrom := "defaults"
	if cfg != nil && cfg.LoadedFrom != "" {
		loadedFrom = cfg.LoadedFrom
	}

	var tc ToolchainSummary
	if probeToolchain {
		tc = checkToolchainWithConfig(ctx, cfg, fresh)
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
// Target path is strictly confined with pathguard.ResolveWrite to prevent symlink escapes and PLUGIN_ROOT writes.
func InitWorkspaceConfig(workspaceDir string) (string, error) {
	guard, err := newPathGuard()
	if err != nil {
		return "", fmt.Errorf("init pathguard: %w", err)
	}
	wsCfgPath, err := guard.ResolveWrite(workspaceDir, ".godoctor.yaml")
	if err != nil {
		return "", fmt.Errorf("confine .godoctor.yaml: %w", err)
	}
	if _, err := os.Lstat(wsCfgPath); err == nil {
		return wsCfgPath, nil
	}
	if err := pathguard.WriteFileAtomic(wsCfgPath, []byte(config.MinimalConfigTemplate), 0o600); err != nil {
		return "", fmt.Errorf("write .godoctor.yaml: %w", err)
	}
	return wsCfgPath, nil
}
