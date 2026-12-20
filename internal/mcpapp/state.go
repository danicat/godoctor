// Package mcpapp implements the GoDoctor Antigravity MCP App backend,
// serving the embedded 4-zone side-pane HTML resource and app-only RPC tools.
package mcpapp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/danicat/mcp-app-kit/pathguard"
	"github.com/danicat/mcp-app-kit/stdio"
)

// TriageItem represents a normalized diagnostic or mutant surfaced in the Gateboard/Triage view.
type TriageItem struct {
	Fingerprint string `json:"fingerprint"`
	Stage       string `json:"stage"`    // build, test, lint, modernize, deadcode, gofmt, tidy, mutant
	Severity    string `json:"severity"` // error, warn, info
	Package     string `json:"package"`
	File        string `json:"file"`
	Line        int    `json:"line"`
	Symbol      string `json:"symbol,omitempty"`
	Message     string `json:"message"`
	Dismissed   bool   `json:"dismissed"`
}

// StageSummary captures the outcome of a single Gateboard stage.
type StageSummary struct {
	Stage      string `json:"stage"`
	Status     string `json:"status"` // ok, fail, warn, skipped, idle
	DurationMs int64  `json:"duration_ms"`
	Findings   int    `json:"findings"`
	Note       string `json:"note,omitempty"`
}

// GateboardRun stores the latest structured Gateboard execution.
type GateboardRun struct {
	Timestamp  time.Time      `json:"timestamp"`
	Scope      string         `json:"scope"`
	CheckOnly  bool           `json:"check_only"`
	Packages   []string       `json:"packages"`
	DurationMs int64          `json:"duration_ms"`
	Stages     []StageSummary `json:"stages"`
	Items      []TriageItem   `json:"items"`
}

// TestFailure groups a failing test with its concise output lines.
type TestFailure struct {
	Package    string  `json:"package"`
	Test       string  `json:"test"`
	ElapsedSec float64 `json:"elapsed_sec"`
	Output     string  `json:"output"`
}

// BenchResult stores one parsed Go benchmark row and optional delta vs pinned baseline.
type BenchResult struct {
	Name          string   `json:"name"`
	Iterations    int64    `json:"iterations"`
	NsPerOp       float64  `json:"ns_per_op"`
	BytesPerOp    float64  `json:"bytes_per_op"`
	AllocsPerOp   float64  `json:"allocs_per_op"`
	DeltaNsPct    *float64 `json:"delta_ns_pct,omitempty"`
	DeltaBytesPct *float64 `json:"delta_bytes_pct,omitempty"`
	DeltaAllocPct *float64 `json:"delta_alloc_pct,omitempty"`
}

// TestRun stores the latest manual smart_test execution.
type TestRun struct {
	Timestamp  time.Time     `json:"timestamp"`
	Level      string        `json:"level"`
	Scope      string        `json:"scope"`
	Packages   []string      `json:"packages"`
	DurationMs int64         `json:"duration_ms"`
	Passed     int           `json:"passed"`
	Failed     int           `json:"failed"`
	Skipped    int           `json:"skipped"`
	Failures   []TestFailure `json:"failures,omitempty"`
	Benchmarks []BenchResult `json:"benchmarks,omitempty"`
	Mutants    []TriageItem  `json:"mutants,omitempty"`
	Note       string        `json:"note,omitempty"`
}

// LineSpan denotes an uncovered line range inside a function.
type LineSpan struct {
	StartLine int `json:"start_line"`
	EndLine   int `json:"end_line"`
	Stmts     int `json:"stmts"`
}

// FnCoverage captures function-level statement coverage parsed from coverage.out.
type FnCoverage struct {
	Package        string     `json:"package"`
	File           string     `json:"file"`
	Func           string     `json:"func"`
	StartLine      int        `json:"start_line"`
	EndLine        int        `json:"end_line"`
	Stmts          int        `json:"stmts"`
	Covered        int        `json:"covered"`
	CoveragePct    float64    `json:"coverage_pct"`
	UncoveredSpans []LineSpan `json:"uncovered_spans,omitempty"`
	MutantsAlive   int        `json:"mutants_alive,omitempty"`
	Dead           bool       `json:"dead,omitempty"`
}

// UIState is persisted per workspace at <workspace>/.godoctor/ui-state.json.
type UIState struct {
	Version       int                    `json:"version"`
	UpdatedAt     time.Time              `json:"updated_at"`
	LastBuild     *GateboardRun          `json:"last_build,omitempty"`
	LastTest      *TestRun               `json:"last_test,omitempty"`
	Coverage      []FnCoverage           `json:"coverage,omitempty"`
	BenchBaseline map[string]BenchResult `json:"bench_baseline,omitempty"`
	Dismissed     map[string]bool        `json:"dismissed,omitempty"`
}

// Preferences are persisted per plugin install at <dataDir>/preferences.json.
type Preferences struct {
	DefaultTestLevel string `json:"default_test_level"` // fast | basic | benchmark | complete
	DefaultScope     string `json:"default_scope"`      // dirty | all
	CheckOnlyBuild   bool   `json:"check_only_build"`
	CompactCards     bool   `json:"compact_cards"`
}

var (
	wsLocksMu   sync.Mutex
	wsRunLocks  = map[string]*sync.Mutex{}
	wsStateLock = map[string]*sync.Mutex{}
)

func workspaceRunLock(workspaceDir string) *sync.Mutex {
	wsLocksMu.Lock()
	defer wsLocksMu.Unlock()
	mu, ok := wsRunLocks[workspaceDir]
	if !ok {
		mu = &sync.Mutex{}
		wsRunLocks[workspaceDir] = mu
	}
	return mu
}

func workspaceStateLock(workspaceDir string) *sync.Mutex {
	wsLocksMu.Lock()
	defer wsLocksMu.Unlock()
	mu, ok := wsStateLock[workspaceDir]
	if !ok {
		mu = &sync.Mutex{}
		wsStateLock[workspaceDir] = mu
	}
	return mu
}

// mutateUIState serializes read-modify-write updates to <workspace>/.godoctor/ui-state.json.
func mutateUIState(workspaceDir string, fn func(st *UIState) error) (*UIState, error) {
	mu := workspaceStateLock(workspaceDir)
	mu.Lock()
	defer mu.Unlock()

	st, err := LoadUIState(workspaceDir)
	if err != nil {
		return nil, err
	}
	if err := fn(st); err != nil {
		return nil, err
	}
	if err := SaveUIState(workspaceDir, st); err != nil {
		return nil, err
	}
	return st, nil
}

// DefaultPreferences returns safe initial UI ergonomics.
func DefaultPreferences() Preferences {
	return Preferences{
		DefaultTestLevel: "basic",
		DefaultScope:     "dirty",
		CheckOnlyBuild:   true,
		CompactCards:     false,
	}
}

// MakeFingerprint builds a stable short hash for a triage finding.
func MakeFingerprint(stage, file string, line int, symbol, message string) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s|%s|%d|%s|%s", stage, file, line, symbol, strings.TrimSpace(message))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

const uiStateRelPath = ".godoctor/ui-state.json"

var (
	guardCacheMu    sync.Mutex
	guardCacheKey   string
	guardCacheValue *pathguard.Guard
)

// ResolveDataDir resolves the writable plugin data directory from an explicit flag
// or PLUGIN_DATA, ignoring unexpanded host placeholders like "${PLUGIN_DATA}".
func ResolveDataDir(flagValue string) string {
	cleanFlag := strings.TrimSpace(flagValue)
	if stdio.IsUnexpandedPlaceholder(cleanFlag) {
		cleanFlag = ""
	}
	cleanPluginData := strings.TrimSpace(os.Getenv("PLUGIN_DATA"))
	if stdio.IsUnexpandedPlaceholder(cleanPluginData) {
		cleanPluginData = ""
	}
	if dir, err := stdio.ResolveDataDir(cleanFlag, cleanPluginData); err == nil && dir != "" {
		return dir
	}
	return ""
}

func newPathGuard() (*pathguard.Guard, error) {
	rawPluginRoot := strings.TrimSpace(os.Getenv("PLUGIN_ROOT"))
	unexpanded := stdio.IsUnexpandedPlaceholder(rawPluginRoot)
	pluginRoot := rawPluginRoot
	if unexpanded {
		pluginRoot = ""
	}

	key := pluginRoot + "\x00" + os.Getenv("HOME") + "\x00" + os.Getenv("USERPROFILE")
	guardCacheMu.Lock()
	defer guardCacheMu.Unlock()
	if guardCacheValue != nil && guardCacheKey == key {
		return guardCacheValue, nil
	}

	// Prevent pathguard.New from re-reading an unexpanded "${PLUGIN_ROOT}" placeholder.
	if unexpanded {
		orig, hadOrig := os.LookupEnv("PLUGIN_ROOT")
		_ = os.Unsetenv("PLUGIN_ROOT")
		defer func() {
			if hadOrig {
				_ = os.Setenv("PLUGIN_ROOT", orig)
			}
		}()
	}

	guard, err := pathguard.New(pathguard.Config{
		PluginRoot: pluginRoot,
	})
	if err != nil {
		return nil, err
	}
	guardCacheKey = key
	guardCacheValue = guard
	return guard, nil
}

// LoadUIState reads <workspace>/.godoctor/ui-state.json or returns an empty initialized UIState.
// Symlink escapes and dangling symlinks under .godoctor are rejected rather than ignored.
func LoadUIState(workspaceDir string) (*UIState, error) {
	guard, err := newPathGuard()
	if err != nil {
		return nil, fmt.Errorf("init pathguard: %w", err)
	}
	p, err := guard.ResolveRead(workspaceDir, uiStateRelPath)
	if err != nil {
		return nil, fmt.Errorf("confine ui-state.json: %w", err)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return &UIState{
				Version:       1,
				BenchBaseline: map[string]BenchResult{},
				Dismissed:     map[string]bool{},
			}, nil
		}
		return nil, fmt.Errorf("read ui-state.json: %w", err)
	}
	var st UIState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("parse ui-state.json: %w", err)
	}
	if st.BenchBaseline == nil {
		st.BenchBaseline = map[string]BenchResult{}
	}
	if st.Dismissed == nil {
		st.Dismissed = map[string]bool{}
	}
	return &st, nil
}

// SaveUIState atomically writes <workspace>/.godoctor/ui-state.json after strict path confinement.
func SaveUIState(workspaceDir string, st *UIState) error {
	guard, err := newPathGuard()
	if err != nil {
		return fmt.Errorf("init pathguard: %w", err)
	}
	p, err := guard.ResolveWrite(workspaceDir, uiStateRelPath)
	if err != nil {
		return fmt.Errorf("confine ui-state.json for write: %w", err)
	}
	st.Version = 1
	st.UpdatedAt = time.Now().UTC()
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return pathguard.WriteFileAtomic(p, data, 0o600)
}

func prefsPath(dataDir string) string {
	if dir := ResolveDataDir(dataDir); dir != "" {
		return filepath.Join(dir, "preferences.json")
	}
	cfgDir, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(cfgDir) == "" {
		return ""
	}
	return filepath.Join(cfgDir, "godoctor", "preferences.json")
}

// LoadPreferences reads Layer 3 UI preferences from <dataDir>/preferences.json.
func LoadPreferences(dataDir string) Preferences {
	p := prefsPath(dataDir)
	if p == "" {
		return DefaultPreferences()
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return DefaultPreferences()
	}
	prefs := DefaultPreferences()
	if err := json.Unmarshal(data, &prefs); err != nil {
		return DefaultPreferences()
	}
	if prefs.DefaultTestLevel == "" {
		prefs.DefaultTestLevel = "basic"
	}
	if prefs.DefaultScope == "" {
		prefs.DefaultScope = "dirty"
	}
	return prefs
}

// SavePreferences atomically writes Layer 3 UI preferences.
func SavePreferences(dataDir string, prefs Preferences) error {
	p := prefsPath(dataDir)
	if p == "" {
		return fmt.Errorf("cannot resolve preferences path")
	}
	guard, err := newPathGuard()
	if err != nil {
		return fmt.Errorf("init pathguard: %w", err)
	}
	if err := guard.AssertNotPluginRoot(p); err != nil {
		return err
	}
	data, err := json.MarshalIndent(prefs, "", "  ")
	if err != nil {
		return err
	}
	return pathguard.WriteFileAtomic(p, data, 0o600)
}

// HasGoMod reports whether dir contains a go.mod or go.work file.
func HasGoMod(dir string) bool {
	if dir == "" {
		return false
	}
	for _, name := range []string{"go.mod", "go.work"} {
		if info, err := os.Stat(filepath.Join(dir, name)); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

// ResolveWorkspaceDir strictly validates and canonicalizes an explicit workspace directory.
// Empty paths are rejected (zero cwd or "." fallback).
func ResolveWorkspaceDir(dir string) (string, error) {
	guard, err := newPathGuard()
	if err != nil {
		return "", err
	}
	return guard.ResolveRoot(strings.TrimSpace(dir))
}

// parseDirtyGoFiles extracts non-deleted dirty .go relative paths from `git status --porcelain`.
func parseDirtyGoFiles(porcelain []byte) []string {
	if len(bytes.TrimSpace(porcelain)) == 0 {
		return nil
	}
	fileSet := map[string]bool{}
	for _, rawLine := range strings.Split(strings.ReplaceAll(string(porcelain), "\r\n", "\n"), "\n") {
		if len(rawLine) < 4 {
			continue
		}
		x, y := rawLine[0], rawLine[1]
		if x == 'D' || y == 'D' {
			continue
		}
		rel := strings.TrimSpace(rawLine[3:])
		if idx := strings.Index(rel, " -> "); idx >= 0 {
			rel = strings.TrimSpace(rel[idx+4:])
		}
		rel = strings.Trim(rel, `"`)
		if !strings.HasSuffix(rel, ".go") {
			continue
		}
		fileSet[filepath.ToSlash(rel)] = true
	}
	files := make([]string, 0, len(fileSet))
	for f := range fileSet {
		files = append(files, f)
	}
	sort.Strings(files)
	return files
}

// DetectDirtyGoFiles returns existing dirty .go file paths relative to workspaceDir.
func DetectDirtyGoFiles(ctx context.Context, workspaceDir string) []string {
	stdout, _, code := runSplit(ctx, workspaceDir, "git", "status", "--porcelain")
	if code != 0 || len(bytes.TrimSpace(stdout)) == 0 {
		return nil
	}
	candidates := parseDirtyGoFiles(stdout)
	existing := make([]string, 0, len(candidates))
	for _, rel := range candidates {
		if info, err := os.Stat(filepath.Join(workspaceDir, filepath.FromSlash(rel))); err == nil && !info.IsDir() {
			existing = append(existing, rel)
		}
	}
	return existing
}

// DetectDirtyPackages returns Go package paths (e.g. "./internal/server") with uncommitted git changes.
func DetectDirtyPackages(ctx context.Context, workspaceDir string) []string {
	stdout, _, code := runSplit(ctx, workspaceDir, "git", "status", "--porcelain")
	if code != 0 || len(bytes.TrimSpace(stdout)) == 0 {
		return nil
	}
	pkgSet := map[string]bool{}
	for _, rawLine := range strings.Split(string(stdout), "\n") {
		if len(rawLine) < 4 {
			continue
		}
		rel := strings.TrimSpace(rawLine[3:])
		if idx := strings.Index(rel, " -> "); idx >= 0 {
			rel = strings.TrimSpace(rel[idx+4:])
		}
		rel = strings.Trim(rel, `"`)
		if !strings.HasSuffix(rel, ".go") {
			continue
		}
		dir := filepath.Dir(rel)
		if dir == "." || dir == "" {
			pkgSet["."] = true
		} else {
			pkgSet["./"+filepath.ToSlash(dir)] = true
		}
	}
	pkgs := make([]string, 0, len(pkgSet))
	for p := range pkgSet {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)
	return pkgs
}

// ResolveScopePackages maps "dirty" or "all" to concrete Go package arguments.
func ResolveScopePackages(ctx context.Context, workspaceDir, scope string) (string, []string) {
	if scope == "dirty" {
		dirty := DetectDirtyPackages(ctx, workspaceDir)
		if len(dirty) > 0 {
			return "dirty", dirty
		}
	}
	return "all", []string{"./..."}
}

// runSplit executes a command with strictly separated stdout and stderr buffers.
func runSplit(ctx context.Context, dir, name string, args ...string) (stdout, stderr []byte, exitCode int) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
			errBuf.WriteString(err.Error())
		}
	}
	return outBuf.Bytes(), errBuf.Bytes(), exitCode
}
