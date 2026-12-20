package mcpapp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/danicat/godoctor/internal/config"
)

// TestOptions configures a manual smart_test execution from Zone 2.
type TestOptions struct {
	Level   string // fast | basic | benchmark | complete
	Scope   string // dirty | all
	Pattern string // optional -run or -bench regex
}

type testCovResult struct {
	Passed   int
	Failed   int
	Skipped  int
	Failures []TestFailure
	ExitCode int
	Coverage []FnCoverage
}

var benchRe = regexp.MustCompile(`^(Benchmark\S+)\s+(\d+)\s+([\d.]+)\s+ns/op(?:\s+([\d.]+)\s+B/op)?(?:\s+([\d.]+)\s+allocs/op)?`)

// runTestWithCoverage executes `go test -json -coverprofile=<tmp>` and returns parsed test counts,
// failures, and Selene-enriched function coverage. Shared by Gateboard and Testbench.
func runTestWithCoverage(ctx context.Context, workspaceDir string, pkgs []string, pattern string, cfg *config.Config) (testCovResult, error) {
	tmpDir, err := os.MkdirTemp("", "godoctor-cov-*")
	if err != nil {
		return testCovResult{}, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	covPath := filepath.Join(tmpDir, "coverage.out")

	args := []string{"test", "-json", "-coverprofile=" + covPath}
	if cfg != nil && (cfg.Features.RaceDetector || cfg.Test.RaceDetector) {
		args = append(args, "-race")
	}
	if pattern != "" {
		args = append(args, "-run", pattern)
	}
	args = append(args, pkgs...)

	out, _, code := runSplit(ctx, workspaceDir, "go", args...)
	passed, failed, skipped, failures := parseGoTestJSON(out)
	res := testCovResult{
		Passed:   passed,
		Failed:   failed,
		Skipped:  skipped,
		Failures: failures,
		ExitCode: code,
	}

	if cov, parseErr := ParseCoverageProfile(workspaceDir, covPath); parseErr == nil {
		EnrichCoverageWithSelene(ctx, workspaceDir, cov)
		res.Coverage = cov
	}
	return res, nil
}

// RunTests executes the requested smart_test level (fast, basic, benchmark, complete) manually.
func RunTests(ctx context.Context, workspaceDir, repoRoot string, opts TestOptions, st *UIState) (*TestRun, []FnCoverage, error) {
	mu := workspaceRunLock(workspaceDir)
	if !mu.TryLock() {
		return nil, nil, fmt.Errorf("a build, test, or mutation run is already in progress for this workspace")
	}
	defer mu.Unlock()

	cfg := loadWorkspaceConfig(workspaceDir, repoRoot)
	level := strings.ToLower(strings.TrimSpace(opts.Level))
	if level == "" {
		level = strings.ToLower(strings.TrimSpace(cfg.Test.DefaultLevel))
	}
	if level == "" {
		level = "basic"
	}
	resolvedScope, pkgs := ResolveScopePackages(ctx, workspaceDir, opts.Scope)
	start := time.Now()

	run := &TestRun{
		Timestamp: time.Now().UTC(),
		Level:     level,
		Scope:     resolvedScope,
		Packages:  pkgs,
	}

	switch level {
	case "fast":
		args := []string{"test", "-json"}
		if cfg.Features.RaceDetector || cfg.Test.RaceDetector {
			args = append(args, "-race")
		}
		if opts.Pattern != "" {
			args = append(args, "-run", opts.Pattern)
		}
		args = append(args, pkgs...)
		out, _, _ := runSplit(ctx, workspaceDir, "go", args...)
		run.Passed, run.Failed, run.Skipped, run.Failures = parseGoTestJSON(out)
		run.DurationMs = time.Since(start).Milliseconds()
		return run, nil, nil

	case "basic":
		res, err := runTestWithCoverage(ctx, workspaceDir, pkgs, opts.Pattern, cfg)
		if err != nil {
			run.DurationMs = time.Since(start).Milliseconds()
			return run, nil, err
		}
		run.Passed, run.Failed, run.Skipped, run.Failures = res.Passed, res.Failed, res.Skipped, res.Failures
		run.DurationMs = time.Since(start).Milliseconds()
		return run, res.Coverage, nil

	case "benchmark":
		benchPat := opts.Pattern
		if benchPat == "" {
			benchPat = cfg.Test.BenchmarkPattern
		}
		if benchPat == "" {
			benchPat = "."
		}
		args := append([]string{"test", "-bench=" + benchPat, "-benchmem", "-run=NONE"}, pkgs...)
		out, errb, code := runSplit(ctx, workspaceDir, "go", args...)
		run.Benchmarks = parseBenchmarks(out, st.BenchBaseline)
		if code != 0 && len(run.Benchmarks) == 0 {
			run.Note = firstLine(errb, "benchmark run failed")
		}
		run.DurationMs = time.Since(start).Milliseconds()
		return run, nil, nil

	case "complete":
		return runCompletePipeline(ctx, workspaceDir, resolvedScope, pkgs, opts.Pattern, cfg, st.Dismissed, nil)

	default:
		return nil, nil, fmt.Errorf("unsupported test level %q (expected fast, basic, benchmark, or complete)", level)
	}
}

// runCompletePipeline runs baseline tests + coverage, syncs .godoctor/testquery.db when tq/testquery
// is installed, and executes Selene mutation testing without artificial 30s/60s timeboxes.
// Callers must hold workspaceRunLock(workspaceDir).
func runCompletePipeline(
	ctx context.Context,
	workspaceDir, resolvedScope string,
	pkgs []string,
	pattern string,
	cfg *config.Config,
	dismissed map[string]bool,
	logf func(string),
) (*TestRun, []FnCoverage, error) {
	emit := func(msg string) {
		if logf != nil {
			logf(msg)
		}
	}

	start := time.Now()
	run := &TestRun{
		Timestamp: time.Now().UTC(),
		Level:     "complete",
		Scope:     resolvedScope,
		Packages:  pkgs,
	}

	emit(fmt.Sprintf("Running baseline tests and coverage for %s...", strings.Join(pkgs, " ")))
	res, err := runTestWithCoverage(ctx, workspaceDir, pkgs, pattern, cfg)
	if err != nil {
		run.DurationMs = time.Since(start).Milliseconds()
		return run, nil, err
	}
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}

	run.Passed, run.Failed, run.Skipped, run.Failures = res.Passed, res.Failed, res.Skipped, res.Failures
	cov := res.Coverage
	emit(fmt.Sprintf("Baseline tests finished: %d passed, %d failed, %d skipped.", run.Passed, run.Failed, run.Skipped))

	if run.Failed > 0 {
		run.Note = "Skipped selene mutation testing because baseline tests failed."
		emit(run.Note)
		run.DurationMs = time.Since(start).Milliseconds()
		return run, cov, nil
	}

	// Sync .godoctor/testquery.db when tq or testquery is available on $PATH.
	if cfg == nil || cfg.Features.TestQuerySync {
		if tqBin := findTestQueryBinary(cfg); tqBin != "" {
			emit("Syncing .godoctor/testquery.db...")
			if syncErr := syncTestQueryDBForWorkspace(ctx, workspaceDir, tqBin, pkgs); syncErr != nil {
				emit(fmt.Sprintf("testquery.db sync warning: %v", syncErr))
			} else {
				emit("Synced .godoctor/testquery.db.")
			}
		}
	}
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}

	seleneBin := "selene"
	if cfg != nil && strings.TrimSpace(cfg.Tools.Selene.Command) != "" {
		seleneBin = strings.TrimSpace(cfg.Tools.Selene.Command)
	}
	if _, lookErr := exec.LookPath(seleneBin); lookErr != nil {
		run.Note = fmt.Sprintf("%s binary not found in PATH; completed basic coverage only.", seleneBin)
		emit(run.Note)
		run.DurationMs = time.Since(start).Milliseconds()
		return run, cov, nil
	}

	emit("Running selene mutation testing...")
	muts, seleneNote := runSeleneJSON(ctx, workspaceDir, seleneBin, pkgs, cfg, dismissed)
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	run.Mutants = muts
	if seleneNote != "" {
		run.Note = seleneNote
		emit(seleneNote)
	}
	overlayMutants(cov, muts)
	run.DurationMs = time.Since(start).Milliseconds()
	return run, cov, nil
}

func findTestQueryBinary(cfg *config.Config) string {
	candidates := []string{}
	if cfg != nil && strings.TrimSpace(cfg.Tools.TestQuery.Command) != "" {
		candidates = append(candidates, strings.TrimSpace(cfg.Tools.TestQuery.Command))
	}
	candidates = append(candidates, "tq", "testquery")
	seen := map[string]bool{}
	for _, bin := range candidates {
		if bin == "" || seen[bin] {
			continue
		}
		seen[bin] = true
		if _, err := exec.LookPath(bin); err == nil {
			return bin
		}
	}
	return ""
}

func syncTestQueryDBForWorkspace(ctx context.Context, workspaceDir, tqBin string, pkgs []string) error {
	relDB := filepath.Join(".godoctor", "testquery.db")
	guard, err := newPathGuard()
	if err != nil {
		return fmt.Errorf("init pathguard: %w", err)
	}
	absDB, err := guard.ResolveWrite(workspaceDir, relDB)
	if err != nil {
		return fmt.Errorf("confine %s: %w", relDB, err)
	}
	if err := os.MkdirAll(filepath.Dir(absDB), 0750); err != nil {
		return fmt.Errorf("create .godoctor dir: %w", err)
	}
	_ = os.Remove(absDB)
	_ = os.Remove(absDB + "-wal")
	_ = os.Remove(absDB + "-shm")

	pkgArg := strings.Join(pkgs, " ")
	if pkgArg == "" {
		pkgArg = "./..."
	}
	_, errb, code := runSplit(ctx, workspaceDir, tqBin, "build", "--pkg", pkgArg, "--output", filepath.ToSlash(relDB))
	if code != 0 {
		return fmt.Errorf("%s", firstLine(errb, fmt.Sprintf("%s build exited with code %d", tqBin, code)))
	}
	return nil
}

func parseGoTestJSON(stdout []byte) (passed, failed, skipped int, failures []TestFailure) {
	outputs := map[string]*strings.Builder{}
	sc := bufio.NewScanner(bytes.NewReader(stdout))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for sc.Scan() {
		var ev struct {
			Action  string  `json:"Action"`
			Package string  `json:"Package"`
			Test    string  `json:"Test"`
			Elapsed float64 `json:"Elapsed"`
			Output  string  `json:"Output"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		if ev.Test == "" {
			continue
		}
		key := ev.Package + "::" + ev.Test
		switch ev.Action {
		case "output":
			b, ok := outputs[key]
			if !ok {
				b = &strings.Builder{}
				outputs[key] = b
			}
			if b.Len() < 1200 {
				b.WriteString(ev.Output)
			}
		case "pass":
			passed++
			delete(outputs, key)
		case "skip":
			skipped++
			delete(outputs, key)
		case "fail":
			failed++
			outText := ""
			if b, ok := outputs[key]; ok {
				outText = strings.TrimSpace(b.String())
			}
			failures = append(failures, TestFailure{
				Package:    ev.Package,
				Test:       ev.Test,
				ElapsedSec: ev.Elapsed,
				Output:     outText,
			})
		}
	}
	return passed, failed, skipped, failures
}

// applyBenchDeltas recomputes (or clears when baseline is empty/nil) percentage deltas on benches.
func applyBenchDeltas(benches []BenchResult, baseline map[string]BenchResult) {
	for i := range benches {
		benches[i].DeltaNsPct = nil
		benches[i].DeltaBytesPct = nil
		benches[i].DeltaAllocPct = nil
		base, ok := baseline[benches[i].Name]
		if !ok {
			continue
		}
		if base.NsPerOp > 0 {
			d := ((benches[i].NsPerOp - base.NsPerOp) / base.NsPerOp) * 100
			benches[i].DeltaNsPct = &d
		}
		if base.BytesPerOp > 0 {
			d := ((benches[i].BytesPerOp - base.BytesPerOp) / base.BytesPerOp) * 100
			benches[i].DeltaBytesPct = &d
		}
		if base.AllocsPerOp > 0 {
			d := ((benches[i].AllocsPerOp - base.AllocsPerOp) / base.AllocsPerOp) * 100
			benches[i].DeltaAllocPct = &d
		}
	}
}

func parseBenchmarks(stdout []byte, baseline map[string]BenchResult) []BenchResult {
	var results []BenchResult
	sc := bufio.NewScanner(bytes.NewReader(stdout))
	for sc.Scan() {
		m := benchRe.FindStringSubmatch(strings.TrimSpace(sc.Text()))
		if len(m) < 4 {
			continue
		}
		iters, _ := strconv.ParseInt(m[2], 10, 64)
		ns, _ := strconv.ParseFloat(m[3], 64)
		var bOp, aOp float64
		if len(m) > 4 && m[4] != "" {
			bOp, _ = strconv.ParseFloat(m[4], 64)
		}
		if len(m) > 5 && m[5] != "" {
			aOp, _ = strconv.ParseFloat(m[5], 64)
		}
		results = append(results, BenchResult{
			Name:        m[1],
			Iterations:  iters,
			NsPerOp:     ns,
			BytesPerOp:  bOp,
			AllocsPerOp: aOp,
		})
	}
	applyBenchDeltas(results, baseline)
	return results
}

// seleneTimeout returns an explicit timeout from workspace .godoctor.yaml if configured > 0,
// or 0 to let Selene run to completion (or until user cancellation).
func seleneTimeout(cfg *config.Config) time.Duration {
	if cfg == nil || cfg.Tools.Selene.Timeout <= 0 || cfg.LoadedFrom == "" {
		return 0
	}
	if cfg.Tools.Selene.Timeout != config.NewDefaultConfig().Tools.Selene.Timeout {
		return cfg.Tools.Selene.Timeout
	}
	data, err := os.ReadFile(cfg.LoadedFrom)
	if err == nil && strings.Contains(string(data), "selene:") && strings.Contains(string(data), "timeout:") {
		return cfg.Tools.Selene.Timeout
	}
	return 0
}

func runSeleneJSON(ctx context.Context, workspaceDir, seleneBin string, pkgs []string, cfg *config.Config, dismissed map[string]bool) ([]TriageItem, string) {
	seleneCtx := ctx
	if timeout := seleneTimeout(cfg); timeout > 0 {
		var cancel context.CancelFunc
		seleneCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	args := []string{"-json"}
	relDB := filepath.Join(".godoctor", "testquery.db")
	if guard, gErr := newPathGuard(); gErr == nil {
		if dbPath, err := guard.ResolveRead(workspaceDir, relDB); err == nil {
			if _, statErr := os.Stat(dbPath); statErr == nil {
				args = append(args, "--db", filepath.ToSlash(relDB))
			}
		}
	}
	args = append(args, pkgs...)

	out, errb, _ := runSplit(seleneCtx, workspaceDir, seleneBin, args...)
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, firstLine(errb, "selene produced no JSON output")
	}
	var report struct {
		Survived  int `json:"survived"`
		Killed    int `json:"killed"`
		Mutations []struct {
			ID           string `json:"id"`
			Mutator      string `json:"mutator"`
			File         string `json:"file"`
			Package      string `json:"package"`
			FunctionName string `json:"function_name"`
			Line         int    `json:"line"`
			Status       string `json:"status"`
		} `json:"mutations"`
	}
	if err := json.Unmarshal(out, &report); err != nil {
		return nil, fmt.Sprintf("selene json parse warning: %v", err)
	}
	var items []TriageItem
	for _, m := range report.Mutations {
		if strings.ToLower(m.Status) != "survived" {
			continue
		}
		file := relSlash(workspaceDir, m.File)
		msg := fmt.Sprintf("Surviving mutant (%s) in %s", m.Mutator, m.FunctionName)
		items = append(items, makeItem("mutant", "warn", m.Package, file, m.Line, m.FunctionName, msg, dismissed))
	}
	return items, fmt.Sprintf("selene: %d killed, %d survived", report.Killed, report.Survived)
}

func overlayMutants(cov []FnCoverage, muts []TriageItem) {
	if len(cov) == 0 || len(muts) == 0 {
		return
	}
	counts := map[string]int{}
	for _, m := range muts {
		counts[m.File+"|"+m.Symbol]++
	}
	for i := range cov {
		if c := counts[cov[i].File+"|"+cov[i].Func]; c > 0 {
			cov[i].MutantsAlive = c
		}
	}
}
