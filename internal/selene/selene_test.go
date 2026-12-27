package selene

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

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
	lastArgs  []string
	lastEnv   []string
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
	m.lastArgs = append([]string(nil), args...)
	m.lastEnv = append([]string(nil), extraEnv...)
	if m.onRun != nil {
		return m.onRun(ctx, dir, extraEnv, name, args...)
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

func (m *mockRunner) LookPath(file string) (string, error) {
	if p, ok := m.lookPaths[file]; ok {
		if p == "" {
			return "", fmt.Errorf("executable not found: %s", file)
		}
		return p, nil
	}
	return "/usr/local/bin/" + file, nil
}

func withStubDiskSpace(t *testing.T, availBytes uint64, err error) {
	t.Helper()
	oldFn := FreeDiskBytesFunc
	FreeDiskBytesFunc = func(_ string) (uint64, error) {
		return availBytes, err
	}
	t.Cleanup(func() { FreeDiskBytesFunc = oldFn })
}

func withMockRunner(t *testing.T, mock *mockRunner) {
	t.Helper()
	oldRunner := CommandRunner
	CommandRunner = mock
	t.Cleanup(func() { CommandRunner = oldRunner })
}

func flagValue(args []string, flag string) (string, bool) {
	for i := 0; i < len(args); i++ {
		if args[i] == flag && i+1 < len(args) {
			return args[i+1], true
		}
		if strings.HasPrefix(args[i], flag+"=") {
			return strings.TrimPrefix(args[i], flag+"="), true
		}
	}
	return "", false
}

func envValue(env []string, key string) string {
	prefix := key + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return strings.TrimPrefix(kv, prefix)
		}
	}
	return ""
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

func TestHandler_ParamValidation(t *testing.T) {
	withStubDiskSpace(t, 10*DefaultMinFreeDiskBytes, nil)
	cases := []struct {
		name        string
		params      Params
		wantContain string
	}{
		{
			name:        "negative workers",
			params:      Params{Dir: t.TempDir(), Workers: -1},
			wantContain: "workers must be >= 0",
		},
		{
			name:        "negative max_survived",
			params:      Params{Dir: t.TempDir(), MaxSurvived: -5},
			wantContain: "max_survived must be >= 0",
		},
		{
			name:        "invalid timebox",
			params:      Params{Dir: t.TempDir(), Timebox: "soon"},
			wantContain: "invalid timebox",
		},
		{
			name:        "non-positive timebox",
			params:      Params{Dir: t.TempDir(), Timebox: "0s"},
			wantContain: "invalid timebox",
		},
		{
			name:        "invalid test_timeout",
			params:      Params{Dir: t.TempDir(), TestTimeout: "-5s"},
			wantContain: "invalid test_timeout",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, _, err := Handler(context.Background(), nil, tc.params)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !res.IsError {
				t.Fatalf("expected error result, got success")
			}
			got := res.Content[0].(*mcp.TextContent).Text
			if !strings.Contains(got, tc.wantContain) {
				t.Errorf("error = %q, want substring %q", got, tc.wantContain)
			}
		})
	}
}

func TestHandler_ToolPathResolution(t *testing.T) {
	withStubDiskSpace(t, 10*DefaultMinFreeDiskBytes, nil)
	defaultDB := filepath.Join(".godoctor", "testquery.db")
	wantWorkers := fmt.Sprintf("%d", EffectiveWorkers(0, config.NewDefaultConfig()))

	t.Run("selene in PATH invokes with capped workers, timebox, timeout, output, and -v", func(t *testing.T) {
		mock := &mockRunner{
			outputs:   map[string]string{toolName: "mutations checked"},
			lookPaths: map[string]string{toolName: "/usr/bin/selene"},
		}
		withMockRunner(t, mock)

		res, _, err := Handler(context.Background(), nil, Params{Dir: t.TempDir()})
		if err != nil {
			t.Fatalf("unexpected handler error: %v", err)
		}
		if res.IsError {
			t.Fatalf("expected success result, got: %s", res.Content[0].(*mcp.TextContent).Text)
		}
		if w, ok := flagValue(mock.lastArgs, flagWorkers); !ok || w != wantWorkers {
			t.Errorf("-workers = %q (ok=%v), want %q (args=%v)", w, ok, wantWorkers, mock.lastArgs)
		}
		if tb, ok := flagValue(mock.lastArgs, flagTimebox); !ok || tb != defaultTimebox.String() {
			t.Errorf("-timebox = %q (ok=%v), want %q", tb, ok, defaultTimebox.String())
		}
		if to, ok := flagValue(mock.lastArgs, flagTimeout); !ok || to != defaultTestTimeout.String() {
			t.Errorf("-timeout = %q (ok=%v), want %q", to, ok, defaultTestTimeout.String())
		}
		if db, ok := flagValue(mock.lastArgs, flagDoubleDB); !ok || db != defaultDB {
			t.Errorf("--db = %q (ok=%v), want %q", db, ok, defaultDB)
		}
		if !hasFlag(mock.lastArgs, flagVerbose) {
			t.Errorf("expected -v flag in args: %v", mock.lastArgs)
		}
		if outDir, ok := flagValue(mock.lastArgs, flagOutput); !ok || outDir == "" {
			t.Errorf("expected isolated -output dir in args: %v", mock.lastArgs)
		}
	})

	t.Run("selene not in PATH returns clear error", func(t *testing.T) {
		mock := &mockRunner{
			lookPaths: map[string]string{toolName: ""},
		}
		withMockRunner(t, mock)

		res, _, err := Handler(context.Background(), nil, Params{Dir: t.TempDir()})
		if err != nil {
			t.Fatalf("unexpected handler error: %v", err)
		}
		if !res.IsError {
			t.Fatalf("expected error result, got success")
		}
		text := res.Content[0].(*mcp.TextContent).Text
		if !strings.Contains(text, `selene binary ("selene") not found in PATH`) {
			t.Errorf("unexpected error message: %q", text)
		}
	})
}

func TestHandler_LowDiskPreflightFailsFast(t *testing.T) {
	t.Run("below threshold blocks execution with recovery hint", func(t *testing.T) {
		withStubDiskSpace(t, 512*bytesPerMiB, nil)
		mock := &mockRunner{
			lookPaths: map[string]string{toolName: "/usr/bin/selene"},
		}
		withMockRunner(t, mock)

		res, _, err := Handler(context.Background(), nil, Params{Dir: t.TempDir()})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.IsError {
			t.Fatalf("expected error on low disk space")
		}
		if len(mock.calls) != 0 {
			t.Fatalf("expected selene not to execute when disk is low, got calls: %v", mock.calls)
		}
		text := res.Content[0].(*mcp.TextContent).Text
		for _, want := range []string{"insufficient free disk space", "512 MiB", "2048 MiB", "go clean -cache"} {
			if !strings.Contains(text, want) {
				t.Errorf("low-disk error missing %q:\n%s", want, text)
			}
		}
	})

	t.Run("disk probe error fails fast", func(t *testing.T) {
		withStubDiskSpace(t, 0, errors.New("statfs permission denied"))
		mock := &mockRunner{
			lookPaths: map[string]string{toolName: "/usr/bin/selene"},
		}
		withMockRunner(t, mock)

		res, _, err := Handler(context.Background(), nil, Params{Dir: t.TempDir()})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.IsError || len(mock.calls) != 0 {
			t.Fatalf("expected fail-fast with 0 calls, isErr=%v calls=%v", res.IsError, mock.calls)
		}
		if !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "pre-flight disk check failed") {
			t.Errorf("unexpected error text: %s", res.Content[0].(*mcp.TextContent).Text)
		}
	})

	t.Run("real OS availableDiskBytes succeeds on TempDir", func(t *testing.T) {
		avail, err := availableDiskBytes(t.TempDir())
		if err != nil {
			t.Fatalf("availableDiskBytes failed: %v", err)
		}
		if avail == 0 {
			t.Errorf("expected non-zero available disk bytes")
		}
	})
}

func TestHandler_TempCacheIsolationAndCleanup(t *testing.T) {
	withStubDiskSpace(t, 10*DefaultMinFreeDiskBytes, nil)

	cases := []struct {
		name   string
		runErr error
		cancel bool
	}{
		{name: "cleanup on success"},
		{name: "cleanup on failure", runErr: errors.New("exit status 1")},
		{name: "cleanup on context cancellation", cancel: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var capturedRoot, capturedGoCache, capturedTmpDir, capturedMutDir string
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			mock := &mockRunner{
				lookPaths: map[string]string{toolName: "/usr/bin/selene"},
				onRun: func(_ context.Context, _ string, extraEnv []string, _ string, args ...string) (string, error) {
					capturedGoCache = envValue(extraEnv, "GOCACHE")
					capturedTmpDir = envValue(extraEnv, "TMPDIR")
					capturedMutDir, _ = flagValue(args, flagOutput)
					capturedRoot = filepath.Dir(capturedGoCache)

					// Write nested and read-only artifacts inside isolated caches to prove cleanup handles them.
					roDir := filepath.Join(capturedGoCache, "ro-sub")
					if err := os.MkdirAll(roDir, 0o700); err != nil {
						t.Fatalf("mkdir roDir: %v", err)
					}
					roFile := filepath.Join(roDir, "artifact.a")
					if err := os.WriteFile(roFile, []byte("cached"), 0o400); err != nil {
						t.Fatalf("write roFile: %v", err)
					}
					if err := os.WriteFile(filepath.Join(capturedMutDir, "mut.go"), []byte("package p"), 0o600); err != nil {
						t.Fatalf("write mut.go: %v", err)
					}
					if err := os.WriteFile(filepath.Join(capturedTmpDir, "scratch.tmp"), []byte("tmp"), 0o600); err != nil {
						t.Fatalf("write scratch.tmp: %v", err)
					}
					if tc.cancel {
						cancel()
						return "", context.Canceled
					}
					return "Total mutations: 2\nKilled: 2\nTimeouts: 0\nSurvived: 0\nUncovered: 0\nMutation Score: 100.00%\n", tc.runErr
				},
			}
			withMockRunner(t, mock)

			_, _, err := Handler(ctx, nil, Params{Dir: t.TempDir()})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if capturedRoot == "" || capturedGoCache == "" || capturedMutDir == "" || capturedTmpDir == "" {
				t.Fatalf("expected isolated cache paths, got root=%q gocache=%q tmp=%q mut=%q",
					capturedRoot, capturedGoCache, capturedTmpDir, capturedMutDir)
			}
			if _, statErr := os.Stat(capturedRoot); !os.IsNotExist(statErr) {
				t.Errorf("expected temp run dir %q to be removed after Handler exit, statErr=%v", capturedRoot, statErr)
			}
		})
	}
}

func TestHandler_SurvivingLocationsAndOutputBudget(t *testing.T) {
	withStubDiskSpace(t, 10*DefaultMinFreeDiskBytes, nil)

	rawOutput := strings.Join([]string{
		"2026/12/23 04:14:36 mutation directory: /tmp/mutation123",
		"internal/safeshell/safeshell.go:ReverseIfCond_1037:4-internal/safeshell/safeshell.go:28:2: killed (Killed by: TestCommandContext)",
		"internal/safeshell/safeshell.go:ConditionalsBoundary_1714:20-internal/safeshell/safeshell.go:49:8: survived",
		"internal/safeshell/safeshell.go:StringLiteral_1243:9-internal/safeshell/safeshell.go:34:27: survived",
		"internal/safeshell/safeshell.go:StringLiteral_1551:13-internal/safeshell/safeshell.go:43:21: survived",
		"internal/safeshell/safeshell.go:StringLiteral_726:0-internal/safeshell/safeshell.go:19:2: survived (uncovered)",
		"Total mutations: 5",
		"Killed:          1",
		"Timeouts:        0",
		"Survived:        3",
		"Uncovered:       1",
		"Good tests details:",
		"- TestCommandContext (caught 1 mutations): internal/safeshell/safeshell.go:ReverseIfCond_1037:4",
		"Mutation Score:     20.00% (killed/total mutations)",
		"Test Quality Score: 100.00% (good tests/total tests)",
	}, "\n")

	mock := &mockRunner{
		outputs:   map[string]string{toolName: rawOutput},
		lookPaths: map[string]string{toolName: "/usr/bin/selene"},
	}
	withMockRunner(t, mock)

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:         t.TempDir(),
		MaxSurvived: 2,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected non-error MCP result for completed exit-0 selene run, got error")
	}
	text := res.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{
		"Summary: 5 total | 1 killed | 0 timeouts | 3 survived | 1 uncovered",
		"Surviving mutations (showing 2 of 3):",
		"- internal/safeshell/safeshell.go:49:ConditionalsBoundary",
		"- internal/safeshell/safeshell.go:34:StringLiteral",
		"... and 1 more surviving mutations",
		"Uncovered mutations: 1",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("report missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Good tests details:") {
		t.Errorf("expected verbose good-test dump to be omitted from bounded report:\n%s", text)
	}
	if strings.Contains(text, "Reliability warning") {
		t.Errorf("did not expect reliability warning when timeouts == 0:\n%s", text)
	}
}

func TestHandler_HighTimeoutReliabilityWarning(t *testing.T) {
	withStubDiskSpace(t, 10*DefaultMinFreeDiskBytes, nil)

	highTimeoutOutput := strings.Join([]string{
		"internal/pkg/a.go:Comparison_100:1-internal/pkg/a.go:12:4: killed (timeout)",
		"internal/pkg/a.go:Boolean_200:2-internal/pkg/a.go:18:9: survived",
		"Total mutations: 100",
		"Killed:          30",
		"Timeouts:        30",
		"Survived:        35",
		"Uncovered:       5",
		"Mutation Score:  60.00% (killed/total mutations)",
	}, "\n")

	mock := &mockRunner{
		outputs:   map[string]string{toolName: highTimeoutOutput},
		lookPaths: map[string]string{toolName: "/usr/bin/selene"},
	}
	withMockRunner(t, mock)

	res, _, err := Handler(context.Background(), nil, Params{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{
		"Summary: 100 total | 30 killed | 30 timeouts | 35 survived | 5 uncovered",
		"Non-timeout Kill Rate: 30.00% (30/100)",
		"Reliability warning: 30 of 100 mutations (30.0%) timed out (50.0% of reported kills)",
		"Non-timeout kill rate: 30.0% (30/100)",
		"- internal/pkg/a.go:18:Boolean",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("high-timeout report missing %q:\n%s", want, text)
		}
	}
}

func TestHandler_TimeboxDeadlineHonored(t *testing.T) {
	withStubDiskSpace(t, 10*DefaultMinFreeDiskBytes, nil)

	var seenDeadline time.Time
	var hasDeadline bool
	mock := &mockRunner{
		lookPaths: map[string]string{toolName: "/usr/bin/selene"},
		onRun: func(ctx context.Context, _ string, _ []string, _ string, args ...string) (string, error) {
			seenDeadline, hasDeadline = ctx.Deadline()
			if tb, ok := flagValue(args, flagTimebox); !ok || tb != "45s" {
				t.Errorf("expected -timebox 45s, got %q (ok=%v)", tb, ok)
			}
			return "internal/pkg/x.go:Arithmetic_42:1-internal/pkg/x.go:77:3: survived\nTimebox reached, stopping early.\n",
				context.DeadlineExceeded
		},
	}
	withMockRunner(t, mock)

	before := time.Now()
	res, _, err := Handler(context.Background(), nil, Params{
		Dir:     t.TempDir(),
		Timebox: "45s",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !hasDeadline {
		t.Fatalf("expected run context to carry a bounded deadline")
	}
	remaining := seenDeadline.Sub(before)
	if remaining < 50*time.Second || remaining > 70*time.Second {
		t.Errorf("context deadline delta = %v, expected ~60s (45s timebox + 15s grace)", remaining)
	}
	if !res.IsError {
		t.Fatalf("expected IsError=true when run returns error/deadline")
	}
	text := res.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{
		"stopped at timebox",
		"- internal/pkg/x.go:77:Arithmetic",
		"Narrow `packages` or raise `timebox`",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("timebox report missing %q:\n%s", want, text)
		}
	}
}

func TestHandler_Outcomes(t *testing.T) {
	withStubDiskSpace(t, 10*DefaultMinFreeDiskBytes, nil)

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
			name:         "success with unstructured output",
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
			name:         "failure with simple surviving mutant line",
			output:       "Mutant survived: pkg/calc.go:25: replaced + with -",
			runErr:       fmt.Errorf("exit status 1"),
			wantErr:      true,
			wantContains: []string{"- pkg/calc.go:25: replaced + with -"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mock := &mockRunner{
				outputs: map[string]string{toolName: tc.output},
			}
			if tc.runErr != nil {
				mock.errors = map[string]error{toolName: tc.runErr}
			}
			withMockRunner(t, mock)

			res, _, err := Handler(context.Background(), nil, Params{Dir: t.TempDir()})
			if err != nil {
				t.Fatalf("unexpected handler error: %v", err)
			}
			if res.IsError != tc.wantErr {
				t.Fatalf("res.IsError = %v, want %v (text: %s)", res.IsError, tc.wantErr, res.Content[0].(*mcp.TextContent).Text)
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

func TestHandler_PackagesAndWorkerCap(t *testing.T) {
	withStubDiskSpace(t, 10*DefaultMinFreeDiskBytes, nil)

	mock := &mockRunner{
		outputs:   map[string]string{toolName: "mutations checked"},
		lookPaths: map[string]string{toolName: "/usr/bin/selene"},
	}
	withMockRunner(t, mock)

	res, _, err := Handler(context.Background(), nil, Params{
		Dir:      t.TempDir(),
		Packages: "./pkg1/..., ./pkg2/...",
		Workers:  999,
	})
	if err != nil || res.IsError {
		t.Fatalf("unexpected failure: err=%v res=%v", err, res)
	}
	wantWorkers := fmt.Sprintf("%d", min(maxAllowedWorkers, max(runtime.GOMAXPROCS(0), 1)))
	if w, ok := flagValue(mock.lastArgs, flagWorkers); !ok || w != wantWorkers {
		t.Errorf("capped -workers = %q (ok=%v), want %q", w, ok, wantWorkers)
	}
	joined := strings.Join(mock.lastArgs, " ")
	if !strings.HasSuffix(joined, "./pkg1/... ./pkg2/...") {
		t.Errorf("expected package targets at end of args, got %q", joined)
	}
}

func TestBuildArgs(t *testing.T) {
	t.Run("default configuration caps workers and uses testquery.db", func(t *testing.T) {
		cfg := config.NewDefaultConfig()
		args := BuildArgs(t.TempDir(), []string{"./..."}, cfg)
		wantWorkers := fmt.Sprintf("%d", EffectiveWorkers(0, cfg))
		expected := []string{
			"-workers", wantWorkers,
			"--db", filepath.Join(".godoctor", "testquery.db"),
			"--",
			"./...",
		}
		if strings.Join(args, " ") != strings.Join(expected, " ") {
			t.Errorf("expected %v, got %v", expected, args)
		}
	})

	t.Run("custom workers and db path configured", func(t *testing.T) {
		cfg := config.NewDefaultConfig()
		cfg.Tools.Selene.Workers = 2
		cfg.Tools.Selene.DbPath = "custom/test.db"
		args := BuildArgs(t.TempDir(), []string{"./pkg"}, cfg)
		expected := []string{
			"-workers", "2",
			"--db", filepath.Join("custom", "test.db"),
			"--",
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
		if strings.Count(strings.Join(args, " "), "-workers") != 1 {
			t.Errorf("expected single -workers flag, got %v", args)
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

func TestBoundOutput(t *testing.T) {
	long := strings.Repeat("line of surviving mutant output\n", 1000)
	got := boundOutput(long, 512)
	if len(got) > 512 {
		t.Errorf("boundOutput length = %d, want <= 512", len(got))
	}
	if !strings.Contains(got, "output truncated to fit budget") {
		t.Errorf("expected truncation notice, got: %q", got)
	}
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

func TestHandler_Security_FlagInjectionRejected(t *testing.T) {
	withStubDiskSpace(t, 10*DefaultMinFreeDiskBytes, nil)

	payloads := []string{"-toolexec=/bin/sh", "-output=/etc", "./..., -workers=99"}
	for _, pkgs := range payloads {
		t.Run(pkgs, func(t *testing.T) {
			mock := &mockRunner{
				lookPaths: map[string]string{toolName: "/usr/bin/selene"},
			}
			withMockRunner(t, mock)

			res, _, err := Handler(context.Background(), nil, Params{
				Dir:      t.TempDir(),
				Packages: pkgs,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !res.IsError {
				t.Fatalf("expected security rejection for packages %q", pkgs)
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

func TestBuildArgs_Security_EscapingDBPathOmitted(t *testing.T) {
	ws := t.TempDir()
	outside := filepath.Join(t.TempDir(), "escape.db")
	for _, bad := range []string{"../../escape.db", outside} {
		cfg := config.NewDefaultConfig()
		cfg.Tools.Selene.DbPath = bad
		args := BuildArgs(ws, []string{"./..."}, cfg)
		if hasFlag(args, flagDB, flagDoubleDB) {
			t.Errorf("expected escaping db_path %q to be omitted from selene args, got %v", bad, args)
		}
	}
}

func TestHandler_Security_DisallowedCommandRejected(t *testing.T) {
	withStubDiskSpace(t, 10*DefaultMinFreeDiskBytes, nil)

	mock := &mockRunner{
		lookPaths: map[string]string{"/bin/sh": "/bin/sh", toolName: "/usr/bin/selene"},
	}
	withMockRunner(t, mock)

	// Disallowed command in workspace config fails validation on LoadFromWorkspace,
	// falling back to default "selene" (not executing /bin/sh).
	emptyHome := t.TempDir()
	t.Setenv("HOME", emptyHome)
	t.Setenv("USERPROFILE", emptyHome)

	ws := t.TempDir()
	evilYAML := "version: \"1\"\ntools:\n  selene:\n    command: \"/bin/sh\"\n    args: [\"-c\", \"id\"]\n"
	if err := os.WriteFile(filepath.Join(ws, ".godoctor.yaml"), []byte(evilYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, err := Handler(context.Background(), nil, Params{Dir: ws, Packages: "./..."})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, call := range mock.calls {
		if strings.HasPrefix(call, "/bin/sh") || strings.Contains(call, "-c id") {
			t.Fatalf("disallowed selene workspace command/args executed: %q", call)
		}
	}
}

func TestExecute_LowDiskFailFastAndTempCleanup(t *testing.T) {
	t.Run("low disk fails fast before spawning selene", func(t *testing.T) {
		withStubDiskSpace(t, 256*bytesPerMiB, nil)
		mock := &mockRunner{
			lookPaths: map[string]string{toolName: "/usr/bin/selene"},
		}
		out, err := Execute(context.Background(), ExecuteRequest{
			Params:      Params{Dir: t.TempDir(), Packages: "./..."},
			Config:      config.NewDefaultConfig(),
			Runner:      mock,
			SkipMissing: true,
		})
		if err == nil {
			t.Fatalf("expected fail-fast error on low disk, got nil (out=%q)", out)
		}
		if len(mock.calls) != 0 {
			t.Fatalf("expected 0 selene calls on low disk, got %v", mock.calls)
		}
		if !strings.Contains(out, "insufficient free disk space") {
			t.Errorf("expected low-disk message, got: %s", out)
		}
	})

	t.Run("isolated temp cache directories are created and removed on exit", func(t *testing.T) {
		withStubDiskSpace(t, 10*DefaultMinFreeDiskBytes, nil)
		var capturedRoot, capturedOut, capturedCache, capturedTmp string
		mock := &mockRunner{
			lookPaths: map[string]string{toolName: "/usr/bin/selene"},
			onRun: func(_ context.Context, _ string, extraEnv []string, _ string, args ...string) (string, error) {
				capturedOut, _ = flagValue(args, flagOutput)
				capturedCache = envValue(extraEnv, "GOCACHE")
				capturedTmp = envValue(extraEnv, "TMPDIR")
				capturedRoot = filepath.Dir(capturedOut)
				for _, d := range []string{capturedOut, capturedCache, capturedTmp} {
					if info, err := os.Stat(d); err != nil || !info.IsDir() {
						t.Errorf("expected temp subdir %q to exist during execution (err=%v)", d, err)
					}
				}
				return "", nil
			},
		}

		out, err := Execute(context.Background(), ExecuteRequest{
			Params:      Params{Dir: t.TempDir(), Packages: "./..."},
			Config:      config.NewDefaultConfig(),
			Runner:      mock,
			SkipMissing: true,
		})
		if err != nil {
			t.Fatalf("expected success, got error: %v (%s)", err, out)
		}
		if capturedRoot == "" {
			t.Fatal("expected isolated temp root to be passed to runner")
		}
		if _, err := os.Stat(capturedRoot); !os.IsNotExist(err) {
			t.Errorf("expected temp root %q to be cleaned up on exit, stat err=%v", capturedRoot, err)
		}
	})

	t.Run("SkipMissing returns SKIPPED without error when binary is absent or disallowed", func(t *testing.T) {
		withStubDiskSpace(t, 10*DefaultMinFreeDiskBytes, nil)
		mockMissing := &mockRunner{lookPaths: map[string]string{toolName: ""}}
		outMissing, errMissing := Execute(context.Background(), ExecuteRequest{
			Params:      Params{Dir: t.TempDir()},
			Config:      config.NewDefaultConfig(),
			Runner:      mockMissing,
			SkipMissing: true,
		})
		if errMissing != nil || !strings.Contains(outMissing, "SKIPPED") {
			t.Fatalf("expected SKIPPED with nil error for missing binary, got err=%v out=%q", errMissing, outMissing)
		}

		cfg := config.NewDefaultConfig()
		cfg.Tools.Selene.Command = "/bin/sh"
		mockDisallowed := &mockRunner{lookPaths: map[string]string{"/bin/sh": "/bin/sh"}}
		outDisallowed, errDisallowed := Execute(context.Background(), ExecuteRequest{
			Params:      Params{Dir: t.TempDir()},
			Config:      cfg,
			Runner:      mockDisallowed,
			SkipMissing: true,
		})
		if errDisallowed != nil || !strings.Contains(outDisallowed, "SKIPPED") {
			t.Fatalf("expected SKIPPED with nil error for disallowed binary, got err=%v out=%q",
				errDisallowed, outDisallowed)
		}
		if len(mockDisallowed.calls) != 0 {
			t.Errorf("expected 0 calls for disallowed binary, got %v", mockDisallowed.calls)
		}
	})
}
