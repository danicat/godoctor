// Package selene implements the mutation testing tool using selene.
package selene

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/danicat/godoctor/internal/config"
	"github.com/danicat/godoctor/internal/safeshell"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	toolName            = "selene"
	defaultPackages     = "./..."
	defaultMaxWorkers   = 4
	maxAllowedWorkers   = 8
	defaultTimebox      = 3 * time.Minute
	defaultTestTimeout  = 15 * time.Second
	deadlineGracePeriod = 15 * time.Second

	flagWorkers       = "-workers"
	flagDoubleWorkers = "--workers"
	flagDB            = "-db"
	flagDoubleDB      = "--db"
	flagTimebox       = "-timebox"
	flagDoubleTimebox = "--timebox"
	flagTimeout       = "-timeout"
	flagDoubleTimeout = "--timeout"
	flagOutput        = "-output"
	flagDoubleOutput  = "--output"
	flagVerbose       = "-v"
	flagJSON          = "-json"
	flagDoubleJSON    = "--json"
)

// Register registers the tool with the server.
func Register(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{
		Name:  toolName,
		Title: "Mutation Test",
		Description: "Runs mutation testing using Selene with pre-flight disk checks, isolated temporary build caches, " +
			"capped workers, bounded timeboxes, surviving file:line:mutator reporting, and high-timeout reliability warnings.",
	}, Handler)
}

// Params defines the input parameters for the selene MCP tool.
type Params struct {
	Dir         string `json:"dir" jsonschema:"The absolute directory path to run mutation testing in. Required."`
	Packages    string `json:"packages,omitempty" jsonschema:"Packages to run mutation testing on (default: ./...)"`
	Workers     int    `json:"workers,omitempty" jsonschema:"Parallel workers (default capped at 4, max 8)"`
	Timebox     string `json:"timebox,omitempty" jsonschema:"Bounded run duration, e.g. '2m' or '45s' (default: 3m)"`
	TestTimeout string `json:"test_timeout,omitempty" jsonschema:"Per-mutant test timeout, e.g. '15s' (default: 15s)"`
	MaxSurvived int    `json:"max_survived,omitempty" jsonschema:"Max surviving entries to list (default: 50, max: 200)"`
}

// Runner defines the interface for running CLI commands.
type Runner interface {
	Run(ctx context.Context, dir, name string, args ...string) error
	RunWithOutput(ctx context.Context, dir, name string, args ...string) (string, error)
	LookPath(file string) (string, error)
}

// EnvRunner is an optional extension of Runner that accepts extra environment variables
// (used to isolate GOCACHE and TMPDIR per Selene run).
type EnvRunner interface {
	RunWithOutputEnv(ctx context.Context, dir string, extraEnv []string, name string, args ...string) (string, error)
}

type stdRunner struct{}

func (r *stdRunner) Run(ctx context.Context, dir, name string, args ...string) error {
	cmd, err := safeshell.CommandContext(ctx, name, args...)
	if err != nil {
		return err
	}
	cmd.Dir = dir
	return cmd.Run()
}

func (r *stdRunner) RunWithOutput(ctx context.Context, dir, name string, args ...string) (string, error) {
	return r.RunWithOutputEnv(ctx, dir, nil, name, args...)
}

func (r *stdRunner) RunWithOutputEnv(
	ctx context.Context,
	dir string,
	extraEnv []string,
	name string,
	args ...string,
) (string, error) {
	cmd, err := safeshell.CommandContext(ctx, name, args...)
	if err != nil {
		return "", err
	}
	cmd.Dir = dir
	if len(extraEnv) > 0 {
		cmd.Env = mergeEnv(os.Environ(), extraEnv)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r *stdRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

// CommandRunner is used to execute CLI commands.
var CommandRunner Runner = &stdRunner{}

// RunOptions controls runtime overrides passed from Handler to BuildArgsWithOptions.
type RunOptions struct {
	Workers     int
	Timebox     time.Duration
	TestTimeout time.Duration
	OutputDir   string
	Verbose     bool
}

// EffectiveWorkers resolves a safe worker count bounded by host CPU and fleet safety caps.
// Unconfigured defaults cap at defaultMaxWorkers (4); explicit values cap at maxAllowedWorkers (8).
func EffectiveWorkers(requested int, cfg *config.Config) int {
	cpuMax := max(runtime.GOMAXPROCS(0), 1)

	if requested > 0 {
		return min(requested, min(maxAllowedWorkers, cpuMax))
	}
	if cfg != nil && cfg.Tools.Selene.Workers > 0 {
		return min(cfg.Tools.Selene.Workers, min(maxAllowedWorkers, cpuMax))
	}
	return min(cpuMax, defaultMaxWorkers)
}

// BuildArgs constructs the default argument list for invoking Selene, applying safe
// worker concurrency and TestQuery SQLite DB integration.
func BuildArgs(workspaceDir string, pkgList []string, cfg *config.Config) []string {
	return BuildArgsWithOptions(workspaceDir, pkgList, cfg, RunOptions{})
}

// BuildArgsWithOptions constructs the full argument list for invoking Selene with explicit
// worker caps, bounded timebox, per-mutant timeout, isolated output directory, and verbose reporting.
func BuildArgsWithOptions(workspaceDir string, pkgList []string, cfg *config.Config, opts RunOptions) []string {
	if cfg == nil {
		cfg = config.NewDefaultConfig()
	}

	args := append([]string(nil), cfg.Tools.Selene.Args...)

	// 1. Safe worker concurrency cap.
	if !hasFlag(args, flagWorkers, flagDoubleWorkers) {
		workers := EffectiveWorkers(opts.Workers, cfg)
		args = append(args, flagWorkers, strconv.Itoa(workers))
	}

	// 2. Bounded run timebox.
	if opts.Timebox > 0 && !hasFlag(args, flagTimebox, flagDoubleTimebox) {
		args = append(args, flagTimebox, opts.Timebox.String())
	}

	// 3. Per-mutant test timeout.
	if opts.TestTimeout > 0 && !hasFlag(args, flagTimeout, flagDoubleTimeout) {
		args = append(args, flagTimeout, opts.TestTimeout.String())
	}

	// 4. Isolated mutation output directory (auto-cleaned on exit).
	if opts.OutputDir != "" && !hasFlag(args, flagOutput, flagDoubleOutput) {
		args = append(args, flagOutput, opts.OutputDir)
	}

	// 5. Verbose output for exact file:line:mutator surviving mutant reporting.
	if opts.Verbose && !hasFlag(args, flagVerbose) && !hasFlag(args, flagJSON, flagDoubleJSON) {
		args = append(args, flagVerbose)
	}

	// 6. TestQuery compatibility: pass --db <path> if enabled and confined inside workspaceDir.
	if !hasFlag(args, flagDB, flagDoubleDB) && cfg.IsSeleneTestQueryCompat() {
		if dbPath, dbErr := cfg.GetSeleneDBPath(workspaceDir); dbErr == nil {
			relRoot := workspaceDir
			if realWS, evalErr := filepath.EvalSymlinks(workspaceDir); evalErr == nil {
				relRoot = realWS
			}
			relDB, err := filepath.Rel(relRoot, dbPath)
			if err == nil && !strings.HasPrefix(relDB, "..") {
				args = append(args, flagDoubleDB, relDB)
			} else {
				args = append(args, flagDoubleDB, dbPath)
			}
		}
	}

	// 7. Target packages (terminated with -- so package patterns are never parsed as flags).
	args = append(args, "--")
	args = append(args, pkgList...)
	return args
}

// Handler handles the selene tool execution.
func Handler(ctx context.Context, _ *mcp.CallToolRequest, args Params) (*mcp.CallToolResult, any, error) {
	if strings.TrimSpace(args.Dir) == "" || !filepath.IsAbs(args.Dir) {
		return errorResult("dir is required and must be an absolute path"), nil, nil
	}
	if args.Workers < 0 {
		return errorResult("workers must be >= 0"), nil, nil
	}
	if args.MaxSurvived < 0 {
		return errorResult("max_survived must be >= 0"), nil, nil
	}

	absDir := filepath.Clean(args.Dir)
	cfg, err := config.LoadFromWorkspace(absDir)
	if err != nil || cfg == nil {
		cfg = config.NewDefaultConfig()
	}

	timebox, err := resolveDuration(args.Timebox, cfg.Tools.Selene.Timeout, defaultTimebox, "timebox")
	if err != nil {
		return errorResult(err.Error()), nil, nil
	}
	testTimeout, err := resolveDuration(args.TestTimeout, 0, defaultTestTimeout, "test_timeout")
	if err != nil {
		return errorResult(err.Error()), nil, nil
	}

	pkgs := args.Packages
	if strings.TrimSpace(pkgs) == "" {
		pkgs = defaultPackages
	}
	pkgList := parsePackages(pkgs)
	if err := safeshell.ValidatePackagePatterns(pkgList); err != nil {
		return errorResult(err.Error()), nil, nil
	}
	if cfg.IsSeleneTestQueryCompat() && !hasFlag(cfg.Tools.Selene.Args, flagDB, flagDoubleDB) {
		if _, dbErr := cfg.GetSeleneDBPath(absDir); dbErr != nil {
			return errorResult(fmt.Sprintf("invalid selene db_path: %v", dbErr)), nil, nil
		}
	}

	seleneCmd := cfg.Tools.Selene.Command
	if seleneCmd == "" {
		seleneCmd = toolName
	}
	if !cfg.IsBinaryAllowed(seleneCmd) {
		return errorResult(fmt.Sprintf("selene binary (%q) is not in allowed_binaries", seleneCmd)), nil, nil
	}
	if _, lookErr := CommandRunner.LookPath(seleneCmd); lookErr != nil {
		msg := fmt.Sprintf(
			"selene binary (%q) not found in PATH; configure tools.selene.command or install selene",
			seleneCmd,
		)
		return errorResult(msg), nil, nil
	}

	// Pre-flight free-disk check before allocating caches or spawning Selene.
	if diskErr := checkFreeDiskSpace(os.TempDir(), absDir); diskErr != nil {
		return errorResult(diskErr.Error()), nil, nil
	}

	// Isolate temporary build and mutation caches in a per-run directory cleaned unconditionally on exit.
	runTempDir, err := os.MkdirTemp("", "godoctor-selene-*")
	if err != nil {
		return errorResult(fmt.Sprintf("failed to create temporary workspace for selene: %v", err)), nil, nil
	}
	defer cleanupTempDir(runTempDir)

	mutOutDir := filepath.Join(runTempDir, "mutations")
	goCacheDir := filepath.Join(runTempDir, "gocache")
	subTmpDir := filepath.Join(runTempDir, "tmp")
	for _, d := range []string{mutOutDir, goCacheDir, subTmpDir} {
		if mkErr := os.MkdirAll(d, 0o700); mkErr != nil {
			return errorResult(fmt.Sprintf("failed to prepare selene temp directory %s: %v", d, mkErr)), nil, nil
		}
	}

	seleneArgs := BuildArgsWithOptions(absDir, pkgList, cfg, RunOptions{
		Workers:     args.Workers,
		Timebox:     timebox,
		TestTimeout: testTimeout,
		OutputDir:   mutOutDir,
		Verbose:     true,
	})

	runCtx, cancel := context.WithTimeout(ctx, timebox+deadlineGracePeriod)
	defer cancel()

	extraEnv := []string{
		"GOCACHE=" + goCacheDir,
		"TMPDIR=" + subTmpDir,
		"TEMP=" + subTmpDir,
		"TMP=" + subTmpDir,
	}

	var out string
	var runErr error
	if envRunner, ok := CommandRunner.(EnvRunner); ok {
		out, runErr = envRunner.RunWithOutputEnv(runCtx, absDir, extraEnv, seleneCmd, seleneArgs...)
	} else {
		out, runErr = CommandRunner.RunWithOutput(runCtx, absDir, seleneCmd, seleneArgs...)
	}

	hitDeadline := errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	filtered := filterNoise(out)
	report := ParseReport(filtered)

	formatted := FormatReport(report, filtered, runErr, hitDeadline, args.MaxSurvived)

	isErr := runErr != nil || hitDeadline
	return &mcp.CallToolResult{
		IsError: isErr,
		Content: []mcp.Content{
			&mcp.TextContent{Text: formatted},
		},
	}, nil, nil
}

func resolveDuration(raw string, cfgDefault, fallback time.Duration, name string) (time.Duration, error) {
	if strings.TrimSpace(raw) != "" {
		d, err := time.ParseDuration(strings.TrimSpace(raw))
		if err != nil || d <= 0 {
			return 0, fmt.Errorf("invalid %s %q: must be a positive duration (for example, '2m' or '30s')", name, raw)
		}
		return d, nil
	}
	if cfgDefault > 0 {
		return cfgDefault, nil
	}
	return fallback, nil
}

func hasFlag(args []string, flags ...string) bool {
	for _, a := range args {
		for _, f := range flags {
			if a == f || strings.HasPrefix(a, f+"=") {
				return true
			}
		}
	}
	return false
}

func mergeEnv(base, overrides []string) []string {
	overrideKeys := make(map[string]bool, len(overrides))
	for _, kv := range overrides {
		if k, _, ok := strings.Cut(kv, "="); ok {
			overrideKeys[strings.ToUpper(k)] = true
		}
	}
	merged := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		if k, _, ok := strings.Cut(kv, "="); ok && overrideKeys[strings.ToUpper(k)] {
			continue
		}
		merged = append(merged, kv)
	}
	return append(merged, overrides...)
}

func parsePackages(pkgs string) []string {
	if strings.TrimSpace(pkgs) == "" {
		return []string{defaultPackages}
	}
	normalized := strings.ReplaceAll(pkgs, ",", " ")
	fields := strings.Fields(normalized)
	if len(fields) == 0 {
		return []string{defaultPackages}
	}
	return fields
}

func filterNoise(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	var filtered []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "go: downloading ") ||
			strings.HasPrefix(trimmed, "exit status ") ||
			trimmed == "exit status" {
			continue
		}
		filtered = append(filtered, line)
	}
	return strings.TrimSpace(strings.Join(filtered, "\n"))
}

func errorResult(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{
			&mcp.TextContent{Text: msg},
		},
	}
}
