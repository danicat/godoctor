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
)

// GateboardOptions controls a manual smart_build Gateboard run.
type GateboardOptions struct {
	Scope     string // "dirty" | "all"
	CheckOnly bool   // true = non-mutating check-only; false = run autofix stages
}

var (
	golangciVersionRe = regexp.MustCompile(`(?i)version\s+v?(\d+)\.`)
	golangciSemverRe  = regexp.MustCompile(`\bv?(\d+)\.\d+\.\d+\b`)
)

// parseGolangCILintMajor extracts the major version number from `golangci-lint --version` output.
// Returns 2 when the version cannot be determined.
func parseGolangCILintMajor(versionOut string) int {
	for _, re := range []*regexp.Regexp{golangciVersionRe, golangciSemverRe} {
		if m := re.FindStringSubmatch(versionOut); len(m) == 2 {
			if major, err := strconv.Atoi(m[1]); err == nil && major > 0 {
				return major
			}
		}
	}
	return 2
}

// buildGolangCILintArgs returns CLI arguments appropriate for golangci-lint v1.x vs v2+.
func buildGolangCILintArgs(major int, tmpPath string, pkgs []string) []string {
	if major == 1 {
		return append([]string{"run", "--out-format", "json"}, pkgs...)
	}
	return append([]string{"run", "--output.json.path", tmpPath, "--output.text.path", os.DevNull}, pkgs...)
}

// gofmtArgs builds gofmt arguments scoped to dirty .go files when scope == "dirty".
// Returns (args, ok); ok is false when scope == "dirty" and there are zero dirty .go files.
func gofmtArgs(checkOnly bool, scope string, dirtyGoFiles []string) ([]string, bool) {
	flag := "-w"
	if checkOnly {
		flag = "-l"
	}
	if scope == "dirty" {
		if len(dirtyGoFiles) == 0 {
			return nil, false
		}
		args := make([]string, 0, 1+len(dirtyGoFiles))
		args = append(args, flag)
		args = append(args, dirtyGoFiles...)
		return args, true
	}
	return []string{flag, "."}, true
}

// RunGateboard executes the 7-stage pipeline with split stdout/stderr and structured JSON parsing.
// It acquires workspaceRunLock (failing fast if another build/test/mutation run is active) and
// returns both the GateboardRun and freshly parsed function coverage (when the test stage ran).
func RunGateboard(ctx context.Context, workspaceDir, repoRoot string, opts GateboardOptions, dismissed map[string]bool) (*GateboardRun, []FnCoverage, error) {
	mu := workspaceRunLock(workspaceDir)
	if !mu.TryLock() {
		return nil, nil, fmt.Errorf("a build, test, or mutation run is already in progress for this workspace")
	}
	defer mu.Unlock()

	cfg := loadWorkspaceConfig(workspaceDir, repoRoot)
	startAll := time.Now()
	resolvedScope, pkgs := ResolveScopePackages(ctx, workspaceDir, opts.Scope)

	run := &GateboardRun{
		Timestamp: time.Now().UTC(),
		Scope:     resolvedScope,
		CheckOnly: opts.CheckOnly,
		Packages:  pkgs,
	}

	var items []TriageItem

	// 1. Tidy
	t0 := time.Now()
	if !cfg.Features.ModTidy {
		run.Stages = append(run.Stages, StageSummary{Stage: "tidy", Status: "skipped", Note: "disabled by .godoctor.yaml"})
	} else if opts.CheckOnly {
		out, _, code := runSplit(ctx, workspaceDir, "go", "mod", "tidy", "-diff")
		st := StageSummary{Stage: "tidy", DurationMs: time.Since(t0).Milliseconds(), Status: "ok"}
		if len(bytes.TrimSpace(out)) > 0 || code != 0 {
			st.Status = "warn"
			st.Findings = 1
			st.Note = fmt.Sprintf("%d diff lines", bytes.Count(out, []byte("\n")))
			items = append(items, makeItem("tidy", "warn", ".", "go.mod", 1, "", "go.mod / go.sum needs go mod tidy", dismissed))
		}
		run.Stages = append(run.Stages, st)
	} else {
		_, errb, code := runSplit(ctx, workspaceDir, "go", "mod", "tidy")
		st := StageSummary{Stage: "tidy", DurationMs: time.Since(t0).Milliseconds(), Status: "ok", Note: "auto-tidied"}
		if code != 0 {
			st.Status = "fail"
			st.Findings = 1
			items = append(items, makeItem("tidy", "error", ".", "go.mod", 1, "", firstLine(errb, "go mod tidy failed"), dismissed))
		}
		run.Stages = append(run.Stages, st)
	}

	// 2. Modernize
	t0 = time.Now()
	modBin := cfg.Tools.Modernize.Command
	if modBin == "" {
		modBin = "modernize"
	}
	if !cfg.Features.ModernizeCheck || cfg.Tools.Modernize.Disabled {
		run.Stages = append(run.Stages, StageSummary{Stage: "modernize", Status: "skipped", Note: "disabled by .godoctor.yaml"})
	} else if _, err := exec.LookPath(modBin); err != nil {
		run.Stages = append(run.Stages, StageSummary{Stage: "modernize", Status: "skipped", Note: modBin + " not in PATH"})
	} else {
		args := append([]string{"-json"}, pkgs...)
		if !opts.CheckOnly {
			args = append([]string{"-fix"}, pkgs...)
		}
		out, _, code := runSplit(ctx, workspaceDir, modBin, args...)
		st := StageSummary{Stage: "modernize", DurationMs: time.Since(t0).Milliseconds(), Status: "ok"}
		if opts.CheckOnly {
			modItems := parseModernizeJSON(workspaceDir, out, dismissed)
			st.Findings = len(modItems)
			if len(modItems) > 0 {
				st.Status = "warn"
				items = append(items, modItems...)
			}
		} else if code != 0 && code != 3 {
			st.Status = "warn"
			st.Note = fmt.Sprintf("exit %d", code)
		} else if code == 3 {
			st.Note = "auto-fixed"
		}
		run.Stages = append(run.Stages, st)
	}

	// 3. Format (gofmt)
	t0 = time.Now()
	if !cfg.Features.FormatOnBuild {
		run.Stages = append(run.Stages, StageSummary{Stage: "gofmt", Status: "skipped", Note: "disabled by .godoctor.yaml"})
	} else {
		var dirtyFiles []string
		if opts.Scope == "dirty" {
			dirtyFiles = DetectDirtyGoFiles(ctx, workspaceDir)
		}
		fmtArgs, shouldRun := gofmtArgs(opts.CheckOnly, opts.Scope, dirtyFiles)
		if !shouldRun {
			run.Stages = append(run.Stages, StageSummary{Stage: "gofmt", Status: "skipped", Note: "no dirty .go files"})
		} else if opts.CheckOnly {
			out, _, code := runSplit(ctx, workspaceDir, "gofmt", fmtArgs...)
			st := StageSummary{Stage: "gofmt", DurationMs: time.Since(t0).Milliseconds(), Status: "ok"}
			for _, raw := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				f := strings.TrimSpace(raw)
				if f == "" {
					continue
				}
				st.Findings++
				items = append(items, makeItem("gofmt", "warn", dirPkg(f), f, 1, "", "file needs gofmt", dismissed))
			}
			if st.Findings > 0 || code != 0 {
				st.Status = "warn"
			}
			run.Stages = append(run.Stages, st)
		} else {
			_, errb, code := runSplit(ctx, workspaceDir, "gofmt", fmtArgs...)
			st := StageSummary{Stage: "gofmt", DurationMs: time.Since(t0).Milliseconds(), Status: "ok", Note: "formatted"}
			if code != 0 {
				st.Status = "fail"
				st.Findings = 1
				items = append(items, makeItem("gofmt", "error", ".", ".", 1, "", firstLine(errb, "gofmt failed"), dismissed))
			}
			run.Stages = append(run.Stages, st)
		}
	}

	// 4. Build (go build -json)
	t0 = time.Now()
	buildArgs := []string{"build", "-json"}
	if cfg.Build.Race {
		buildArgs = append(buildArgs, "-race")
	}
	if cfg.Build.Trimpath {
		buildArgs = append(buildArgs, "-trimpath")
	}
	if len(cfg.Build.Tags) > 0 {
		buildArgs = append(buildArgs, "-tags", strings.Join(cfg.Build.Tags, ","))
	}
	buildArgs = append(buildArgs, pkgs...)
	out, errb, code := runSplit(ctx, workspaceDir, "go", buildArgs...)
	buildItems := parseGoBuildJSON(workspaceDir, out, errb, code, dismissed)
	buildSt := StageSummary{
		Stage:      "build",
		DurationMs: time.Since(t0).Milliseconds(),
		Status:     "ok",
		Findings:   len(buildItems),
	}
	if code != 0 || len(buildItems) > 0 {
		buildSt.Status = "fail"
		items = append(items, buildItems...)
	}
	run.Stages = append(run.Stages, buildSt)

	// If build failed to compile, Test/Lint/Deadcode cannot type-check cleanly; mark skipped.
	if buildSt.Status == "fail" {
		run.Stages = append(run.Stages,
			StageSummary{Stage: "test", Status: "skipped", Note: "blocked by build failure"},
			StageSummary{Stage: "lint", Status: "skipped", Note: "blocked by build failure"},
			StageSummary{Stage: "deadcode", Status: "skipped", Note: "blocked by build failure"},
		)
		run.Items = items
		run.DurationMs = time.Since(startAll).Milliseconds()
		return run, nil, nil
	}

	// 5. Test (go test -json -coverprofile=<tmp>)
	t0 = time.Now()
	var fnCov []FnCoverage
	testRes, testErr := runTestWithCoverage(ctx, workspaceDir, pkgs, "", cfg)
	testSt := StageSummary{
		Stage:      "test",
		DurationMs: time.Since(t0).Milliseconds(),
		Status:     "ok",
		Findings:   testRes.Failed,
		Note:       fmt.Sprintf("%d pass, %d fail, %d skip", testRes.Passed, testRes.Failed, testRes.Skipped),
	}
	if testErr != nil {
		testSt.Status = "fail"
		testSt.Note = testErr.Error()
	} else if testRes.ExitCode != 0 || testRes.Failed > 0 {
		testSt.Status = "fail"
		for _, fl := range testRes.Failures {
			items = append(items, makeItem("test", "error", fl.Package, "", 0, fl.Test, firstLine([]byte(fl.Output), fl.Test+" failed"), dismissed))
		}
	}
	run.Stages = append(run.Stages, testSt)
	fnCov = testRes.Coverage

	// 6. Lint (golangci-lint v1/v2 auto-detected)
	t0 = time.Now()
	lintBin := cfg.Tools.GolangCILint.Command
	if lintBin == "" {
		lintBin = "golangci-lint"
	}
	if cfg.Tools.GolangCILint.Disabled {
		run.Stages = append(run.Stages, StageSummary{Stage: "lint", Status: "skipped", Note: "disabled by .godoctor.yaml"})
	} else if _, err := exec.LookPath(lintBin); err != nil {
		run.Stages = append(run.Stages, StageSummary{Stage: "lint", Status: "skipped", Note: lintBin + " not in PATH"})
	} else {
		lintItems, lintErr := runGolangCILintJSON(ctx, workspaceDir, lintBin, pkgs, dismissed)
		st := StageSummary{
			Stage:      "lint",
			DurationMs: time.Since(t0).Milliseconds(),
			Status:     "ok",
			Findings:   len(lintItems),
		}
		if lintErr != nil {
			st.Status = "warn"
			st.Note = lintErr.Error()
		} else if len(lintItems) > 0 {
			st.Status = "warn"
			items = append(items, lintItems...)
		}
		run.Stages = append(run.Stages, st)
	}

	// 7. Deadcode (deadcode -json)
	t0 = time.Now()
	deadBin := cfg.Tools.Deadcode.Command
	if deadBin == "" {
		deadBin = "deadcode"
	}
	if !cfg.Features.DeadcodeCheck || cfg.Tools.Deadcode.Disabled {
		run.Stages = append(run.Stages, StageSummary{Stage: "deadcode", Status: "skipped", Note: "disabled by .godoctor.yaml"})
	} else if _, err := exec.LookPath(deadBin); err != nil {
		run.Stages = append(run.Stages, StageSummary{Stage: "deadcode", Status: "skipped", Note: deadBin + " not in PATH"})
	} else {
		deadArgs := append([]string{"-json"}, pkgs...)
		out, _, _ := runSplit(ctx, workspaceDir, deadBin, deadArgs...)
		deadItems := parseDeadcodeJSON(workspaceDir, out, dismissed)
		st := StageSummary{
			Stage:      "deadcode",
			DurationMs: time.Since(t0).Milliseconds(),
			Status:     "ok",
			Findings:   len(deadItems),
		}
		if len(deadItems) > 0 {
			st.Status = "warn"
			items = append(items, deadItems...)
			markDeadCoverage(fnCov, deadItems)
		}
		run.Stages = append(run.Stages, st)
	}

	run.Items = items
	run.DurationMs = time.Since(startAll).Milliseconds()
	return run, fnCov, nil
}

func runGolangCILintJSON(ctx context.Context, workspaceDir, binName string, pkgs []string, dismissed map[string]bool) ([]TriageItem, error) {
	verOut, verErr, _ := runSplit(ctx, workspaceDir, binName, "--version")
	major := parseGolangCILintMajor(string(verOut) + "\n" + string(verErr))

	if major == 1 {
		args := buildGolangCILintArgs(1, "", pkgs)
		stdout, errb, _ := runSplit(ctx, workspaceDir, binName, args...)
		if len(bytes.TrimSpace(stdout)) == 0 {
			if len(bytes.TrimSpace(errb)) > 0 {
				return nil, fmt.Errorf("%s", firstLine(errb, "golangci-lint error"))
			}
			return nil, nil
		}
		return parseGolangCILintJSON(stdout, dismissed)
	}

	tmpFile, err := os.CreateTemp("", "godoctor-lint-*.json")
	if err != nil {
		return nil, err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer func() { _ = os.Remove(tmpPath) }()

	args := buildGolangCILintArgs(major, tmpPath, pkgs)
	_, errb, _ := runSplit(ctx, workspaceDir, binName, args...)

	raw, err := os.ReadFile(tmpPath)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		if len(bytes.TrimSpace(errb)) > 0 {
			return nil, fmt.Errorf("%s", firstLine(errb, "golangci-lint error"))
		}
		return nil, nil
	}
	return parseGolangCILintJSON(raw, dismissed)
}

func parseGolangCILintJSON(raw []byte, dismissed map[string]bool) ([]TriageItem, error) {
	var report struct {
		Issues []struct {
			FromLinter string `json:"FromLinter"`
			Text       string `json:"Text"`
			Pos        struct {
				Filename string `json:"Filename"`
				Line     int    `json:"Line"`
			} `json:"Pos"`
		} `json:"Issues"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		return nil, fmt.Errorf("parse golangci-lint json: %w", err)
	}

	items := make([]TriageItem, 0, len(report.Issues))
	for _, iss := range report.Issues {
		file := filepath.ToSlash(iss.Pos.Filename)
		msg := fmt.Sprintf("[%s] %s", iss.FromLinter, iss.Text)
		items = append(items, makeItem("lint", "warn", dirPkg(file), file, iss.Pos.Line, iss.FromLinter, msg, dismissed))
	}
	return items, nil
}

func parseModernizeJSON(workspaceDir string, raw []byte, dismissed map[string]bool) []TriageItem {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var root map[string]map[string][]struct {
		Posn    string `json:"posn"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil
	}
	var items []TriageItem
	for pkg, analyzers := range root {
		for analyzer, diags := range analyzers {
			for _, d := range diags {
				file, line := parsePosn(workspaceDir, d.Posn)
				msg := fmt.Sprintf("[%s] %s", analyzer, d.Message)
				items = append(items, makeItem("modernize", "warn", pkg, file, line, analyzer, msg, dismissed))
			}
		}
	}
	return items
}

func parseGoBuildJSON(workspaceDir string, stdout, stderr []byte, code int, dismissed map[string]bool) []TriageItem {
	var items []TriageItem
	sc := bufio.NewScanner(bytes.NewReader(stdout))
	for sc.Scan() {
		var ev struct {
			ImportPath string `json:"ImportPath"`
			Action     string `json:"Action"`
			Output     string `json:"Output"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		if ev.Action == "build-output" && strings.TrimSpace(ev.Output) != "" {
			for _, line := range strings.Split(strings.TrimSpace(ev.Output), "\n") {
				if strings.HasPrefix(line, "# ") || strings.TrimSpace(line) == "" {
					continue
				}
				file, lineNum, msg := splitFileLineMsg(workspaceDir, line)
				items = append(items, makeItem("build", "error", ev.ImportPath, file, lineNum, "", msg, dismissed))
			}
		}
	}
	if code != 0 && len(items) == 0 && len(bytes.TrimSpace(stderr)) > 0 {
		items = append(items, makeItem("build", "error", ".", ".", 0, "", firstLine(stderr, "go build failed"), dismissed))
	}
	return items
}

func parseDeadcodeJSON(workspaceDir string, raw []byte, dismissed map[string]bool) []TriageItem {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var pkgs []struct {
		Path  string `json:"Path"`
		Funcs []struct {
			Name     string `json:"Name"`
			Position struct {
				File string `json:"File"`
				Line int    `json:"Line"`
			} `json:"Position"`
		} `json:"Funcs"`
	}
	if err := json.Unmarshal(raw, &pkgs); err != nil {
		return nil
	}
	var items []TriageItem
	for _, p := range pkgs {
		for _, fn := range p.Funcs {
			file := relSlash(workspaceDir, fn.Position.File)
			items = append(items, makeItem("deadcode", "warn", p.Path, file, fn.Position.Line, fn.Name, "unreachable function: "+fn.Name, dismissed))
		}
	}
	return items
}

func markDeadCoverage(cov []FnCoverage, deadItems []TriageItem) {
	if len(cov) == 0 || len(deadItems) == 0 {
		return
	}
	deadMap := map[string]bool{}
	for _, d := range deadItems {
		deadMap[d.File+"|"+d.Symbol] = true
	}
	for i := range cov {
		if deadMap[cov[i].File+"|"+cov[i].Func] {
			cov[i].Dead = true
		}
	}
}

func makeItem(stage, severity, pkg, file string, line int, symbol, message string, dismissed map[string]bool) TriageItem {
	fp := MakeFingerprint(stage, file, line, symbol, message)
	return TriageItem{
		Fingerprint: fp,
		Stage:       stage,
		Severity:    severity,
		Package:     pkg,
		File:        file,
		Line:        line,
		Symbol:      symbol,
		Message:     strings.TrimSpace(message),
		Dismissed:   dismissed != nil && dismissed[fp],
	}
}

func parsePosn(workspaceDir, posn string) (string, int) {
	parts := strings.Split(posn, ":")
	if len(parts) >= 2 {
		line, _ := strconv.Atoi(parts[1])
		return relSlash(workspaceDir, parts[0]), line
	}
	return relSlash(workspaceDir, posn), 0
}

func splitFileLineMsg(workspaceDir, line string) (string, int, string) {
	parts := strings.SplitN(line, ":", 4)
	if len(parts) >= 3 {
		if n, err := strconv.Atoi(strings.TrimSpace(parts[1])); err == nil {
			msg := parts[2]
			if len(parts) == 4 {
				msg = parts[3]
			}
			return relSlash(workspaceDir, parts[0]), n, strings.TrimSpace(msg)
		}
	}
	return "", 0, strings.TrimSpace(line)
}

func relSlash(workspaceDir, path string) string {
	if path == "" {
		return ""
	}
	if rel, err := filepath.Rel(workspaceDir, path); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(path)
}

func dirPkg(file string) string {
	d := filepath.ToSlash(filepath.Dir(file))
	if d == "." || d == "" {
		return "."
	}
	return "./" + d
}

func firstLine(b []byte, fallback string) string {
	for _, l := range strings.Split(string(b), "\n") {
		if s := strings.TrimSpace(l); s != "" {
			return s
		}
	}
	return fallback
}
