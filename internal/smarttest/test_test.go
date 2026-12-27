package smarttest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danicat/godoctor/internal/config"
	"github.com/danicat/godoctor/internal/selene"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mockRunner struct {
	outputs   map[string]string
	errors    map[string]error
	lookPaths map[string]string
	calls     []string
	onRun     func(ctx context.Context, dir string, extraEnv []string, name string, args ...string) (string, error)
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

func (m *mockRunner) RunWithOutput(ctx context.Context, dir, name string, args ...string) (string, error) {
	return m.RunWithOutputEnv(ctx, dir, nil, name, args...)
}

func (m *mockRunner) RunWithOutputEnv(
	ctx context.Context,
	dir string,
	extraEnv []string,
	name string,
	args ...string,
) (string, error) {
	cmd := name + " " + strings.Join(args, " ")
	m.calls = append(m.calls, cmd)
	if m.onRun != nil {
		if out, err := m.onRun(ctx, dir, extraEnv, name, args...); out != "" || err != nil {
			return out, err
		}
	}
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

func withStubSeleneDiskSpace(t *testing.T, availBytes uint64, err error) {
	t.Helper()
	oldFn := selene.FreeDiskBytesFunc
	selene.FreeDiskBytesFunc = func(_ string) (uint64, error) {
		return availBytes, err
	}
	t.Cleanup(func() { selene.FreeDiskBytesFunc = oldFn })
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

func TestSmartTest_RelativePathRejected(t *testing.T) {
	testCases := []struct {
		name string
		dir  string
	}{
		{"empty dir", ""},
		{"current dir dot", "."},
		{"relative subpath", "./subpkg"},
		{"relative plain", "subpkg"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			res, _, err := Handler(context.Background(), nil, Params{
				Dir:   tc.dir,
				Level: "fast",
			})
			if err != nil {
				t.Fatalf("unexpected handler error: %v", err)
			}
			if !res.IsError {
				t.Errorf("expected error for non-absolute dir %q", tc.dir)
			}
			text := res.Content[0].(*mcp.TextContent).Text
			if !strings.Contains(text, "dir is required and must be an absolute path") {
				t.Errorf("expected absolute path error message, got:\n%s", text)
			}
		})
	}
}

func TestSmartTest_FastLevel(t *testing.T) {
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"go test -v": "=== RUN   TestSample\n--- PASS: TestSample (0.00s)\n" +
				"PASS\nok  \tgithub.com/danicat/godoctor/pkg\t0.010s",
		},
	}
	CommandRunner = mock

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:      t.TempDir(),
		Packages: "./...",
		Level:    "fast",
		Run:      "TestSample",
	})

	if err != nil {
		t.Fatalf("unexpected handler error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success result, got error")
	}

	if len(mock.calls) != 1 {
		t.Fatalf("expected 1 command call in fast mode, got %d: %v", len(mock.calls), mock.calls)
	}
	call := mock.calls[0]
	if !strings.Contains(call, "-run=TestSample") {
		t.Errorf("expected -run=TestSample in command invocation, got: %s", call)
	}
	if strings.Contains(call, "-coverprofile") {
		t.Errorf("did not expect -coverprofile in fast mode, got: %s", call)
	}
}

func TestSmartTest_FastLevel_Failure(t *testing.T) {
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"go test -v": "=== RUN   TestFail\n--- FAIL: TestFail (0.00s)\n" +
				"    fail_test.go:10: assertion failed\nFAIL\nFAIL\tgithub.com/danicat/godoctor/pkg\t0.010s",
		},
		errors: map[string]error{
			"go test -v": fmt.Errorf("exit status 1"),
		},
	}
	CommandRunner = mock

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:   t.TempDir(),
		Level: "fast",
	})

	if err != nil {
		t.Fatalf("unexpected handler error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected error result on test failure")
	}

	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "❌ **Tests Failed**") {
		t.Errorf("expected Tests Failed header, got:\n%s", text)
	}
	if !strings.Contains(text, "--- FAIL: TestFail") {
		t.Errorf("expected failure output details, got:\n%s", text)
	}
}

func TestSmartTest_BasicLevel_Success(t *testing.T) {
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"go test -v -coverprofile": "=== RUN   TestOK\n--- PASS: TestOK (0.00s)\n" +
				"PASS\nok  \tgithub.com/danicat/godoctor/pkg\t0.010s\tcoverage: 85.0% of statements",
			"go tool cover -func": "github.com/danicat/godoctor/pkg/file.go:10: Func 85.0%\ntotal:\t(statements)\t85.0%",
			"build":               "built testquery db",
		},
	}
	CommandRunner = mock

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:   t.TempDir(),
		Level: "basic",
	})

	if err != nil {
		t.Fatalf("unexpected handler error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success result")
	}

	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "🧪 Test & Coverage Analysis") {
		t.Errorf("expected Test & Coverage Analysis, got:\n%s", text)
	}
	if !strings.Contains(text, "* **Total Coverage**: `85.0%`") {
		t.Errorf("expected Total Coverage 85.0%%, got:\n%s", text)
	}
	if !strings.Contains(text, "`github.com/danicat/godoctor/pkg`: `85.0%`") {
		t.Errorf("expected package coverage detail, got:\n%s", text)
	}
	if !strings.Contains(text, "Indexed test run to `testquery.db`") {
		t.Errorf("expected testquery indexing note, got:\n%s", text)
	}
}

func TestSmartTest_BasicLevel_Failure(t *testing.T) {
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"go test -v -coverprofile": "=== RUN   TestFail\n--- FAIL: TestFail (0.01s)\nFAIL",
		},
		errors: map[string]error{
			"go test -v -coverprofile": fmt.Errorf("exit status 1"),
		},
	}
	CommandRunner = mock

	res, _, err := Handler(context.Background(), nil, Params{
		Dir: t.TempDir(),
		// Default level should be basic
	})

	if err != nil {
		t.Fatalf("unexpected handler error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected error result on test failure")
	}

	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "❌ **Tests Failed**") {
		t.Errorf("expected Tests Failed in output, got:\n%s", text)
	}

	sawSync := false
	for _, call := range mock.calls {
		if strings.Contains(call, "build") {
			sawSync = true
		}
	}
	if !sawSync {
		t.Error("expected syncTestQueryDB to be called on test failure")
	}
}

func TestSmartTest_BenchmarkLevel_Success_Table(t *testing.T) {
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"go test -bench": "goos: darwin\nBenchmarkSample-8   1000000   1050 ns/op   128 B/op   2 allocs/op\nPASS",
		},
	}
	CommandRunner = mock

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:   t.TempDir(),
		Level: "benchmark",
		Run:   "BenchmarkSample",
	})

	if err != nil {
		t.Fatalf("unexpected handler error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success result")
	}

	if len(mock.calls) != 1 {
		t.Fatalf("expected 1 command call in benchmark mode, got %d: %v", len(mock.calls), mock.calls)
	}
	call := mock.calls[0]
	for _, flag := range []string{"-bench=BenchmarkSample", "-benchmem", "-run=NONE"} {
		if !strings.Contains(call, flag) {
			t.Errorf("expected %q in benchmark command, got: %s", flag, call)
		}
	}

	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "| `BenchmarkSample-8` | 1000000 | `1050 ns/op` | `128 B/op` | `2 allocs/op` |") {
		t.Errorf("expected markdown benchmark table, got:\n%s", text)
	}
}

func TestSmartTest_BenchmarkLevel_Success_Fallback(t *testing.T) {
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"go test -bench": "no standard benchmark rows\nPASS",
		},
	}
	CommandRunner = mock

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:   t.TempDir(),
		Level: "benchmark",
	})

	if err != nil {
		t.Fatalf("unexpected handler error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success result")
	}

	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "no standard benchmark rows") {
		t.Errorf("expected raw fallback output, got:\n%s", text)
	}
}

func TestSmartTest_BenchmarkLevel_Failure(t *testing.T) {
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"go test -bench": "benchmark panic or compilation error",
		},
		errors: map[string]error{
			"go test -bench": fmt.Errorf("exit status 1"),
		},
	}
	CommandRunner = mock

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:   t.TempDir(),
		Level: "benchmark",
	})

	if err != nil {
		t.Fatalf("unexpected handler error: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected IsError=true on benchmark failure")
	}

	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "❌ **Benchmark Execution Failed**") {
		t.Errorf("expected benchmark failed header, got:\n%s", text)
	}
}

func TestSmartTest_CompleteLevel_Pass(t *testing.T) {
	withStubSeleneDiskSpace(t, 10*selene.DefaultMinFreeDiskBytes, nil)
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"go test -v -coverprofile": "PASS\nok  \tpkg\t0.010s\tcoverage: 90.0% of statements",
			"go tool cover -func":      "total:\t(statements)\t90.0%",
			"selene":                   "",
		},
		lookPaths: map[string]string{
			"selene": "/usr/local/bin/selene",
		},
	}
	CommandRunner = mock

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:   t.TempDir(),
		Level: "complete",
	})

	if err != nil {
		t.Fatalf("unexpected handler error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success result, got: %s", res.Content[0].(*mcp.TextContent).Text)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "🧬 Selene AST Mutation Testing") {
		t.Errorf("expected Selene section, got:\n%s", text)
	}
	if !strings.Contains(text, "✅ All mutations were caught by tests.") {
		t.Errorf("expected all mutations caught, got:\n%s", text)
	}
}

func TestSmartTest_CompleteLevel_MutantsSurvive(t *testing.T) {
	withStubSeleneDiskSpace(t, 10*selene.DefaultMinFreeDiskBytes, nil)
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"go test -v -coverprofile": "PASS\nok  \tpkg\t0.010s\tcoverage: 90.0% of statements",
			"go tool cover -func":      "total:\t(statements)\t90.0%",
			"selene":                   "Mutant survived: calc.go:12: replaced + with -",
		},
		errors: map[string]error{
			"selene": fmt.Errorf("exit status 1"),
		},
		lookPaths: map[string]string{
			"selene": "/usr/local/bin/selene",
		},
	}
	CommandRunner = mock

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:   t.TempDir(),
		Level: "complete",
	})

	if err != nil {
		t.Fatalf("unexpected handler error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected IsError=true when mutants survive")
	}

	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "🧬 Mutation testing results:") {
		t.Errorf("expected unified selene mutation results header, got:\n%s", text)
	}
	if !strings.Contains(text, "calc.go:12: replaced + with -") {
		t.Errorf("expected surviving mutant file:line detail, got:\n%s", text)
	}
}

func TestSmartTest_CompleteLevel_LowDiskFailsFast(t *testing.T) {
	withStubSeleneDiskSpace(t, 512*1024*1024, nil)
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"go test -v -coverprofile": "PASS\nok  \tpkg\t0.010s\tcoverage: 90.0% of statements",
			"go tool cover -func":      "total:\t(statements)\t90.0%",
		},
		lookPaths: map[string]string{
			"selene": "/usr/local/bin/selene",
		},
	}
	CommandRunner = mock

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:   t.TempDir(),
		Level: "complete",
	})
	if err != nil {
		t.Fatalf("unexpected handler error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected IsError=true when disk space is below 2 GiB")
	}
	for _, call := range mock.calls {
		if strings.HasPrefix(call, "selene ") {
			t.Fatalf("expected selene not to execute on low disk, saw call: %s", call)
		}
	}
	text := res.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{"insufficient free disk space", "512 MiB", "2048 MiB", "go clean -cache"} {
		if !strings.Contains(text, want) {
			t.Errorf("low-disk output missing %q:\n%s", want, text)
		}
	}
}

func TestSmartTest_CompleteLevel_IsolatedTempCacheCleanedUpAndHighTimeoutWarning(t *testing.T) {
	withStubSeleneDiskSpace(t, 10*selene.DefaultMinFreeDiskBytes, nil)
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	var seleneTempRoot, mutOutDir, goCacheDir, tmpDir string
	var seleneArgs []string
	seleneOutput := strings.Join([]string{
		"internal/pkg/math.go:ConditionalsBoundary_1:10-internal/pkg/math.go:42:5: survived",
		"Total mutations: 10",
		"Killed: 5",
		"Timeouts: 4",
		"Survived: 1",
		"Uncovered: 0",
		"Mutation Score: 90.00%",
	}, "\n")

	mock := &mockRunner{
		outputs: map[string]string{
			"go test -v -coverprofile": "PASS\nok  \tpkg\t0.010s\tcoverage: 90.0% of statements",
			"go tool cover -func":      "total:\t(statements)\t90.0%",
			"selene":                   seleneOutput,
		},
		errors: map[string]error{
			"selene": fmt.Errorf("exit status 1"),
		},
		lookPaths: map[string]string{
			"selene": "/usr/local/bin/selene",
		},
		onRun: func(_ context.Context, _ string, extraEnv []string, name string, args ...string) (string, error) {
			if name != "selene" {
				return "", nil
			}
			seleneArgs = append([]string(nil), args...)
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "-output" {
					mutOutDir = args[i+1]
				}
			}
			for _, kv := range extraEnv {
				switch {
				case strings.HasPrefix(kv, "GOCACHE="):
					goCacheDir = strings.TrimPrefix(kv, "GOCACHE=")
				case strings.HasPrefix(kv, "TMPDIR="):
					tmpDir = strings.TrimPrefix(kv, "TMPDIR=")
				}
			}
			seleneTempRoot = filepath.Dir(mutOutDir)
			for _, d := range []string{mutOutDir, goCacheDir, tmpDir} {
				if info, statErr := os.Stat(d); statErr != nil || !info.IsDir() {
					t.Errorf("expected temp dir %q to exist during selene run (err=%v)", d, statErr)
				}
			}
			return "", nil
		},
	}
	CommandRunner = mock

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:   t.TempDir(),
		Level: "complete",
	})
	if err != nil {
		t.Fatalf("unexpected handler error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected IsError=true when selene exits non-zero")
	}
	if seleneTempRoot == "" || mutOutDir == "" || goCacheDir == "" || tmpDir == "" {
		t.Fatalf("expected isolated temp dirs to be passed to selene (out=%q cache=%q tmp=%q)",
			mutOutDir, goCacheDir, tmpDir)
	}
	if _, statErr := os.Stat(seleneTempRoot); !os.IsNotExist(statErr) {
		t.Errorf("expected isolated temp root %q to be deleted after smart_test returns, stat err=%v",
			seleneTempRoot, statErr)
	}

	joinedArgs := strings.Join(seleneArgs, " ")
	for _, wantFlag := range []string{"-workers", "-timebox", "-timeout", "-output", "-v"} {
		if !strings.Contains(joinedArgs, wantFlag) {
			t.Errorf("expected %q flag in smart_test selene args, got: %v", wantFlag, seleneArgs)
		}
	}

	text := res.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{
		"internal/pkg/math.go:42:ConditionalsBoundary",
		"⚠️ Reliability warning:",
		"Non-timeout Kill Rate: 50.00% (5/10)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("complete output missing %q:\n%s", want, text)
		}
	}
}

func TestSmartTest_CompleteLevel_TestFailure_SkipsMutation(t *testing.T) {
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		outputs: map[string]string{
			"go test -v -coverprofile": "--- FAIL: TestA\nFAIL",
		},
		errors: map[string]error{
			"go test -v -coverprofile": fmt.Errorf("exit status 1"),
		},
	}
	CommandRunner = mock

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:   t.TempDir(),
		Level: "complete",
	})

	if err != nil {
		t.Fatalf("unexpected handler error: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error result")
	}

	var sawTest bool
	for _, call := range mock.calls {
		if strings.HasPrefix(call, "go test ") {
			sawTest = true
		}
		if strings.HasPrefix(call, "selene ") {
			t.Errorf("expected selene not to be invoked on test failure, saw call: %s", call)
		}
	}
	if !sawTest {
		t.Errorf("expected go test invocation, got calls: %v", mock.calls)
	}
}

func TestParseTotalCoverage(t *testing.T) {
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	tests := []struct {
		name     string
		output   string
		err      error
		expected string
	}{
		{
			name:     "valid total",
			output:   "pkg/file.go:1: fn 100.0%\ntotal:\t(statements)\t78.9%",
			expected: "78.9%",
		},
		{
			name:     "empty output",
			output:   "",
			expected: "",
		},
		{
			name:     "missing total line",
			output:   "pkg/file.go:1: fn 100.0%\nother text",
			expected: "",
		},
		{
			name:     "short total line",
			output:   "total: 50%",
			expected: "",
		},
		{
			name:     "cover tool error",
			err:      fmt.Errorf("file not found"),
			expected: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mock := &mockRunner{}
			if tc.err != nil {
				mock.errors = map[string]error{"go tool cover -func": tc.err}
			} else {
				mock.outputs = map[string]string{"go tool cover -func": tc.output}
			}
			CommandRunner = mock
			cov := parseTotalCoverage(context.Background(), "/dir", "coverage.out")
			if cov != tc.expected {
				t.Errorf("expected %q, got %q", tc.expected, cov)
			}
		})
	}
}

func TestParsePackageCoverage(t *testing.T) {
	testOutput := `=== RUN   TestA
--- PASS: TestA (0.01s)
PASS
ok  	github.com/danicat/godoctor/pkg1	0.012s	coverage: 85.0% of statements
ok  	github.com/danicat/godoctor/pkg2	0.015s	coverage: 0.0% of statements
ok  	github.com/danicat/godoctor/pkg3	0.002s	coverage: [no test files]
ok  	github.com/danicat/godoctor/pkg1	0.012s	coverage: 85.0% of statements
ok  	github.com/danicat/godoctor/pkg4	0.020s	coverage: 92.5% of statements
FAIL	github.com/danicat/godoctor/pkg5	0.010s	coverage: 50.0% of statements`

	var sb strings.Builder
	parsePackageCoverage(testOutput, &sb)
	result := sb.String()

	if !strings.Contains(result, "* **Package Details**:") {
		t.Errorf("expected Package Details header, got:\n%s", result)
	}
	if !strings.Contains(result, "  * `github.com/danicat/godoctor/pkg1`: `85.0%`") {
		t.Errorf("expected pkg1 coverage in output, got:\n%s", result)
	}
	if !strings.Contains(result, "  * `github.com/danicat/godoctor/pkg4`: `92.5%`") {
		t.Errorf("expected pkg4 coverage in output, got:\n%s", result)
	}
	if strings.Contains(result, "pkg3") {
		t.Error("expected pkg3 ([no test files]) to be omitted")
	}
	if !strings.Contains(result, "  * `github.com/danicat/godoctor/pkg2`: `0.0%`") {
		t.Errorf("expected pkg2 (0.0%%) to be included in output, got:\n%s", result)
	}
	if strings.Contains(result, "pkg5") {
		t.Error("expected pkg5 (FAIL) to be omitted")
	}
	if strings.Count(result, "pkg1") != 1 {
		t.Errorf("expected duplicate pkg1 to be omitted, got count: %d", strings.Count(result, "pkg1"))
	}
}

func TestSyncTestQueryDB_ToolSelection(t *testing.T) {
	defaultDB := filepath.Join(".godoctor", "testquery.db")
	tests := []struct {
		name        string
		cfg         *config.Config
		lookPaths   map[string]string
		expectedCmd string
	}{
		{
			name: "testquery in PATH",
			lookPaths: map[string]string{
				"testquery": "/usr/bin/testquery",
			},
			expectedCmd: "testquery build --pkg ./... --output " + defaultDB,
		},
		{
			name: "tq in PATH",
			lookPaths: map[string]string{
				"testquery": "",
				"tq":        "/usr/bin/tq",
			},
			expectedCmd: "tq build --pkg ./... --output " + defaultDB,
		},
		{
			name: "missing binary skips gracefully without calling anything",
			lookPaths: map[string]string{
				"testquery": "",
				"tq":        "",
			},
			expectedCmd: "",
		},
		{
			name: "custom config command in PATH",
			cfg: &config.Config{
				Features: config.FeaturesConfig{TestQuerySync: true},
				SafeShell: config.SafeShellConfig{
					AllowedBinaries: []string{"custom-tq"},
				},
				Tools: config.ToolsConfig{
					TestQuery: config.ToolSpec{Command: "custom-tq"},
				},
				TestQuery: config.TestQueryConfig{DatabasePath: "custom.db"},
			},
			lookPaths:   map[string]string{"custom-tq": "/usr/bin/custom-tq"},
			expectedCmd: "custom-tq build --pkg ./... --output custom.db",
		},
		{
			name: "disallowed config command skips without invoking",
			cfg: &config.Config{
				Features: config.FeaturesConfig{TestQuerySync: true},
				SafeShell: config.SafeShellConfig{
					AllowedBinaries: []string{"testquery", "tq"},
				},
				Tools: config.ToolsConfig{
					TestQuery: config.ToolSpec{Command: "/bin/sh"},
				},
				TestQuery: config.TestQueryConfig{DatabasePath: "custom.db"},
			},
			lookPaths:   map[string]string{"/bin/sh": "/bin/sh"},
			expectedCmd: "",
		},
		{
			name: "sync disabled in features skips",
			cfg: &config.Config{
				Features: config.FeaturesConfig{TestQuerySync: false},
			},
			lookPaths:   map[string]string{"testquery": "/usr/bin/testquery"},
			expectedCmd: "",
		},
		{
			name: "escaping db_path skips without invoking testquery",
			cfg: &config.Config{
				Features:  config.FeaturesConfig{TestQuerySync: true},
				TestQuery: config.TestQueryConfig{DatabasePath: "../../escape.db"},
			},
			lookPaths:   map[string]string{"testquery": "/usr/bin/testquery"},
			expectedCmd: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			oldRunner := CommandRunner
			defer func() { CommandRunner = oldRunner }()

			mock := &mockRunner{
				outputs:   map[string]string{},
				lookPaths: tc.lookPaths,
			}
			CommandRunner = mock

			syncTestQueryDB(context.Background(), t.TempDir(), "./...", tc.cfg)

			if tc.expectedCmd == "" {
				if len(mock.calls) != 0 {
					t.Errorf("expected no cmd, got %v", mock.calls)
				}
			} else if len(mock.calls) == 0 || mock.calls[0] != tc.expectedCmd {
				t.Errorf("expected cmd %q, got %v", tc.expectedCmd, mock.calls)
			}
		})
	}
}

func TestRunMutationLevel_Security_DisallowedCommandAndFlagPackages(t *testing.T) {
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	mock := &mockRunner{
		lookPaths: map[string]string{"/bin/sh": "/bin/sh", "selene": "/usr/bin/selene"},
	}
	CommandRunner = mock

	cfg := config.NewDefaultConfig()
	cfg.Tools.Selene.Command = "/bin/sh"
	var sb strings.Builder
	if err := runMutationLevel(context.Background(), t.TempDir(), "./...", cfg, &sb); err != nil {
		t.Fatalf("expected nil error on skipped disallowed command, got %v", err)
	}
	if len(mock.calls) != 0 {
		t.Fatalf("expected 0 calls for disallowed selene command, got %v", mock.calls)
	}
	if !strings.Contains(sb.String(), "SKIPPED") {
		t.Errorf("expected SKIPPED notice, got %q", sb.String())
	}

	cfg2 := config.NewDefaultConfig()
	sb.Reset()
	if err := runMutationLevel(context.Background(), t.TempDir(), "-toolexec=/bin/sh", cfg2, &sb); err == nil {
		t.Fatalf("expected error for flag-like packages")
	}
	if len(mock.calls) != 0 {
		t.Fatalf("expected 0 calls for flag-like packages, got %v", mock.calls)
	}
}

func TestFormatBenchmarkTable(t *testing.T) {
	raw := `goos: darwin
goarch: arm64
pkg: github.com/danicat/godoctor/internal/text
BenchmarkFormat-12    	 1000000	      1052 ns/op	     128 B/op	       4 allocs/op
PASS
ok  	github.com/danicat/godoctor/internal/text	1.234s`

	table := formatBenchmarkTable(raw)
	if !strings.Contains(table, "`BenchmarkFormat-12`") {
		t.Errorf("expected BenchmarkFormat-12 in formatted table, got:\n%s", table)
	}
	if !strings.Contains(table, "1052 ns/op") {
		t.Errorf("expected 1052 ns/op in formatted table, got:\n%s", table)
	}
}

func TestFormatFailures(t *testing.T) {
	t.Run("with fail block", func(t *testing.T) {
		out := "=== RUN TestX\n--- FAIL: TestX (0.01s)\n    x_test.go:5: fail msg\n\nPASS"
		formatted := formatFailures(out)
		if !strings.Contains(formatted, "--- FAIL: TestX") {
			t.Errorf("expected fail block, got:\n%s", formatted)
		}
	})

	t.Run("with multiline and blank lines in fail block", func(t *testing.T) {
		out := "=== RUN   TestMultiline\n--- FAIL: TestMultiline (0.01s)\n    test.go:10: error message\n\n    diff:\n    - expected\n    + actual\n=== RUN   TestNext\n--- PASS: TestNext (0.01s)\nPASS"
		formatted := formatFailures(out)
		if !strings.Contains(formatted, "--- FAIL: TestMultiline") {
			t.Errorf("expected fail header, got:\n%s", formatted)
		}
		if !strings.Contains(formatted, "error message") {
			t.Errorf("expected error message before blank line, got:\n%s", formatted)
		}
		if !strings.Contains(formatted, "diff:") || !strings.Contains(formatted, "+ actual") {
			t.Errorf("expected diff after blank line to be preserved, got:\n%s", formatted)
		}
		if strings.Contains(formatted, "TestNext") {
			t.Errorf("expected passing test boundary to not be included in fail output, got:\n%s", formatted)
		}
	})

	t.Run("without fail block", func(t *testing.T) {
		out := "some random failure"
		formatted := formatFailures(out)
		if !strings.Contains(formatted, "some random failure") {
			t.Errorf("expected fallback output, got:\n%s", formatted)
		}
	})
}

func TestFormatTestSummary(t *testing.T) {
	out := "ok  \tpkg1\t0.01s\nFAIL\tpkg2\t0.02s\nPASS\nsome extra line"
	summary := formatTestSummary(out)
	if !strings.Contains(summary, "- ok  \tpkg1\t0.01s") {
		t.Errorf("expected ok in summary, got:\n%s", summary)
	}
	if !strings.Contains(summary, "- FAIL\tpkg2\t0.02s") {
		t.Errorf("expected FAIL in summary, got:\n%s", summary)
	}
	if !strings.Contains(summary, "- PASS") {
		t.Errorf("expected PASS in summary, got:\n%s", summary)
	}
	if strings.Contains(summary, "some extra line") {
		t.Errorf("expected extra line omitted from summary, got:\n%s", summary)
	}

	emptySummary := formatTestSummary("unrelated text only")
	if emptySummary != "" {
		t.Errorf("expected empty string summary, got %q", emptySummary)
	}
}

func TestParsePackages(t *testing.T) {
	cases := []struct {
		input    string
		expected []string
	}{
		{"", []string{"./..."}},
		{"   ", []string{"./..."}},
		{"./pkg1/...", []string{"./pkg1/..."}},
		{"./pkg1/...,./pkg2/...", []string{"./pkg1/...", "./pkg2/..."}},
		{"./pkg1/... ./pkg2/...", []string{"./pkg1/...", "./pkg2/..."}},
		{"./pkg1/..., ./pkg2/... , ./pkg3/...", []string{"./pkg1/...", "./pkg2/...", "./pkg3/..."}},
	}

	for _, tc := range cases {
		got := parsePackages(tc.input)
		if len(got) != len(tc.expected) {
			t.Fatalf("for input %q, expected len %d, got %d (%v)", tc.input, len(tc.expected), len(got), got)
		}
		for i := range got {
			if got[i] != tc.expected[i] {
				t.Errorf("for input %q at %d: expected %q, got %q", tc.input, i, tc.expected[i], got[i])
			}
		}
	}
}

func TestSmartTest_Security_FlagInjectionRejected(t *testing.T) {
	oldRunner := CommandRunner
	defer func() { CommandRunner = oldRunner }()

	levels := []string{"fast", "basic", "benchmark", "complete"}
	payloads := []string{"-toolexec=/bin/sh", "./... -exec=id", "--race"}

	for _, level := range levels {
		for _, pkgs := range payloads {
			t.Run(level+"/"+pkgs, func(t *testing.T) {
				mock := &mockRunner{}
				CommandRunner = mock

				res, _, err := Handler(context.Background(), nil, Params{
					Dir:      t.TempDir(),
					Packages: pkgs,
					Level:    level,
				})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !res.IsError {
					t.Fatalf("expected security rejection for level=%q packages=%q", level, pkgs)
				}
				text := res.Content[0].(*mcp.TextContent).Text
				if !strings.Contains(text, "must not start with '-'") {
					t.Errorf("expected flag-injection error, got: %q", text)
				}
				if len(mock.calls) != 0 {
					t.Errorf("expected 0 subprocess calls, got: %v", mock.calls)
				}
			})
		}
	}
}
