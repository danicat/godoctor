package mcpapp

import (
	"context"
	_ "embed"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// AppResourceURI is the canonical MCP App resource URI for the GoDoctor side pane.
const AppResourceURI = "ui://godoctor/app.html"

const (
	uiExtensionKey  = "io.modelcontextprotocol/ui"
	maxOpenItems    = 100
	maxOpenCoverage = 100
)

//go:embed dist/app.html
var embeddedAppHTML string

// OpenParams are optional parameters accepted by the open_godoctor entrypoint tool.
type OpenParams struct {
	Workspace string `json:"workspace,omitempty" jsonschema:"Optional absolute path to a Go workspace directory"`
	Tab       string `json:"tab,omitempty" jsonschema:"Optional initial tab: gateboard, coverage, or tests"`
	BindToken string `json:"bind_token,omitempty" jsonschema:"Optional single-use token to bind an already-open GoDoctor side pane"`
}

// SnapshotSummary reports total and truncation counts for lean open_godoctor payloads.
type SnapshotSummary struct {
	TotalItems        int  `json:"total_items"`
	TotalCoverage     int  `json:"total_coverage"`
	TruncatedItems    bool `json:"truncated_items,omitempty"`
	TruncatedCoverage bool `json:"truncated_coverage,omitempty"`
}

// SnapshotPayload is returned on instant pane open and after manual runs.
type SnapshotPayload struct {
	WorkspaceDir   string           `json:"workspace_dir"`
	WorkspaceName  string           `json:"workspace_name"`
	NeedsWorkspace bool             `json:"needs_workspace"`
	HasGoMod       bool             `json:"has_go_mod"`
	Worktree       WorktreeInfo     `json:"worktree"`
	InitialTab     string           `json:"initial_tab,omitempty"`
	DirtyPackages  []string         `json:"dirty_packages"`
	State          *UIState         `json:"state"`
	Preferences    Preferences      `json:"preferences"`
	Toolchain      ToolchainSummary `json:"toolchain"`
	Summary        SnapshotSummary  `json:"summary"`
	ActiveJob      *JobSummary      `json:"active_job,omitempty"`
}

// WaitBindParams are parameters for the app-only Connect Workspace rendezvous wait tool.
type WaitBindParams struct {
	BindToken string `json:"bind_token"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
}

// WaitBindPayload is returned by godoctor_ui_wait_bind.
type WaitBindPayload struct {
	Bound    bool             `json:"bound"`
	Snapshot *SnapshotPayload `json:"snapshot,omitempty"`
}

// JobParams are parameters for godoctor_ui_job_status and godoctor_ui_job_cancel.
type JobParams struct {
	Workspace string `json:"workspace"`
	JobID     string `json:"job_id,omitempty"`
}

func hasUICapability(caps *mcp.ClientCapabilities) bool {
	if caps == nil {
		return false
	}
	if caps.Extensions != nil {
		if _, ok := caps.Extensions[uiExtensionKey]; ok {
			return true
		}
	}
	if caps.Experimental != nil {
		if _, ok := caps.Experimental[uiExtensionKey]; ok {
			return true
		}
	}
	return false
}

func requireUICapability(req *mcp.CallToolRequest) error {
	if req == nil || !hasUICapability(req.ClientCapabilities()) {
		return fmt.Errorf("app-only tool requires client capability %q", uiExtensionKey)
	}
	return nil
}

func withUIWorkspace[T any](
	req *mcp.CallToolRequest,
	rawWorkspace string,
	fn func(ws string) (*mcp.CallToolResult, T, error),
) (*mcp.CallToolResult, T, error) {
	var zero T
	if err := requireUICapability(req); err != nil {
		return errResult(err), zero, nil
	}
	ws, err := ResolveWorkspaceDir(rawWorkspace)
	if err != nil {
		return errResult(err), zero, nil
	}
	return fn(ws)
}

// Register wires the GoDoctor MCP App HTML resource, the open_godoctor aux_pane entrypoint,
// and all visibility:["app"] backend RPC tools onto the given MCP server.
func Register(s *mcp.Server, dataDir string) {
	registerWithDeps(s, dataDir, newBindStore(), newJobManager())
}

func registerWithDeps(s *mcp.Server, dataDir string, store *bindStore, jobs *jobManager) {
	// 1. Register ui:// HTML resource
	s.AddResource(&mcp.Resource{
		URI:         AppResourceURI,
		Name:        "GoDoctor Side Pane",
		Description: "Interactive Cat-Verse 4-zone Go engineering triage side pane",
		MIMEType:    "text/html;profile=mcp-app",
		Meta: mcp.Meta{
			"ui": map[string]any{"prefersBorder": false},
		},
	}, func(_ context.Context, _ *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{{
				URI:      AppResourceURI,
				MIMEType: "text/html;profile=mcp-app",
				Text:     embeddedAppHTML,
			}},
		}, nil
	})

	// 2. Register open_godoctor aux_pane entrypoint (all args optional so {} opens unbound)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "open_godoctor",
		Title:       "GoDoctor",
		Description: "Open the GoDoctor side pane for manual Gateboard checks, coverage triage, test & benchmark runs, and toolchain settings.",
		Meta: mcp.Meta{
			"ui": map[string]any{"resourceUri": AppResourceURI},
			"com.google.antigravity/ui": map[string]any{
				"hideFloatingComposer": true,
				"entrypoints": []map[string]any{
					{"type": "aux_pane", "title": "GoDoctor"},
				},
			},
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args OpenParams) (*mcp.CallToolResult, SnapshotPayload, error) {
		rawWS := strings.TrimSpace(args.Workspace)
		rawToken := strings.TrimSpace(args.BindToken)

		if rawWS == "" {
			if rawToken != "" {
				return errResult(fmt.Errorf("workspace is required when bind_token is provided")), SnapshotPayload{}, nil
			}
			unbound := SnapshotPayload{
				WorkspaceDir:   "",
				NeedsWorkspace: true,
				InitialTab:     args.Tab,
				Preferences:    LoadPreferences(dataDir),
				Toolchain:      CheckToolchain(ctx, "", "", false),
			}
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{
					Text: "Opened GoDoctor side pane unbound. Click Connect Workspace in the panel or call open_godoctor with an explicit workspace path to bind a Go repository.",
				}},
			}, unbound, nil
		}

		if rawToken != "" {
			if err := ValidateBindToken(rawToken); err != nil {
				return errResult(err), SnapshotPayload{}, nil
			}
		}

		ws, err := ResolveWorkspaceDir(rawWS)
		if err != nil {
			return errResult(err), SnapshotPayload{}, nil
		}
		snap, err := buildSnapshot(ctx, ws, dataDir, args.Tab, jobs)
		if err != nil {
			return errResult(err), SnapshotPayload{}, nil
		}
		if rawToken != "" {
			if err := store.Fulfill(rawToken, snap); err != nil {
				return errResult(err), SnapshotPayload{}, nil
			}
		}

		lean := leanSnapshot(snap)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{
				Text: fmt.Sprintf("Opened GoDoctor side pane for %s (%s, %d dirty Go packages). Trigger builds or tests manually from the top strip.", lean.WorkspaceName, lean.WorkspaceDir, len(lean.DirtyPackages)),
			}},
		}, lean, nil
	})

	appOnlyMeta := mcp.Meta{
		"ui": map[string]any{"visibility": []string{"app"}},
	}

	// 3. App-only: godoctor_ui_snapshot (instant cached reload with explicit workspace)
	type SnapshotParams struct {
		Workspace string `json:"workspace"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "godoctor_ui_snapshot",
		Title:       "GoDoctor Snapshot",
		Description: "Load full cached GoDoctor UI state, dirty packages, worktree identity, and toolchain summary for an explicit workspace.",
		Meta:        appOnlyMeta,
	}, func(ctx context.Context, req *mcp.CallToolRequest, args SnapshotParams) (*mcp.CallToolResult, SnapshotPayload, error) {
		return withUIWorkspace(req, args.Workspace, func(ws string) (*mcp.CallToolResult, SnapshotPayload, error) {
			snap, err := buildSnapshot(ctx, ws, dataDir, "", jobs)
			if err != nil {
				return errResult(err), SnapshotPayload{}, nil
			}
			return okResult("snapshot loaded"), snap, nil
		})
	})

	// 3b. App-only: godoctor_ui_wait_bind (single-use bounded bind_token rendezvous wait)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "godoctor_ui_wait_bind",
		Title:       "Wait for Workspace Binding",
		Description: "Wait briefly for an agent open_godoctor call carrying a matching single-use bind_token.",
		Meta:        appOnlyMeta,
	}, func(ctx context.Context, req *mcp.CallToolRequest, args WaitBindParams) (*mcp.CallToolResult, WaitBindPayload, error) {
		if err := requireUICapability(req); err != nil {
			return errResult(err), WaitBindPayload{}, nil
		}
		var maxWait time.Duration
		if args.TimeoutMs > 0 {
			maxWait = time.Duration(args.TimeoutMs) * time.Millisecond
		}
		snap, ok, err := store.Wait(ctx, args.BindToken, maxWait)
		if err != nil {
			return errResult(err), WaitBindPayload{}, nil
		}
		if !ok {
			return okResult("not bound yet"), WaitBindPayload{Bound: false}, nil
		}
		return okResult("workspace bound"), WaitBindPayload{Bound: true, Snapshot: &snap}, nil
	})

	// 4. App-only: godoctor_ui_run_build (manual smart_build Gateboard trigger)
	type RunBuildParams struct {
		Workspace string `json:"workspace"`
		Scope     string `json:"scope,omitempty"`      // dirty | all
		CheckOnly *bool  `json:"check_only,omitempty"` // default true
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "godoctor_ui_run_build",
		Title:       "Run GoDoctor Gateboard",
		Description: "Manually run the 7-stage GoDoctor Gateboard pipeline.",
		Meta:        appOnlyMeta,
	}, func(ctx context.Context, req *mcp.CallToolRequest, args RunBuildParams) (*mcp.CallToolResult, SnapshotPayload, error) {
		return withUIWorkspace(req, args.Workspace, func(ws string) (*mcp.CallToolResult, SnapshotPayload, error) {
			st, err := LoadUIState(ws)
			if err != nil {
				return errResult(err), SnapshotPayload{}, nil
			}
			checkOnly := true
			if args.CheckOnly != nil {
				checkOnly = *args.CheckOnly
			}
			scope := args.Scope
			if scope == "" {
				scope = LoadPreferences(dataDir).DefaultScope
			}
			wt := DetectWorktree(ctx, ws)
			repoRoot := ""
			if wt.Kind == "linked" {
				repoRoot = wt.RepoRoot
			}
			run, cov, err := RunGateboard(ctx, ws, repoRoot, GateboardOptions{
				Scope:     scope,
				CheckOnly: checkOnly,
			}, st.Dismissed)
			if err != nil {
				return errResult(err), SnapshotPayload{}, nil
			}
			if _, err := mutateUIState(ws, func(cur *UIState) error {
				cur.LastBuild = run
				if len(cov) > 0 {
					cur.Coverage = cov
				}
				syncDismissedFlags(cur)
				return nil
			}); err != nil {
				return errResult(err), SnapshotPayload{}, nil
			}
			snap, err := buildSnapshot(ctx, ws, dataDir, "", jobs)
			if err != nil {
				return errResult(err), SnapshotPayload{}, nil
			}
			return okResult("gateboard run complete"), snap, nil
		})
	})

	// 5. App-only: godoctor_ui_run_test (manual smart_test trigger with level control)
	type RunTestParams struct {
		Workspace string `json:"workspace"`
		Level     string `json:"level,omitempty"`   // fast | basic | benchmark | complete
		Scope     string `json:"scope,omitempty"`   // dirty | all
		Pattern   string `json:"pattern,omitempty"` // optional -run / -bench regex
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "godoctor_ui_run_test",
		Title:       "Run GoDoctor Tests",
		Description: "Manually run Go tests across fast, basic, benchmark, or complete levels.",
		Meta:        appOnlyMeta,
	}, func(ctx context.Context, req *mcp.CallToolRequest, args RunTestParams) (*mcp.CallToolResult, SnapshotPayload, error) {
		return withUIWorkspace(req, args.Workspace, func(ws string) (*mcp.CallToolResult, SnapshotPayload, error) {
			st, err := LoadUIState(ws)
			if err != nil {
				return errResult(err), SnapshotPayload{}, nil
			}
			prefs := LoadPreferences(dataDir)
			level := strings.ToLower(strings.TrimSpace(args.Level))
			if level == "" {
				level = strings.ToLower(strings.TrimSpace(prefs.DefaultTestLevel))
			}
			if level == "" {
				level = "basic"
			}
			scope := args.Scope
			if scope == "" {
				scope = prefs.DefaultScope
			}
			wt := DetectWorktree(ctx, ws)
			repoRoot := ""
			if wt.Kind == "linked" {
				repoRoot = wt.RepoRoot
			}

			if level == "complete" {
				mu := workspaceRunLock(ws)
				if !mu.TryLock() {
					return errResult(fmt.Errorf("a build, test, or mutation run is already in progress for this workspace")), SnapshotPayload{}, nil
				}
				cfg := loadWorkspaceConfig(ws, repoRoot)
				resolvedScope, pkgs := ResolveScopePackages(ctx, ws, scope)
				dismissedCopy := make(map[string]bool, len(st.Dismissed))
				for k, v := range st.Dismissed {
					dismissedCopy[k] = v
				}

				job, startErr := jobs.Start(ws, "test", "complete", resolvedScope, func(jobCtx context.Context, logf func(string)) (*SnapshotPayload, error) {
					defer mu.Unlock()
					run, cov, runErr := runCompletePipeline(jobCtx, ws, resolvedScope, pkgs, args.Pattern, cfg, dismissedCopy, logf)
					if runErr != nil {
						return nil, runErr
					}
					if _, saveErr := mutateUIState(ws, func(cur *UIState) error {
						cur.LastTest = run
						if len(cov) > 0 {
							cur.Coverage = cov
						}
						syncDismissedFlags(cur)
						return nil
					}); saveErr != nil {
						return nil, saveErr
					}
					finalSnap, snapErr := buildSnapshot(context.Background(), ws, dataDir, "", nil)
					if snapErr != nil {
						return nil, snapErr
					}
					return &finalSnap, nil
				})
				if startErr != nil {
					mu.Unlock()
					return errResult(startErr), SnapshotPayload{}, nil
				}
				snap, snapErr := buildSnapshot(ctx, ws, dataDir, "", jobs)
				if snapErr != nil {
					return errResult(snapErr), SnapshotPayload{}, nil
				}
				if snap.ActiveJob == nil && job != nil {
					snap.ActiveJob = job.JobSummary.cloneSummary()
				}
				return okResult("complete test job started"), snap, nil
			}

			run, cov, err := RunTests(ctx, ws, repoRoot, TestOptions{
				Level:   level,
				Scope:   scope,
				Pattern: args.Pattern,
			}, st)
			if err != nil {
				return errResult(err), SnapshotPayload{}, nil
			}
			if _, err := mutateUIState(ws, func(cur *UIState) error {
				cur.LastTest = run
				if len(cov) > 0 {
					cur.Coverage = cov
				}
				syncDismissedFlags(cur)
				return nil
			}); err != nil {
				return errResult(err), SnapshotPayload{}, nil
			}
			snap, err := buildSnapshot(ctx, ws, dataDir, "", jobs)
			if err != nil {
				return errResult(err), SnapshotPayload{}, nil
			}
			return okResult("test run complete"), snap, nil
		})
	})

	// 6. App-only: godoctor_ui_triage_update (dismiss/restore items or pin benchmark baseline)
	type TriageUpdateParams struct {
		Workspace   string `json:"workspace"`
		Action      string `json:"action"` // dismiss | restore | pin_bench_baseline | clear_bench_baseline
		Fingerprint string `json:"fingerprint,omitempty"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "godoctor_ui_triage_update",
		Title:       "Update GoDoctor Triage State",
		Description: "Persist dismissed findings or pin benchmark baselines in .godoctor/ui-state.json.",
		Meta:        appOnlyMeta,
	}, func(ctx context.Context, req *mcp.CallToolRequest, args TriageUpdateParams) (*mcp.CallToolResult, SnapshotPayload, error) {
		return withUIWorkspace(req, args.Workspace, func(ws string) (*mcp.CallToolResult, SnapshotPayload, error) {
			if _, err := mutateUIState(ws, func(st *UIState) error {
				switch args.Action {
				case "dismiss":
					if args.Fingerprint != "" {
						st.Dismissed[args.Fingerprint] = true
						syncDismissedFlags(st)
					}
				case "restore":
					if args.Fingerprint != "" {
						delete(st.Dismissed, args.Fingerprint)
						syncDismissedFlags(st)
					}
				case "pin_bench_baseline":
					if st.LastTest != nil && len(st.LastTest.Benchmarks) > 0 {
						st.BenchBaseline = make(map[string]BenchResult, len(st.LastTest.Benchmarks))
						for _, b := range st.LastTest.Benchmarks {
							b.DeltaNsPct = nil
							b.DeltaBytesPct = nil
							b.DeltaAllocPct = nil
							st.BenchBaseline[b.Name] = b
						}
						applyBenchDeltas(st.LastTest.Benchmarks, st.BenchBaseline)
					}
				case "clear_bench_baseline":
					st.BenchBaseline = map[string]BenchResult{}
					if st.LastTest != nil && len(st.LastTest.Benchmarks) > 0 {
						applyBenchDeltas(st.LastTest.Benchmarks, nil)
					}
				default:
					return fmt.Errorf("unknown triage action %q", args.Action)
				}
				return nil
			}); err != nil {
				return errResult(err), SnapshotPayload{}, nil
			}
			snap, err := buildSnapshot(ctx, ws, dataDir, "", jobs)
			if err != nil {
				return errResult(err), SnapshotPayload{}, nil
			}
			return okResult("triage updated"), snap, nil
		})
	})

	// 7. App-only: godoctor_ui_settings (3-layer Settings boundary)
	type SettingsParams struct {
		Workspace   string       `json:"workspace,omitempty"`
		Action      string       `json:"action,omitempty"` // get | init_config | save_prefs
		Preferences *Preferences `json:"preferences,omitempty"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "godoctor_ui_settings",
		Title:       "GoDoctor Settings",
		Description: "Read toolchain health, initialize .godoctor.yaml, or save UI preferences.",
		Meta:        appOnlyMeta,
	}, func(ctx context.Context, req *mcp.CallToolRequest, args SettingsParams) (*mcp.CallToolResult, SettingsPayload, error) {
		if err := requireUICapability(req); err != nil {
			return errResult(err), SettingsPayload{}, nil
		}

		ws := ""
		if strings.TrimSpace(args.Workspace) != "" {
			var err error
			ws, err = ResolveWorkspaceDir(args.Workspace)
			if err != nil {
				return errResult(err), SettingsPayload{}, nil
			}
		}

		probeToolchain := true
		switch args.Action {
		case "", "get":
			// Read-only settings fetch; works both bound and unbound.
		case "init_config":
			if ws == "" {
				return errResult(fmt.Errorf("workspace is required for init_config")), SettingsPayload{}, nil
			}
			if _, err := InitWorkspaceConfig(ws); err != nil {
				return errResult(err), SettingsPayload{}, nil
			}
		case "save_prefs":
			probeToolchain = false
			if args.Preferences != nil {
				if err := SavePreferences(dataDir, *args.Preferences); err != nil {
					return errResult(err), SettingsPayload{}, nil
				}
			}
		default:
			return errResult(fmt.Errorf("unknown settings action %q", args.Action)), SettingsPayload{}, nil
		}
		payload := GetSettingsPayload(ctx, ws, dataDir, true, probeToolchain)
		return okResult("settings loaded"), payload, nil
	})

	// 8. App-only: godoctor_ui_job_status (poll background job progress & completion snapshot)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "godoctor_ui_job_status",
		Title:       "GoDoctor Background Job Status",
		Description: "Poll the status, logs, and completion snapshot of an active or recent GoDoctor background job.",
		Meta:        appOnlyMeta,
	}, func(_ context.Context, req *mcp.CallToolRequest, args JobParams) (*mcp.CallToolResult, JobStatus, error) {
		return withUIWorkspace(req, args.Workspace, func(ws string) (*mcp.CallToolResult, JobStatus, error) {
			st, err := jobs.Get(ws, strings.TrimSpace(args.JobID))
			if err != nil {
				return errResult(err), JobStatus{}, nil
			}
			return okResult("job status loaded"), *st, nil
		})
	})

	// 9. App-only: godoctor_ui_job_cancel (cancel active background job)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "godoctor_ui_job_cancel",
		Title:       "Cancel GoDoctor Background Job",
		Description: "Cancel an active GoDoctor background job for the workspace.",
		Meta:        appOnlyMeta,
	}, func(_ context.Context, req *mcp.CallToolRequest, args JobParams) (*mcp.CallToolResult, JobStatus, error) {
		return withUIWorkspace(req, args.Workspace, func(ws string) (*mcp.CallToolResult, JobStatus, error) {
			st, err := jobs.Cancel(ws, strings.TrimSpace(args.JobID))
			if err != nil {
				return errResult(err), JobStatus{}, nil
			}
			return okResult("job cancelled"), *st, nil
		})
	})
}

func buildSnapshot(ctx context.Context, workspaceDir, dataDir, initialTab string, jobs *jobManager) (SnapshotPayload, error) {
	hasMod := HasGoMod(workspaceDir)
	var st *UIState
	var err error
	if hasMod {
		st, err = LoadUIState(workspaceDir)
		if err != nil {
			return SnapshotPayload{}, err
		}
		syncDismissedFlags(st)
	} else {
		st = &UIState{Version: 1, BenchBaseline: map[string]BenchResult{}, Dismissed: map[string]bool{}}
	}

	wt := DetectWorktree(ctx, workspaceDir)
	repoRoot := ""
	if wt.Kind == "linked" {
		repoRoot = wt.RepoRoot
	}

	totalItems := 0
	if st.LastBuild != nil {
		totalItems = len(st.LastBuild.Items)
	}

	var activeJob *JobSummary
	if jobs != nil {
		activeJob = jobs.ActiveForWorkspace(workspaceDir)
	}

	return SnapshotPayload{
		WorkspaceDir:   workspaceDir,
		WorkspaceName:  filepath.Base(workspaceDir),
		NeedsWorkspace: false,
		HasGoMod:       hasMod,
		Worktree:       wt,
		InitialTab:     initialTab,
		DirtyPackages:  DetectDirtyPackages(ctx, workspaceDir),
		State:          st,
		Preferences:    LoadPreferences(dataDir),
		Toolchain:      CheckToolchain(ctx, workspaceDir, repoRoot, false),
		Summary: SnapshotSummary{
			TotalItems:    totalItems,
			TotalCoverage: len(st.Coverage),
		},
		ActiveJob: activeJob,
	}, nil
}

// leanSnapshot returns a shallow-cloned SnapshotPayload with Coverage capped to the 100
// lowest-coverage functions and LastBuild.Items capped to 100 items so open_godoctor
// CallToolResult payloads remain well under the 1 MiB persistence cap.
func leanSnapshot(full SnapshotPayload) SnapshotPayload {
	out := full
	if full.State == nil {
		return out
	}
	stCopy := *full.State
	out.State = &stCopy

	if len(full.State.Coverage) > maxOpenCoverage {
		covCopy := make([]FnCoverage, len(full.State.Coverage))
		copy(covCopy, full.State.Coverage)
		sort.Slice(covCopy, func(i, j int) bool {
			if covCopy[i].CoveragePct == covCopy[j].CoveragePct {
				return covCopy[i].Stmts > covCopy[j].Stmts
			}
			return covCopy[i].CoveragePct < covCopy[j].CoveragePct
		})
		stCopy.Coverage = covCopy[:maxOpenCoverage]
		out.Summary.TotalCoverage = len(full.State.Coverage)
		out.Summary.TruncatedCoverage = true
	}

	if full.State.LastBuild != nil && len(full.State.LastBuild.Items) > maxOpenItems {
		buildCopy := *full.State.LastBuild
		buildCopy.Items = full.State.LastBuild.Items[:maxOpenItems]
		stCopy.LastBuild = &buildCopy
		out.Summary.TotalItems = len(full.State.LastBuild.Items)
		out.Summary.TruncatedItems = true
	}

	return out
}

func syncDismissedFlags(st *UIState) {
	if st == nil {
		return
	}
	if st.LastBuild != nil {
		for i := range st.LastBuild.Items {
			st.LastBuild.Items[i].Dismissed = st.Dismissed[st.LastBuild.Items[i].Fingerprint]
		}
	}
	if st.LastTest != nil {
		for i := range st.LastTest.Mutants {
			st.LastTest.Mutants[i].Dismissed = st.Dismissed[st.LastTest.Mutants[i].Fingerprint]
		}
	}
}

func okResult(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: msg}},
	}
}

func errResult(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
	}
}
