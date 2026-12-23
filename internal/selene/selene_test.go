package selene

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/danicat/godoctor/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	pkg1Pattern = "./pkg1/..."
	pkg2Pattern = "./pkg2/..."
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

func TestHandler_RelativePathRejected(t *testing.T) {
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
			res, _, err := Handler(context.Background(), nil, Params{
				Dir: tc.dir,
			})
			if err != nil {
				t.Fatalf("unexpected handler error: %v", err)
			}
			if !res.IsError {
				t.Errorf("expected error result for dir %q", tc.dir)
			}
			text := res.Content[0].(*mcp.TextContent).Text
			if !strings.Contains(text, "dir is required and must be an absolute path") {
				t.Errorf("expected absolute path error message, got: %s", text)
			}
		})
	}
}

func TestHandler_ToolPathResolution(t *testing.T) {
	defaultDB := filepath.Join(".godoctor", "testquery.db")
	tests := []struct {
		name        string
		lookPaths   map[string]string
		wantErr     bool
		expectedErr string
		expectedCmd string
	}{
		{
			name: "selene in PATH",
			lookPaths: map[string]string{
				toolName: "/usr/bin/selene",
			},
			expectedCmd: fmt.Sprintf("selene -workers %d --db %s ./...", runtime.GOMAXPROCS(0), defaultDB),
		},
		{
			name: "selene not in PATH returns clear error",
			lookPaths: map[string]string{
				toolName: "",
			},
			wantErr:     true,
			expectedErr: `selene binary ("selene") not found in PATH`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			oldRunner := CommandRunner
			defer func() { CommandRunner = oldRunner }()

			mock := &mockRunner{
				outputs: map[string]string{
					toolName: "mutations checked",
				},
				lookPaths: tc.lookPaths,
			}
			CommandRunner = mock

			res, _, err := Handler(context.Background(), nil, Params{
				Dir: t.TempDir(),
			})
			if err != nil {
				t.Fatalf("unexpected handler error: %v", err)
			}
			if tc.wantErr {
				if !res.IsError {
					t.Fatalf("expected error result, got success")
				}
				text := res.Content[0].(*mcp.TextContent).Text
				if !strings.Contains(text, tc.expectedErr) {
					t.Errorf("expected error message to contain %q, got %q", tc.expectedErr, text)
				}
				return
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

func TestHandler_Outcomes(t *testing.T) {
	tests := []struct {
		name         string
		output       string
		runErr       error
		wantErr      bool
		wantContains []string
	}{
		{
			name:         "success with empty output",
			output:       "",
			wantErr:      false,
			wantContains: []string{"All mutations were caught by tests"},
		},
		{
			name:         "success with output",
			output:       "100% mutation score: 15/15 killed",
			wantErr:      false,
			wantContains: []string{"100% mutation score: 15/15 killed"},
		},
		{
			name:         "failure with empty output",
			output:       "",
			runErr:       fmt.Errorf("command not found"),
			wantErr:      true,
			wantContains: []string{"mutation testing failed to run: command not found"},
		},
		{
			name:         "failure with surviving mutants",
			output:       "Mutant survived: pkg/calc.go:25: replaced + with -",
			runErr:       fmt.Errorf("exit status 1"),
			wantErr:      true,
			wantContains: []string{"Mutant survived: pkg/calc.go:25: replaced + with -"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			oldRunner := CommandRunner
			defer func() { CommandRunner = oldRunner }()

			mock := &mockRunner{
				outputs: map[string]string{
					toolName: tc.output,
				},
			}
			if tc.runErr != nil {
				mock.errors = map[string]error{
					toolName: tc.runErr,
				}
			}
			CommandRunner = mock

			res, _, err := Handler(context.Background(), nil, Params{
				Dir: t.TempDir(),
			})
			if err != nil {
				t.Fatalf("unexpected handler error: %v", err)
			}
			if res.IsError != tc.wantErr {
				t.Fatalf("res.IsError = %v, want %v", res.IsError, tc.wantErr)
			}
			text := res.Content[0].(*mcp.TextContent).Text
			for _, sub := range tc.wantContains {
				if !strings.Contains(text, sub) {
					t.Errorf("expected output to contain %q, got: %s", sub, text)
				}
			}
		})
	}
}

func TestHandler_PackagesParameter(t *testing.T) {
	defaultDB := filepath.Join(".godoctor", "testquery.db")
	tests := []struct {
		name        string
		packages    string
		lookPaths   map[string]string
		expectedCmd string
	}{
		{
			name:     "custom packages with local binary",
			packages: "./pkg1/..., ./pkg2/...",
			lookPaths: map[string]string{
				toolName: "/usr/bin/selene",
			},
			expectedCmd: fmt.Sprintf("selene -workers %d --db %s ./pkg1/... ./pkg2/...", runtime.GOMAXPROCS(0), defaultDB),
		},
		{
			name:     "single custom package with local binary",
			packages: "./pkg/calc",
			lookPaths: map[string]string{
				toolName: "/usr/bin/selene",
			},
			expectedCmd: fmt.Sprintf("selene -workers %d --db %s ./pkg/calc", runtime.GOMAXPROCS(0), defaultDB),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			oldRunner := CommandRunner
			defer func() { CommandRunner = oldRunner }()

			mock := &mockRunner{
				outputs: map[string]string{
					toolName: "mutations checked",
				},
				lookPaths: tc.lookPaths,
			}
			CommandRunner = mock

			res, _, err := Handler(context.Background(), nil, Params{
				Dir:      t.TempDir(),
				Packages: tc.packages,
			})
			if err != nil {
				t.Fatalf("unexpected handler error: %v", err)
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

func TestBuildArgs(t *testing.T) {
	t.Run("default configuration uses GOMAXPROCS and testquery.db", func(t *testing.T) {
		cfg := config.NewDefaultConfig()
		args := BuildArgs(t.TempDir(), []string{"./..."}, cfg)
		expected := []string{
			"-workers", fmt.Sprintf("%d", runtime.GOMAXPROCS(0)),
			"--db", filepath.Join(".godoctor", "testquery.db"),
			"./...",
		}
		if len(args) != len(expected) {
			t.Fatalf("expected %v, got %v", expected, args)
		}
		for i := range expected {
			if args[i] != expected[i] {
				t.Errorf("arg[%d]: expected %q, got %q", i, expected[i], args[i])
			}
		}
	})

	t.Run("custom workers and db path configured", func(t *testing.T) {
		cfg := config.NewDefaultConfig()
		cfg.Tools.Selene.Workers = 4
		cfg.Tools.Selene.DbPath = "custom/test.db"
		args := BuildArgs(t.TempDir(), []string{"./pkg"}, cfg)
		expected := []string{
			"-workers", "4",
			"--db", filepath.Join("custom", "test.db"),
			"./pkg",
		}
		if strings.Join(args, " ") != strings.Join(expected, " ") {
			t.Errorf("expected %v, got %v", expected, args)
		}
	})

	t.Run("workers already present in custom args", func(t *testing.T) {
		cfg := config.NewDefaultConfig()
		cfg.Tools.Selene.Args = []string{"-workers", "2"}
		args := BuildArgs("/workspace", []string{"./..."}, cfg)
		// Should not duplicate -workers
		if strings.Count(strings.Join(args, " "), "-workers") != 1 {
			t.Errorf("expected single -workers flag, got %v", args)
		}
		if !strings.Contains(strings.Join(args, " "), "-workers 2") {
			t.Errorf("expected -workers 2, got %v", args)
		}
	})

	t.Run("disabled testquery compatibility", func(t *testing.T) {
		cfg := config.NewDefaultConfig()
		cfg.Tools.Selene.TestQueryCompat = false
		cfg.Features.TestQueryCompat = false
		args := BuildArgs("/workspace", []string{"./..."}, cfg)
		if strings.Contains(strings.Join(args, " "), "--db") {
			t.Errorf("expected no --db flag when testquery compat disabled, got %v", args)
		}
	})
}

func TestParsePackages(t *testing.T) {
	cases := []struct {
		input    string
		expected []string
	}{
		{"", []string{defaultPackages}},
		{"   ", []string{defaultPackages}},
		{pkg1Pattern, []string{pkg1Pattern}},
		{"./pkg1/...,./pkg2/...", []string{pkg1Pattern, pkg2Pattern}},
		{"./pkg1/... ./pkg2/...", []string{pkg1Pattern, pkg2Pattern}},
	}

	for _, tc := range cases {
		got := parsePackages(tc.input)
		if len(got) != len(tc.expected) {
			t.Fatalf("for %q: expected len %d, got %d (%v)", tc.input, len(tc.expected), len(got), got)
		}
		for i := range got {
			if got[i] != tc.expected[i] {
				t.Errorf("for %q at %d: expected %q, got %q", tc.input, i, tc.expected[i], got[i])
			}
		}
	}
}

func TestFilterNoise(t *testing.T) {
	input := `go: downloading github.com/danicat/selene v0.1.0
mutations generated: 12
mutations killed: 12
exit status 1
summary: all tests passed
assertion failure: expected exit status 0, got 1`

	expected := "mutations generated: 12\nmutations killed: 12\nsummary: all tests passed\n" +
		"assertion failure: expected exit status 0, got 1"
	got := filterNoise(input)
	if got != expected {
		t.Errorf("expected filtered noise:\n%s\ngot:\n%s", expected, got)
	}
}
