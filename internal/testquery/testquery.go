// Package testquery implements the test query tool using tq.
package testquery

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/danicat/godoctor/internal/config"
	"github.com/danicat/godoctor/internal/safeshell"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Register registers the tool with the server.
func Register(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{
		Name:  "test_query",
		Title: "Test Query",
		Description: "Queries Go test results and coverage data using SQL via testquery (tq). " +
			"Uses a persistent SQLite database (.godoctor/testquery.db or testquery.db) to avoid " +
			"re-running tests on every query. Set rebuild=true after code changes to refresh the " +
			"database. Available tables: all_tests, all_coverage, test_coverage, all_code, metadata.",
	}, Handler)
}

// Params defines the input parameters.
type Params struct {
	Dir     string `json:"dir" jsonschema:"The absolute directory path to analyze. Required."`
	Query   string `json:"query" jsonschema:"SQL query to run against test results (e.g. SELECT * FROM all_tests)"`
	Pkg     string `json:"pkg,omitempty" jsonschema:"Go package pattern to analyze (default: ./...)"`
	Rebuild bool   `json:"rebuild,omitempty" jsonschema:"Force rebuild of test database before querying."`
}

// Runner defines the interface for running commands.
type Runner interface {
	Run(ctx context.Context, dir, name string, args ...string) error
	RunWithOutput(ctx context.Context, dir, name string, args ...string) (string, error)
	LookPath(file string) (string, error)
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
	cmd, err := safeshell.CommandContext(ctx, name, args...)
	if err != nil {
		return "", err
	}
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r *stdRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

// CommandRunner is used to execute CLI commands.
var CommandRunner Runner = &stdRunner{}

const (
	cmdTestQuery = "testquery"
	cmdTQ        = "tq"
	cmdSQLite3   = "sqlite3"
	dbFile       = "testquery.db"
	legacyDBFile = "testquery.db"
	defaultDBDir = ".godoctor"
	flagOutput   = "--output"
	flagDB       = "--db"
	flagPkg      = "--pkg"
	flagFormat   = "--format"
	flagTable    = "table"
	cmdBuild     = "build"
	cmdQuery     = "query"
	pragmaWAL    = "PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;"
)

// Handler handles the test_query tool execution.
func Handler(ctx context.Context, req *mcp.CallToolRequest, args Params) (*mcp.CallToolResult, any, error) {
	absDir, err := validateParams(req, args)
	if err != nil {
		return errorResult(err.Error()), nil, nil
	}

	cfg, _ := config.LoadFromWorkspace(absDir)
	if cfg == nil {
		cfg = config.NewDefaultConfig()
	}

	tqCmd, err := resolveTQCommand(cfg, CommandRunner)
	if err != nil {
		return errorResult(err.Error()), nil, nil
	}

	relDBPath, absDBPath, err := resolveDBPath(absDir, cfg)
	if err != nil {
		return errorResult(fmt.Sprintf("invalid database path: %v", err)), nil, nil
	}

	if args.Rebuild || !fileExists(absDBPath) {
		if errRes := buildDB(ctx, absDir, args, relDBPath, absDBPath, tqCmd); errRes != nil {
			return errRes, nil, nil
		}
	}

	return runQuery(ctx, absDir, relDBPath, absDBPath, args.Query, tqCmd)
}

func validateParams(_ *mcp.CallToolRequest, args Params) (string, error) {
	if strings.TrimSpace(args.Query) == "" {
		return "", fmt.Errorf("query cannot be empty")
	}

	if strings.TrimSpace(args.Dir) == "" || !filepath.IsAbs(args.Dir) {
		return "", fmt.Errorf("dir is required and must be an absolute path")
	}

	if strings.TrimSpace(args.Pkg) != "" {
		if err := safeshell.ValidatePackagePattern(args.Pkg); err != nil {
			return "", err
		}
	}

	return filepath.Clean(args.Dir), nil
}

func resolveDBPath(absDir string, cfg *config.Config) (string, string, error) {
	preferredRel := filepath.Join(defaultDBDir, dbFile)
	preferredAbs := filepath.Join(absDir, preferredRel)

	candidate := ""
	if cfg != nil && cfg.TestQuery.DatabasePath != "" &&
		cfg.TestQuery.DatabasePath != config.DefaultTestQueryDB &&
		cfg.TestQuery.DatabasePath != preferredRel {
		candidate = cfg.TestQuery.DatabasePath
	} else if cfg != nil && cfg.Tools.TestQuery.DbPath != "" &&
		cfg.Tools.TestQuery.DbPath != config.DefaultTestQueryDB &&
		cfg.Tools.TestQuery.DbPath != preferredRel {
		candidate = cfg.Tools.TestQuery.DbPath
	}

	if candidate != "" {
		confinedAbs, err := safeshell.ConfinePath(absDir, candidate)
		if err != nil {
			return "", "", err
		}
		if filepath.IsAbs(candidate) {
			return confinedAbs, confinedAbs, nil
		}
		return filepath.Clean(candidate), confinedAbs, nil
	}

	selectedRel := preferredRel
	if !fileExists(preferredAbs) {
		legacyPath := filepath.Join(absDir, legacyDBFile)
		if fileExists(legacyPath) {
			selectedRel = legacyDBFile
		}
	}

	confinedAbs, err := safeshell.ConfinePath(absDir, selectedRel)
	if err != nil {
		return "", "", err
	}
	return selectedRel, confinedAbs, nil
}

func resolveTQCommand(cfg *config.Config, runner Runner) (string, error) {
	if cfg != nil && cfg.Tools.TestQuery.Command != "" {
		cmd := cfg.Tools.TestQuery.Command
		if filepath.IsAbs(cmd) {
			return cmd, nil
		}
		if _, err := runner.LookPath(cmd); err == nil {
			return cmd, nil
		}
	}
	if _, err := runner.LookPath(cmdTestQuery); err == nil {
		return cmdTestQuery, nil
	}
	if _, err := runner.LookPath(cmdTQ); err == nil {
		return cmdTQ, nil
	}
	return "", fmt.Errorf("testquery binary not found in PATH; configure tools.testquery.command or install testquery")
}

func ensureWALMode(ctx context.Context, absDir, relDBPath, tqCmd string) {
	if _, err := CommandRunner.LookPath(cmdSQLite3); err == nil {
		_ = CommandRunner.Run(ctx, absDir, cmdSQLite3, relDBPath, pragmaWAL)
		return
	}
	tqArgs := []string{cmdQuery, flagDB, relDBPath, flagFormat, flagTable, pragmaWAL}
	_ = CommandRunner.Run(ctx, absDir, tqCmd, tqArgs...)
}

func buildDB(ctx context.Context, absDir string, args Params, relDBPath, absDBPath, tqCmd string) *mcp.CallToolResult {
	if err := os.MkdirAll(filepath.Dir(absDBPath), 0750); err != nil {
		return errorResult(fmt.Sprintf("failed to create database directory: %v", err))
	}

	hadExistingDB := fileExists(absDBPath)
	_ = os.Remove(absDBPath)
	_ = os.Remove(absDBPath + "-wal")
	_ = os.Remove(absDBPath + "-shm")

	pkg := args.Pkg
	if pkg == "" {
		pkg = "./..."
	}

	tqArgs := []string{cmdBuild, flagPkg, pkg, flagOutput, relDBPath}
	out, buildErr := CommandRunner.RunWithOutput(ctx, absDir, tqCmd, tqArgs...)
	buildOutput := filterNoise(out)

	if buildErr != nil {
		hint := "**HINT:** Ensure Go tests compile cleanly. " +
			"Run `smart_build` or `smart_test` first to identify any compilation or syntax errors."
		if hadExistingDB {
			msg := fmt.Sprintf("failed to rebuild test database (stale database exists): %v\n%s\n\n%s",
				buildErr, buildOutput, hint)
			return errorResult(msg)
		}
		return errorResult(fmt.Sprintf("failed to build test database: %v\n%s\n\n%s", buildErr, buildOutput, hint))
	}

	ensureWALMode(ctx, absDir, relDBPath, tqCmd)
	return nil
}

func runQuery(
	ctx context.Context,
	absDir, relDBPath, absDBPath, query, tqCmd string,
) (*mcp.CallToolResult, any, error) {
	if fileExists(absDBPath) {
		ensureWALMode(ctx, absDir, relDBPath, tqCmd)
	}

	tqArgs := []string{cmdQuery, flagDB, relDBPath, flagFormat, flagTable, query}
	out, runErr := CommandRunner.RunWithOutput(ctx, absDir, tqCmd, tqArgs...)
	output := filterNoise(out)

	if runErr != nil && output == "" {
		hint := "**HINT:** Check SQL query syntax and available tables:\n" +
			"- `all_tests` (time, action, package, test, elapsed, output)\n" +
			"- `all_coverage` (package, file, start_line, start_col, end_line, end_col, " +
			"stmt_num, count, function_name)\n" +
			"- `test_coverage` (test_name, package, file, start_line, start_col, end_line, " +
			"end_col, stmt_num, count, function_name)\n" +
			"- `all_code` (package, file, line_number, content)\n" +
			"- `metadata` (key, value)"
		msg := fmt.Sprintf("test query failed: %v\n\n%s", runErr, hint)
		return errorResult(msg), nil, nil
	}

	if runErr != nil {
		hint := "**HINT:** Available tables: `all_tests`, `all_coverage`, `test_coverage`, `all_code`, `metadata`."
		msg := fmt.Sprintf("⚠️ Query completed with warnings:\n%v\n%s\n\n%s", runErr, output, hint)
		return &mcp.CallToolResult{
			IsError: true,
			Content: []mcp.Content{
				&mcp.TextContent{Text: msg},
			},
		}, nil, nil
	}

	if output == "" {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "Query returned no results."},
			},
		}, nil, nil
	}

	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: output},
		},
	}, nil, nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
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
