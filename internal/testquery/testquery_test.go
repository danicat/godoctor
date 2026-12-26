package testquery

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danicat/godoctor/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mockRunner struct {
	outputs   map[string]string
	errors    map[string]error
	lookPaths map[string]string
	calls     []string
}

func (m *mockRunner) Run(_ context.Context, _, name string, args ...string) error {
	cmd := name + " " + strings.Join(args, " ")
	m.calls = append(m.calls, cmd)
	for k, v := range m.errors {
		if strings.Contains(cmd, k) {
			return v
		}
	}
	return nil
}

func (m *mockRunner) RunWithOutput(_ context.Context, _, name string, args ...string) (string, error) {
	cmd := name + " " + strings.Join(args, " ")
	m.calls = append(m.calls, cmd)
	output := ""
	for k, v := range m.outputs {
		if strings.Contains(cmd, k) {
			output = v
		}
	}
	var err error
	for k, v := range m.errors {
		if strings.Contains(cmd, k) {
			err = v
		}
	}
	return output, err
}

func (m *mockRunner) LookPath(file string) (string, error) {
	if p, ok := m.lookPaths[file]; ok {
		if p == "" {
			return "", fmt.Errorf("executable not found: %s", file)
		}
		return p, nil
	}
	return "/usr/local/bin/" + file, nil
}

func TestValidateParams_RelativePathRejected(t *testing.T) {
	testCases := []struct {
		name string
		dir  string
	}{
		{"empty dir", ""},
		{"dot dir", "."},
		{"relative subpath", "./pkg"},
		{"relative plain", "pkg"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateParams(nil, Params{
				Dir:   tc.dir,
				Query: "SELECT 1",
			})
			if err == nil {
				t.Fatalf("expected error for relative dir %q", tc.dir)
			}
			if !strings.Contains(err.Error(), "dir is required and must be an absolute path") {
				t.Errorf("expected absolute path error, got: %v", err)
			}
		})
	}
}

func TestValidateParams_EmptyQuery(t *testing.T) {
	_, err := validateParams(nil, Params{
		Dir:   t.TempDir(),
		Query: "",
	})
	if err == nil {
		t.Fatal("expected error for empty query")
	}
	if !strings.Contains(err.Error(), "query cannot be empty") {
		t.Errorf("expected query cannot be empty error, got: %v", err)
	}
}

func TestValidateParams_Valid(t *testing.T) {
	ws := t.TempDir()
	absDir, err := validateParams(nil, Params{
		Dir:   ws,
		Query: "SELECT 1",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if absDir != ws {
		t.Errorf("expected %s, got %s", ws, absDir)
	}
}

func TestHandler_ValidationFailure(t *testing.T) {
	res, _, err := Handler(context.Background(), nil, Params{
		Dir:   "relative/path",
		Query: "SELECT * FROM all_tests",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error result for invalid dir")
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "dir is required and must be an absolute path") {
		t.Errorf("expected validation message, got: %s", text)
	}
}

func TestResolveDBPath(t *testing.T) {
	t.Run("defaults to .godoctor/testquery.db when root db does not exist", func(t *testing.T) {
		tmpDir := t.TempDir()
		realDir, err := filepath.EvalSymlinks(tmpDir)
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		rel, abs, err := resolveDBPath(tmpDir, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		expectedRel := filepath.Join(".godoctor", "testquery.db")
		expectedAbs := filepath.Join(realDir, ".godoctor", "testquery.db")

		if rel != expectedRel {
			t.Errorf("expected rel %q, got %q", expectedRel, rel)
		}
		if abs != expectedAbs {
			t.Errorf("expected abs %q, got %q", expectedAbs, abs)
		}
	})

	t.Run("falls back to legacy testquery.db when existing in root", func(t *testing.T) {
		tmpDir := t.TempDir()
		realDir, err := filepath.EvalSymlinks(tmpDir)
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		legacyPath := filepath.Join(tmpDir, "testquery.db")
		if err := os.WriteFile(legacyPath, []byte("fake db"), 0600); err != nil {
			t.Fatalf("failed to write fake legacy db: %v", err)
		}

		rel, abs, err := resolveDBPath(tmpDir, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rel != "testquery.db" {
			t.Errorf("expected rel 'testquery.db', got %q", rel)
		}
		wantAbs := filepath.Join(realDir, "testquery.db")
		if abs != wantAbs {
			t.Errorf("expected abs %q, got %q", wantAbs, abs)
		}
	})

	t.Run("uses custom config relative path", func(t *testing.T) {
		tmpDir := t.TempDir()
		realDir, err := filepath.EvalSymlinks(tmpDir)
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		cfg := &config.Config{
			TestQuery: config.TestQueryConfig{DatabasePath: "custom/test.db"},
		}
		rel, abs, err := resolveDBPath(tmpDir, cfg)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		wantRel := filepath.Join("custom", "test.db")
		wantAbs := filepath.Join(realDir, "custom", "test.db")
		if rel != wantRel || abs != wantAbs {
			t.Errorf("unexpected paths: rel=%q (want %q), abs=%q (want %q)", rel, wantRel, abs, wantAbs)
		}
	})

	t.Run("uses custom config absolute path inside workspace", func(t *testing.T) {
		tmpDir := t.TempDir()
		realDir, err := filepath.EvalSymlinks(tmpDir)
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		absCustom := filepath.Join(realDir, "abs", "test.db")
		cfg := &config.Config{
			TestQuery: config.TestQueryConfig{DatabasePath: absCustom},
		}
		rel, abs, err := resolveDBPath(tmpDir, cfg)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rel != absCustom || abs != absCustom {
			t.Errorf("unexpected paths: rel=%q, abs=%q", rel, abs)
		}
	})

	t.Run("rejects path traversal and outside absolute db_path", func(t *testing.T) {
		tmpDir := t.TempDir()
		outsidePath := filepath.Join(t.TempDir(), "outside.db")
		for _, bad := range []string{"../../escape.db", outsidePath, "-flag.db"} {
			cfg := &config.Config{
				TestQuery: config.TestQueryConfig{DatabasePath: bad},
			}
			if _, _, err := resolveDBPath(tmpDir, cfg); err == nil {
				t.Errorf("expected error for escaping db_path %q, got nil", bad)
			}
		}
	})
}

func TestHandler_Security_FlagInjectionPkgRejected(t *testing.T) {
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{}
	CommandRunner = mock

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:   t.TempDir(),
		Query: "SELECT 1",
		Pkg:   "-toolexec=/bin/sh",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected error result for leading-dash pkg")
	}
	if len(mock.calls) != 0 {
		t.Fatalf("expected 0 subprocess calls, got %v", mock.calls)
	}
}

func TestResolveTQCommand(t *testing.T) {
	absOptTQ := filepath.Join(t.TempDir(), "tq")
	absEvil := filepath.Join(t.TempDir(), "evil")
	tests := []struct {
		name        string
		cfg         *config.Config
		lookPaths   map[string]string
		expectedCmd string
		expectErr   bool
	}{
		{
			name:        "testquery found in PATH",
			cfg:         nil,
			lookPaths:   map[string]string{"testquery": "/usr/bin/testquery"},
			expectedCmd: "testquery",
		},
		{
			name:        "tq found in PATH",
			cfg:         nil,
			lookPaths:   map[string]string{"testquery": "", "tq": "/usr/bin/tq"},
			expectedCmd: "tq",
		},
		{
			name: "custom config command in PATH",
			cfg: &config.Config{
				SafeShell: config.SafeShellConfig{
					AllowedBinaries: []string{"custom-tq"},
				},
				Tools: config.ToolsConfig{
					TestQuery: config.ToolSpec{Command: "custom-tq"},
				},
			},
			lookPaths:   map[string]string{"custom-tq": "/usr/bin/custom-tq"},
			expectedCmd: "custom-tq",
		},
		{
			name: "custom config allowlisted absolute path",
			cfg: &config.Config{
				SafeShell: config.SafeShellConfig{
					AllowedBinaries: []string{absOptTQ},
				},
				Tools: config.ToolsConfig{
					TestQuery: config.ToolSpec{Command: absOptTQ},
				},
			},
			lookPaths:   map[string]string{absOptTQ: absOptTQ},
			expectedCmd: absOptTQ,
		},
		{
			name: "custom config disallowed absolute path is ignored",
			cfg: &config.Config{
				SafeShell: config.SafeShellConfig{
					AllowedBinaries: []string{"testquery", "tq"},
				},
				Tools: config.ToolsConfig{
					TestQuery: config.ToolSpec{Command: absEvil},
				},
			},
			lookPaths:   map[string]string{absEvil: absEvil, "testquery": "/usr/bin/testquery"},
			expectedCmd: "testquery",
		},
		{
			name:      "missing binary returns error",
			cfg:       nil,
			lookPaths: map[string]string{"testquery": "", "tq": ""},
			expectErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runner := &mockRunner{lookPaths: tc.lookPaths}
			cmd, err := resolveTQCommand(tc.cfg, runner)
			if tc.expectErr {
				if err == nil {
					t.Fatalf("expected error, got cmd %q", cmd)
				}
				if !strings.Contains(err.Error(), "testquery binary not found in PATH") {
					t.Errorf("unexpected error message: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cmd != tc.expectedCmd {
				t.Errorf("expected cmd %q, got %q", tc.expectedCmd, cmd)
			}
		})
	}
}

func TestHandler_MissingBinary(t *testing.T) {
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		lookPaths: map[string]string{
			"testquery": "",
			"tq":        "",
		},
	}
	CommandRunner = mock

	tmpDir := t.TempDir()
	res, _, err := Handler(context.Background(), nil, Params{
		Dir:   tmpDir,
		Query: "SELECT 1",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error result when binary is missing")
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "testquery binary not found in PATH") {
		t.Errorf("expected missing binary error, got: %s", text)
	}
}

func TestHandler_ExistingDB_NoRebuild(t *testing.T) {
	tmpDir := t.TempDir()
	dbFilePath := filepath.Join(tmpDir, legacyDBFile)
	if err := os.WriteFile(dbFilePath, []byte("fake db"), 0600); err != nil {
		t.Fatalf("failed to create fake db: %v", err)
	}

	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"query": "col1 | col2\nval1 | val2",
		},
		lookPaths: map[string]string{
			"testquery": "/usr/local/bin/testquery",
		},
	}
	CommandRunner = mock

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:     tmpDir,
		Query:   "SELECT * FROM all_tests",
		Rebuild: false,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success, got error result")
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "val1 | val2") {
		t.Errorf("expected query results, got: %s", text)
	}

	// Verify build was not called
	for _, call := range mock.calls {
		if strings.Contains(call, "build") {
			t.Errorf("expected build not to be called, but saw: %s", call)
		}
	}
}

func TestHandler_MissingDB_BuildsDB(t *testing.T) {
	tmpDir := t.TempDir()

	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"build": "building db...",
			"query": "query output",
		},
		lookPaths: map[string]string{
			"testquery": "/usr/local/bin/testquery",
		},
	}
	CommandRunner = mock

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:   tmpDir,
		Query: "SELECT * FROM all_tests",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success, got error result")
	}

	sawBuild := false
	sawQuery := false
	for _, call := range mock.calls {
		if strings.Contains(call, "build") {
			sawBuild = true
		}
		if strings.Contains(call, "query") {
			sawQuery = true
		}
	}
	if !sawBuild {
		t.Error("expected build command to be executed")
	}
	if !sawQuery {
		t.Error("expected query command to be executed")
	}
}

func TestHandler_Rebuild_ForcesBuild(t *testing.T) {
	tmpDir := t.TempDir()
	dbFilePath := filepath.Join(tmpDir, legacyDBFile)
	if err := os.WriteFile(dbFilePath, []byte("existing db"), 0600); err != nil {
		t.Fatalf("failed to create db: %v", err)
	}

	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"build": "rebuilding db...",
			"query": "results",
		},
		lookPaths: map[string]string{
			"testquery": "/usr/local/bin/testquery",
		},
	}
	CommandRunner = mock

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:     tmpDir,
		Query:   "SELECT * FROM all_tests",
		Rebuild: true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success, got error result")
	}

	sawBuild := false
	for _, call := range mock.calls {
		if strings.Contains(call, "build") {
			sawBuild = true
		}
	}
	if !sawBuild {
		t.Error("expected build command because Rebuild=true")
	}
}

func TestHandler_BuildDB_Error_MissingDB(t *testing.T) {
	tmpDir := t.TempDir()

	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"build": "compilation error in tests",
		},
		errors: map[string]error{
			"build": fmt.Errorf("exit status 1"),
		},
		lookPaths: map[string]string{
			"testquery": "/usr/local/bin/testquery",
		},
	}
	CommandRunner = mock

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:   tmpDir,
		Query: "SELECT * FROM all_tests",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error result when buildDB fails without db file")
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "failed to build test database") {
		t.Errorf("expected failed to build test database message, got: %s", text)
	}
	if !strings.Contains(text, "compilation error in tests") {
		t.Errorf("expected build output in error message, got: %s", text)
	}
}

func TestBuildDB(t *testing.T) {
	relExpected := filepath.Join(".godoctor", "testquery.db")
	tests := []struct {
		name        string
		tqCmd       string
		pkg         string
		expectedCmd string
	}{
		{
			name:        "testquery command",
			tqCmd:       "testquery",
			pkg:         "github.com/danicat/godoctor/...",
			expectedCmd: fmt.Sprintf("testquery build --pkg github.com/danicat/godoctor/... --output %s", relExpected),
		},
		{
			name:        "tq command with default pkg",
			tqCmd:       "tq",
			pkg:         "",
			expectedCmd: fmt.Sprintf("tq build --pkg ./... --output %s", relExpected),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			oldRunner := CommandRunner
			defer func() { CommandRunner = oldRunner }()

			mock := &mockRunner{}
			CommandRunner = mock

			tmpDir := t.TempDir()
			relDBPath, absDBPath, err := resolveDBPath(tmpDir, nil)
			if err != nil {
				t.Fatalf("resolveDBPath: %v", err)
			}
			errRes := buildDB(context.Background(), tmpDir, Params{Pkg: tc.pkg}, relDBPath, absDBPath, tc.tqCmd)
			if errRes != nil {
				t.Fatalf("unexpected error result: %v", errRes)
			}

			if len(mock.calls) == 0 || mock.calls[0] != tc.expectedCmd {
				t.Errorf("expected cmd %q, got %v", tc.expectedCmd, mock.calls)
			}
		})
	}
}

func TestBuildDB_BuildFailure_DBExists(t *testing.T) {
	tmpDir := t.TempDir()
	relDBPath := legacyDBFile
	absDBPath := filepath.Join(tmpDir, relDBPath)
	if err := os.WriteFile(absDBPath, []byte("pre-existing db"), 0600); err != nil {
		t.Fatalf("failed to create db: %v", err)
	}

	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"build": "compilation failure in test suite",
		},
		errors: map[string]error{
			"build": fmt.Errorf("exit status 1"),
		},
		lookPaths: map[string]string{
			"testquery": "/usr/bin/testquery",
		},
	}
	CommandRunner = mock

	errRes := buildDB(context.Background(), tmpDir, Params{}, relDBPath, absDBPath, "testquery")
	if errRes == nil {
		t.Fatal("expected error result when buildDB fails even if db already exists")
	}
	if !errRes.IsError {
		t.Error("expected IsError=true")
	}
	text := errRes.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "failed to rebuild test database (stale database exists)") {
		t.Errorf("expected stale database warning, got: %s", text)
	}
	if !strings.Contains(text, "compilation failure in test suite") {
		t.Errorf("expected build output in message, got: %s", text)
	}
}

func TestBuildDB_CreatesDirectory(t *testing.T) {
	tmpDir := t.TempDir()
	relDBPath := filepath.Join(".godoctor", "sub", "testquery.db")
	absDBPath := filepath.Join(tmpDir, relDBPath)

	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		lookPaths: map[string]string{
			"testquery": "/usr/bin/testquery",
		},
	}
	CommandRunner = mock

	errRes := buildDB(context.Background(), tmpDir, Params{}, relDBPath, absDBPath, "testquery")
	if errRes != nil {
		t.Fatalf("unexpected error result: %v", errRes)
	}

	dir := filepath.Dir(absDBPath)
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("expected dir %q to be created: %v", dir, err)
	}
	if !info.IsDir() {
		t.Fatalf("expected %q to be a directory", dir)
	}
}

func TestEnsureWALMode(t *testing.T) {
	t.Run("uses sqlite3 when in PATH", func(t *testing.T) {
		oldRunner := CommandRunner
		defer func() { CommandRunner = oldRunner }()

		mock := &mockRunner{
			lookPaths: map[string]string{
				"sqlite3": "/usr/bin/sqlite3",
			},
		}
		CommandRunner = mock

		ensureWALMode(context.Background(), "/workspace", ".godoctor/testquery.db", "testquery")
		expected := "sqlite3 .godoctor/testquery.db PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;"
		if len(mock.calls) == 0 || mock.calls[0] != expected {
			t.Errorf("expected WAL call %q, got %v", expected, mock.calls)
		}
	})

	t.Run("falls back to tq when sqlite3 not found", func(t *testing.T) {
		oldRunner := CommandRunner
		defer func() { CommandRunner = oldRunner }()

		mock := &mockRunner{
			lookPaths: map[string]string{
				"sqlite3":   "",
				"testquery": "",
				"tq":        "/usr/bin/tq",
			},
		}
		CommandRunner = mock

		ensureWALMode(context.Background(), "/workspace", "testquery.db", "tq")
		expected := "tq query --db testquery.db --format table PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;"
		if len(mock.calls) == 0 || mock.calls[0] != expected {
			t.Errorf("expected WAL call %q, got %v", expected, mock.calls)
		}
	})
}

func TestRunQuery(t *testing.T) {
	tests := []struct {
		name        string
		tqCmd       string
		expectedCmd string
	}{
		{
			name:        "testquery command",
			tqCmd:       "testquery",
			expectedCmd: "testquery query --db .godoctor/testquery.db --format table SELECT 1",
		},
		{
			name:        "tq command",
			tqCmd:       "tq",
			expectedCmd: "tq query --db .godoctor/testquery.db --format table SELECT 1",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			oldRunner := CommandRunner
			defer func() { CommandRunner = oldRunner }()

			mock := &mockRunner{
				outputs: map[string]string{
					"query": "query result row",
				},
			}
			CommandRunner = mock

			res, _, err := runQuery(context.Background(), "/workspace", ".godoctor/testquery.db", "/workspace/.godoctor/testquery.db", "SELECT 1", tc.tqCmd)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.IsError {
				t.Fatalf("expected success result")
			}
			if len(mock.calls) == 0 || mock.calls[0] != tc.expectedCmd {
				t.Errorf("expected cmd %q, got %q", tc.expectedCmd, mock.calls[0])
			}
		})
	}
}

func TestRunQuery_EmptyOutput(t *testing.T) {
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"query": "",
		},
		lookPaths: map[string]string{
			"testquery": "/usr/bin/testquery",
		},
	}
	CommandRunner = mock

	res, _, err := runQuery(context.Background(), "/workspace", ".godoctor/testquery.db", "/workspace/.godoctor/testquery.db", "SELECT * FROM all_tests WHERE 1=0", "testquery")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Errorf("expected non-error for empty result set")
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if text != "Query returned no results." {
		t.Errorf("expected 'Query returned no results.', got: %q", text)
	}
}

func TestRunQuery_ErrorWithEmptyOutput(t *testing.T) {
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"query": "",
		},
		errors: map[string]error{
			"query": fmt.Errorf("syntax error in SQL statement"),
		},
		lookPaths: map[string]string{
			"testquery": "/usr/bin/testquery",
		},
	}
	CommandRunner = mock

	res, _, err := runQuery(context.Background(), "/workspace", ".godoctor/testquery.db", "/workspace/.godoctor/testquery.db", "INVALID SQL", "testquery")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error result")
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "test query failed:") {
		t.Errorf("expected 'test query failed:', got: %s", text)
	}
	if !strings.Contains(text, "**HINT:** Check SQL query syntax") {
		t.Errorf("expected hint, got: %s", text)
	}
}

func TestRunQuery_ErrorWithOutput(t *testing.T) {
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"query": "col1 | col2\nwarning: partial data only",
		},
		errors: map[string]error{
			"query": fmt.Errorf("exit status 1"),
		},
		lookPaths: map[string]string{
			"testquery": "/usr/bin/testquery",
		},
	}
	CommandRunner = mock

	res, _, err := runQuery(context.Background(), "/workspace", ".godoctor/testquery.db", "/workspace/.godoctor/testquery.db", "SELECT * FROM all_tests", "testquery")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected IsError=true for query with warnings")
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "col1 | col2") || !strings.Contains(text, "warning: partial data only") {
		t.Errorf("expected partial output preserved in message, got: %s", text)
	}
	if !strings.Contains(text, "**HINT:** Available tables:") {
		t.Errorf("expected available tables hint in message, got: %s", text)
	}
}

func TestFilterNoise(t *testing.T) {
	input := `go: downloading github.com/danicat/testquery v1.0.0
table header
row 1 data
exit status 1
   exit status 2   
exit status
row 2 data with exit status 1 in output
row 3 data`

	expected := "table header\nrow 1 data\nrow 2 data with exit status 1 in output\nrow 3 data"
	got := filterNoise(input)
	if got != expected {
		t.Errorf("expected filtered noise:\n%s\ngot:\n%s", expected, got)
	}
}
