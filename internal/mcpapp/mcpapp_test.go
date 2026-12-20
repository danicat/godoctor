package mcpapp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danicat/godoctor/internal/config"
	"github.com/danicat/mcp-app-kit/bind"
	"github.com/danicat/mcp-app-kit/jobs"
	"github.com/danicat/mcp-app-kit/mcpui"
	"github.com/danicat/mcp-app-kit/worktree"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func connectTestClient(t *testing.T, srv *mcp.Server, caps *mcp.ClientCapabilities) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("server connect: %v", err)
	}
	var opts *mcp.ClientOptions
	if caps != nil {
		opts = &mcp.ClientOptions{Capabilities: caps}
	}
	cli := mcp.NewClient(&mcp.Implementation{Name: "host-test", Version: "0.0.1"}, opts)
	cs, err := cli.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func uiClientCaps() *mcp.ClientCapabilities {
	caps := &mcp.ClientCapabilities{}
	caps.AddExtension(mcpui.UIExtensionID, map[string]any{})
	return caps
}

func decodeStructured[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal structured content into %T: %v (raw=%s)", out, err, string(raw))
	}
	return out
}

func TestRegisterWireCompliance(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ws := t.TempDir()

	srv := mcp.NewServer(&mcp.Implementation{Name: "godoctor-test", Version: "0.0.1"}, nil)
	Register(srv, dataDir)
	cs := connectTestClient(t, srv, uiClientCaps())

	// 1. Verify resource ui://godoctor/app.html
	res, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: AppResourceURI})
	if err != nil {
		t.Fatalf("ReadResource: %v", err)
	}
	if len(res.Contents) != 1 || res.Contents[0].MIMEType != "text/html;profile=mcp-app" {
		t.Fatalf("unexpected resource contents: %+v", res.Contents)
	}

	// 2. Verify tools list includes open_godoctor with hideFloatingComposer:true,
	//    includes godoctor_ui_wait_bind, godoctor_ui_job_status, godoctor_ui_job_cancel,
	//    excludes godoctor_ui_browse_dirs, and has 8 app-only tools.
	list, err := cs.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	foundOpen := false
	foundWaitBind := false
	foundJobStatus := false
	foundJobCancel := false
	appOnlyCount := 0
	for _, tool := range list.Tools {
		switch tool.Name {
		case "godoctor_ui_browse_dirs":
			t.Fatalf("godoctor_ui_browse_dirs must be removed")
		case "godoctor_ui_wait_bind":
			foundWaitBind = true
		case "godoctor_ui_job_status":
			foundJobStatus = true
		case "godoctor_ui_job_cancel":
			foundJobCancel = true
		case "open_godoctor":
			foundOpen = true
			agMeta, ok := tool.Meta["com.google.antigravity/ui"].(map[string]any)
			if !ok {
				t.Fatalf("open_godoctor missing com.google.antigravity/ui meta: %+v", tool.Meta)
			}
			eps, ok := agMeta["entrypoints"].([]any)
			if !ok || len(eps) != 1 {
				t.Fatalf("open_godoctor missing entrypoints: %+v", agMeta)
			}
			ep0, ok := eps[0].(map[string]any)
			if !ok {
				t.Fatalf("open_godoctor entrypoint[0] invalid: %+v", eps[0])
			}
			if ep0["type"] != "aux_pane" || ep0["title"] != "GoDoctor" {
				t.Fatalf("open_godoctor unexpected entrypoint: %+v", ep0)
			}
			if hide, ok := ep0["hideFloatingComposer"].(bool); !ok || !hide {
				t.Fatalf("open_godoctor entrypoint missing hideFloatingComposer=true: %+v", ep0)
			}
		}
		if uiMeta, ok := tool.Meta["ui"].(map[string]any); ok {
			if vis, ok := uiMeta["visibility"].([]any); ok && len(vis) == 1 && vis[0] == "app" {
				appOnlyCount++
			}
		}
	}
	if !foundOpen || !foundWaitBind || !foundJobStatus || !foundJobCancel {
		t.Fatalf("missing expected tools: open=%v waitBind=%v jobStatus=%v jobCancel=%v",
			foundOpen, foundWaitBind, foundJobStatus, foundJobCancel)
	}
	if appOnlyCount != 8 {
		t.Fatalf("expected 8 app-only tools, got %d", appOnlyCount)
	}

	// 3. Verify open_godoctor({}) returns unbound snapshot with needs_workspace=true and empty workspace_dir.
	unboundRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_godoctor",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("CallTool open_godoctor({}): %v", err)
	}
	if unboundRes.IsError || unboundRes.StructuredContent == nil {
		t.Fatalf("unexpected open_godoctor({}) result: %+v", unboundRes)
	}
	unbound := decodeStructured[SnapshotPayload](t, unboundRes)
	if !unbound.NeedsWorkspace || unbound.WorkspaceDir != "" {
		t.Fatalf("expected needs_workspace=true and empty workspace_dir, got %+v", unbound)
	}

	// 4. Verify open_godoctor with explicit workspace binds cleanly and caps lean payload.
	_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/big\n\ngo 1.26.0\n"), 0600)
	bigState := &UIState{
		Version:       1,
		BenchBaseline: map[string]BenchResult{},
		Dismissed:     map[string]bool{},
		LastBuild:     &GateboardRun{Items: make([]TriageItem, 135)},
		Coverage:      make([]FnCoverage, 140),
	}
	for i := range bigState.LastBuild.Items {
		bigState.LastBuild.Items[i] = TriageItem{Fingerprint: fmt.Sprintf("fp-%d", i), Stage: "lint", Message: "msg"}
	}
	for i := range bigState.Coverage {
		// Deliberately store descending coverage so leanSnapshot must select lowest 100.
		bigState.Coverage[i] = FnCoverage{
			Func:        fmt.Sprintf("Fn%03d", i),
			Stmts:       10,
			CoveragePct: float64(140-i) * 0.5,
		}
	}
	if err := SaveUIState(ws, bigState); err != nil {
		t.Fatalf("SaveUIState bigState: %v", err)
	}

	boundRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_godoctor",
		Arguments: map[string]any{"workspace": ws},
	})
	if err != nil {
		t.Fatalf("CallTool open_godoctor(ws): %v", err)
	}
	if boundRes.IsError || boundRes.StructuredContent == nil {
		t.Fatalf("unexpected open_godoctor(ws) result: %+v", boundRes)
	}
	bound := decodeStructured[SnapshotPayload](t, boundRes)
	if bound.NeedsWorkspace || bound.WorkspaceDir == "" {
		t.Fatalf("expected bound workspace, got %+v", bound)
	}
	if len(bound.State.Coverage) != maxOpenCoverage || !bound.Summary.TruncatedCoverage || bound.Summary.TotalCoverage != 140 {
		t.Fatalf("expected lean coverage capped to %d (total 140), got len=%d summary=%+v", maxOpenCoverage, len(bound.State.Coverage), bound.Summary)
	}
	if bound.State.Coverage[0].CoveragePct > bound.State.Coverage[len(bound.State.Coverage)-1].CoveragePct {
		t.Fatalf("expected lowest coverage functions first")
	}
	if len(bound.State.LastBuild.Items) != maxOpenItems || !bound.Summary.TruncatedItems || bound.Summary.TotalItems != 135 {
		t.Fatalf("expected lean items capped to %d (total 135), got len=%d summary=%+v", maxOpenItems, len(bound.State.LastBuild.Items), bound.Summary)
	}

	// 5. Verify godoctor_ui_snapshot returns full un-truncated lists and rejects empty workspace.
	fullRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "godoctor_ui_snapshot",
		Arguments: map[string]any{"workspace": ws},
	})
	if err != nil || fullRes.IsError {
		t.Fatalf("godoctor_ui_snapshot failed: res=%+v err=%v", fullRes, err)
	}
	full := decodeStructured[SnapshotPayload](t, fullRes)
	if len(full.State.Coverage) != 140 || len(full.State.LastBuild.Items) != 135 {
		t.Fatalf("expected full snapshot lists, got cov=%d items=%d", len(full.State.Coverage), len(full.State.LastBuild.Items))
	}

	emptyWSRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "godoctor_ui_snapshot",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("godoctor_ui_snapshot empty call error: %v", err)
	}
	if !emptyWSRes.IsError {
		t.Fatalf("expected godoctor_ui_snapshot with empty workspace to return IsError=true")
	}

	// 6. Verify godoctor_ui_settings allows unbound get, rejects unbound init_config,
	//    and skips live toolchain probe on save_prefs.
	unboundSettings, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "godoctor_ui_settings",
		Arguments: map[string]any{"action": "get"},
	})
	if err != nil || unboundSettings.IsError {
		t.Fatalf("unbound settings get should succeed: res=%+v err=%v", unboundSettings, err)
	}
	sp := decodeStructured[SettingsPayload](t, unboundSettings)
	if sp.WorkspaceDir != "" || sp.PreferencesPath == "" || sp.Toolchain.TotalCount == 0 {
		t.Fatalf("unexpected unbound settings payload: %+v", sp)
	}

	savePrefsRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "godoctor_ui_settings",
		Arguments: map[string]any{
			"action": "save_prefs",
			"preferences": map[string]any{
				"default_test_level": "fast",
				"default_scope":      "all",
				"check_only_build":   false,
				"compact_cards":      true,
			},
		},
	})
	if err != nil || savePrefsRes.IsError {
		t.Fatalf("save_prefs failed: res=%+v err=%v", savePrefsRes, err)
	}
	savedSP := decodeStructured[SettingsPayload](t, savePrefsRes)
	if savedSP.Toolchain.TotalCount != 0 || len(savedSP.Toolchain.Tools) != 0 {
		t.Fatalf("expected save_prefs to skip live toolchain probe, got %+v", savedSP.Toolchain)
	}
	if savedSP.Preferences.DefaultTestLevel != "fast" || !savedSP.Preferences.CompactCards {
		t.Fatalf("expected saved preferences to round-trip, got %+v", savedSP.Preferences)
	}

	badInit, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "godoctor_ui_settings",
		Arguments: map[string]any{"action": "init_config"},
	})
	if err != nil {
		t.Fatalf("unbound init_config call err: %v", err)
	}
	if !badInit.IsError {
		t.Fatalf("expected init_config with empty workspace to return IsError=true")
	}
}

func TestAppOnlyToolsRejectNonUIClient(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ws := t.TempDir()

	srv := mcp.NewServer(&mcp.Implementation{Name: "godoctor-test", Version: "0.0.1"}, nil)
	Register(srv, dataDir)
	// Connect client WITHOUT io.modelcontextprotocol/ui capability.
	cs := connectTestClient(t, srv, &mcp.ClientCapabilities{})

	appTools := []struct {
		name string
		args map[string]any
	}{
		{"godoctor_ui_snapshot", map[string]any{"workspace": ws}},
		{"godoctor_ui_wait_bind", map[string]any{"bind_token": "valid_token_123456789012"}},
		{"godoctor_ui_run_build", map[string]any{"workspace": ws}},
		{"godoctor_ui_run_test", map[string]any{"workspace": ws}},
		{"godoctor_ui_triage_update", map[string]any{"workspace": ws, "action": "clear_bench_baseline"}},
		{"godoctor_ui_settings", map[string]any{"action": "get"}},
		{"godoctor_ui_job_status", map[string]any{"workspace": ws, "job_id": "job-1"}},
		{"godoctor_ui_job_cancel", map[string]any{"workspace": ws, "job_id": "job-1"}},
	}

	for _, tc := range appTools {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name:      tc.name,
			Arguments: tc.args,
		})
		if err != nil {
			t.Fatalf("%s returned transport error: %v", tc.name, err)
		}
		if !res.IsError {
			t.Fatalf("%s allowed non-UI client; expected IsError=true", tc.name)
		}
	}

	// Verify Experimental["io.modelcontextprotocol/ui"] is also accepted.
	expCaps := &mcp.ClientCapabilities{
		Experimental: map[string]any{mcpui.UIExtensionID: map[string]any{}},
	}
	csExp := connectTestClient(t, srv, expCaps)
	res, err := csExp.CallTool(ctx, &mcp.CallToolParams{
		Name:      "godoctor_ui_settings",
		Arguments: map[string]any{"action": "get"},
	})
	if err != nil || res.IsError {
		t.Fatalf("expected Experimental UI capability to pass, got res=%+v err=%v", res, err)
	}
}

func TestBindTokenRendezvous(t *testing.T) {
	ctx := context.Background()

	// 1. Token validation (kit MinTokenLen == 24, MaxTokenLen == 64)
	invalidTokens := []string{
		"",
		strings.Repeat("a", bind.MinTokenLen-1),
		strings.Repeat("a", bind.MaxTokenLen+1),
		"valid_length_with space 1234",
		"valid_length_with/slash_1234",
		"valid_length_with.dot___1234",
	}
	for _, tok := range invalidTokens {
		if err := bind.ValidateToken(tok); err == nil {
			t.Fatalf("expected invalid token %q to be rejected", tok)
		}
	}
	validTok := "AbCdEf0123456789_-abcdef"
	if err := bind.ValidateToken(validTok); err != nil {
		t.Fatalf("expected valid token %q to pass: %v", validTok, err)
	}

	// 2. Pre-fulfilled order + single-use deletion
	store := bind.NewStore[SnapshotPayload](bind.Options{
		MaxWait: 200 * time.Millisecond,
	})

	want := SnapshotPayload{WorkspaceDir: "/tmp/demo", WorkspaceName: "demo"}
	if err := store.Fulfill(validTok, want); err != nil {
		t.Fatalf("Fulfill: %v", err)
	}
	got, ok, err := store.Wait(ctx, validTok, 50*time.Millisecond)
	if err != nil || !ok || got.WorkspaceDir != want.WorkspaceDir {
		t.Fatalf("pre-fulfilled Wait failed: got=%+v ok=%v err=%v", got, ok, err)
	}
	// Second Wait must NOT succeed (strictly single-use).
	_, ok2, err2 := store.Wait(ctx, validTok, 50*time.Millisecond)
	if err2 != nil || ok2 {
		t.Fatalf("expected single-use deletion on second Wait, got ok=%v err=%v", ok2, err2)
	}

	// 3. Waiter-first order (wakes immediately on Fulfill)
	tok2 := "WaiterFirstToken_00000001"
	type waitRes struct {
		snap SnapshotPayload
		ok   bool
		err  error
	}
	done := make(chan waitRes, 1)
	go func() {
		s, ok, err := store.Wait(ctx, tok2, 200*time.Millisecond)
		done <- waitRes{s, ok, err}
	}()
	time.Sleep(20 * time.Millisecond)
	startWake := time.Now()
	if err := store.Fulfill(tok2, SnapshotPayload{WorkspaceDir: "/tmp/woke"}); err != nil {
		t.Fatalf("Fulfill waiter-first: %v", err)
	}
	wr := <-done
	if wr.err != nil || !wr.ok || wr.snap.WorkspaceDir != "/tmp/woke" {
		t.Fatalf("waiter-first Wait failed: %+v", wr)
	}
	if time.Since(startWake) > 100*time.Millisecond {
		t.Fatalf("waiter did not wake promptly: %v", time.Since(startWake))
	}

	// 4. Capacity eviction (earliest-expiring slot evicted first)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	smallStore := bind.NewStore[SnapshotPayload](bind.Options{
		MaxEntries: 2,
		MaxWait:    50 * time.Millisecond,
		Clock:      func() time.Time { return now },
	})
	tokFirst := "token_earliest_000000001"
	tokSecond := "token_second_00000000002"
	tokThird := "token_third_000000000003"
	_ = smallStore.Fulfill(tokFirst, SnapshotPayload{WorkspaceName: "first"})
	now = now.Add(10 * time.Second)
	_ = smallStore.Fulfill(tokSecond, SnapshotPayload{WorkspaceName: "second"})
	now = now.Add(10 * time.Second)
	_ = smallStore.Fulfill(tokThird, SnapshotPayload{WorkspaceName: "third"})

	if got, ok, _ := smallStore.Wait(ctx, tokSecond, 20*time.Millisecond); !ok || got.WorkspaceName != "second" {
		t.Fatalf("expected second token to survive eviction: ok=%v got=%+v", ok, got)
	}
	if got, ok, _ := smallStore.Wait(ctx, tokThird, 20*time.Millisecond); !ok || got.WorkspaceName != "third" {
		t.Fatalf("expected third token to survive eviction: ok=%v got=%+v", ok, got)
	}
	if _, ok, _ := smallStore.Wait(ctx, tokFirst, 20*time.Millisecond); ok {
		t.Fatalf("expected evicted earliest token to remain absent on Wait")
	}

	// 5. End-to-end wire test: open_godoctor(workspace, bind_token) -> godoctor_ui_wait_bind
	ws := t.TempDir()
	srv := mcp.NewServer(&mcp.Implementation{Name: "godoctor-bind-test", Version: "0.0.1"}, nil)
	fastStore := bind.NewStore[SnapshotPayload](bind.Options{
		MaxWait: 100 * time.Millisecond,
	})
	registerWithDeps(srv, t.TempDir(), fastStore, newJobManager())
	cs := connectTestClient(t, srv, uiClientCaps())

	wireTok := "WireBindToken_1234567890"
	openRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_godoctor",
		Arguments: map[string]any{"workspace": ws, "bind_token": wireTok},
	})
	if err != nil || openRes.IsError {
		t.Fatalf("open_godoctor with bind_token failed: res=%+v err=%v", openRes, err)
	}

	waitCall, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "godoctor_ui_wait_bind",
		Arguments: map[string]any{"bind_token": wireTok, "timeout_ms": 50},
	})
	if err != nil || waitCall.IsError {
		t.Fatalf("godoctor_ui_wait_bind failed: res=%+v err=%v", waitCall, err)
	}
	wp := decodeStructured[WaitBindPayload](t, waitCall)
	if !wp.Bound || wp.Snapshot == nil || wp.Snapshot.WorkspaceDir == "" {
		t.Fatalf("expected bound snapshot from wait_bind, got %+v", wp)
	}
}

func TestPathGuardConfinement(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()

	// Non-$HOME workspace (e.g. /tmp/... or /var/folders/...) succeeds with zero allowlist config.
	canonWS, err := ResolveWorkspaceDir(ws)
	if err != nil {
		t.Fatalf("expected non-$HOME temp workspace to pass: %v", err)
	}

	// Bare "keychains" directory is allowed, while Library/Keychains is blocked.
	bareKeychains := filepath.Join(ws, "projects", "keychains")
	if err := os.MkdirAll(bareKeychains, 0750); err != nil {
		t.Fatalf("mkdir bare keychains: %v", err)
	}
	if _, err := ResolveWorkspaceDir(bareKeychains); err != nil {
		t.Fatalf("expected bare projects/keychains dir to be allowed, got: %v", err)
	}
	libKeychains := filepath.Join(ws, "Library", "Keychains")
	if err := os.MkdirAll(libKeychains, 0750); err != nil {
		t.Fatalf("mkdir Library/Keychains: %v", err)
	}
	if _, err := ResolveWorkspaceDir(libKeychains); err == nil {
		t.Fatalf("expected Library/Keychains to be rejected")
	}

	// Empty path rejected (zero cwd fallback).
	if _, err := ResolveWorkspaceDir(""); err == nil {
		t.Fatalf("expected empty workspace path to be rejected")
	}

	// Null byte rejected.
	if _, err := ResolveWorkspaceDir(ws + "\x00bad"); err == nil {
		t.Fatalf("expected null byte path to be rejected")
	}

	// Raw ".." traversal rejected.
	if _, err := ResolveWorkspaceDir(ws + "/sub/.."); err == nil {
		t.Fatalf("expected .. traversal path to be rejected")
	}

	// OS system directories rejected.
	for _, sysDir := range []string{"/etc", "/Library/Keychains"} {
		if _, err := ResolveWorkspaceDir(sysDir); err == nil {
			t.Fatalf("expected %s to be rejected", sysDir)
		}
	}

	// Credential directories rejected (.ssh and .config/gcloud).
	sshDir := filepath.Join(ws, ".ssh")
	_ = os.MkdirAll(sshDir, 0750)
	if _, err := ResolveWorkspaceDir(sshDir); err == nil {
		t.Fatalf("expected .ssh to be rejected")
	}
	gcloudDir := filepath.Join(ws, ".config", "gcloud")
	_ = os.MkdirAll(gcloudDir, 0750)
	if _, err := ResolveWorkspaceDir(gcloudDir); err == nil {
		t.Fatalf("expected .config/gcloud to be rejected")
	}

	// Dangling symlink on .godoctor.yaml rejected by guard.ResolveWrite & InitWorkspaceConfig.
	danglingCfg := filepath.Join(canonWS, ".godoctor.yaml")
	if err := os.Symlink(filepath.Join(outside, "nonexistent-target.yaml"), danglingCfg); err != nil {
		t.Fatalf("symlink dangling .godoctor.yaml: %v", err)
	}
	guard, err := newPathGuard()
	if err != nil {
		t.Fatalf("newPathGuard: %v", err)
	}
	if _, err := guard.ResolveWrite(canonWS, ".godoctor.yaml"); err == nil {
		t.Fatalf("expected dangling symlink on .godoctor.yaml to be rejected")
	}
	if _, err := InitWorkspaceConfig(canonWS); err == nil {
		t.Fatalf("expected InitWorkspaceConfig to reject dangling symlink")
	}
	_ = os.Remove(danglingCfg)

	// Symlinked .godoctor directory escaping workspace rejected by LoadUIState & SaveUIState.
	escapedDot := filepath.Join(canonWS, ".godoctor")
	if err := os.Symlink(outside, escapedDot); err != nil {
		t.Fatalf("symlink .godoctor escape: %v", err)
	}
	if _, err := LoadUIState(canonWS); err == nil {
		t.Fatalf("expected LoadUIState to reject symlinked .godoctor escape")
	}
	if err := SaveUIState(canonWS, &UIState{Version: 1}); err == nil {
		t.Fatalf("expected SaveUIState to reject symlinked .godoctor escape")
	}
	_ = os.Remove(escapedDot)

	// Writes inside PLUGIN_ROOT rejected; unexpanded "${PLUGIN_ROOT}" placeholder ignored safely.
	t.Setenv("PLUGIN_ROOT", canonWS)
	guardPluginRoot, err := newPathGuard()
	if err != nil {
		t.Fatalf("newPathGuard(PLUGIN_ROOT): %v", err)
	}
	if _, err := guardPluginRoot.ResolveWrite(canonWS, ".godoctor.yaml"); err == nil {
		t.Fatalf("expected ResolveWrite to reject writes inside PLUGIN_ROOT")
	}
	if err := SaveUIState(canonWS, &UIState{Version: 1}); err == nil {
		t.Fatalf("expected SaveUIState to reject writes inside PLUGIN_ROOT")
	}
	t.Setenv("PLUGIN_ROOT", "${PLUGIN_ROOT}")
	guardPlaceholder, err := newPathGuard()
	if err != nil {
		t.Fatalf("newPathGuard(placeholder): %v", err)
	}
	if _, err := guardPlaceholder.ResolveWrite(canonWS, ".godoctor.yaml"); err != nil {
		t.Fatalf("expected unexpanded ${PLUGIN_ROOT} placeholder not to block valid workspace writes: %v", err)
	}
	if got := os.Getenv("PLUGIN_ROOT"); got != "${PLUGIN_ROOT}" {
		t.Fatalf("expected PLUGIN_ROOT env preserved, got %q", got)
	}
}

func TestHasGoModAcceptsGoWork(t *testing.T) {
	emptyDir := t.TempDir()
	if HasGoMod(emptyDir) {
		t.Fatalf("expected empty dir to report HasGoMod=false")
	}

	modDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(modDir, "go.mod"), []byte("module example.com/m\n\ngo 1.26.0\n"), 0600); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	if !HasGoMod(modDir) {
		t.Fatalf("expected go.mod dir to report HasGoMod=true")
	}

	workDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workDir, "go.work"), []byte("go 1.26.0\n"), 0600); err != nil {
		t.Fatalf("write go.work: %v", err)
	}
	if !HasGoMod(workDir) {
		t.Fatalf("expected go.work dir to report HasGoMod=true")
	}
}

func TestPrefsPathPrecedenceAndPlaceholderRejection(t *testing.T) {
	t.Setenv("PLUGIN_DATA", "/env/plugin-data")

	// 1. Explicit dataDir wins over PLUGIN_DATA.
	if got := prefsPath("/explicit/data"); got != filepath.Join("/explicit/data", "preferences.json") {
		t.Fatalf("expected explicit dataDir precedence, got %q", got)
	}

	// 2. Unexpanded ${PLUGIN_DATA} in dataDir is ignored; PLUGIN_DATA wins.
	if got := prefsPath("${PLUGIN_DATA}"); got != filepath.Join("/env/plugin-data", "preferences.json") {
		t.Fatalf("expected PLUGIN_DATA precedence over unexpanded flag, got %q", got)
	}

	// 3. Unexpanded ${PLUGIN_DATA} in env falls through to os.UserConfigDir()/godoctor.
	t.Setenv("PLUGIN_DATA", "${PLUGIN_DATA}")
	got := prefsPath("")
	if strings.Contains(got, "${") || !strings.HasSuffix(got, filepath.Join("godoctor", "preferences.json")) {
		t.Fatalf("expected UserConfigDir/godoctor/preferences.json fallback, got %q", got)
	}
	if strings.Contains(got, filepath.Join(".gemini", "config", "plugins")) {
		t.Fatalf("prefsPath must never fall back to ~/.gemini/config/plugins: got %q", got)
	}
}

func TestGolangCILintVersionAndArgs(t *testing.T) {
	cases := []struct {
		out  string
		want int
	}{
		{"golangci-lint has version 1.64.8 built with go1.23.6", 1},
		{"golangci-lint has version v1.60.0 built from abc", 1},
		{"golangci-lint has version 2.1.6 built with go1.24.2", 2},
		{"golangci-lint has version v2.12.2 built from def", 2},
		{"unknown output", 2},
	}
	for _, tc := range cases {
		if got := parseGolangCILintMajor(tc.out); got != tc.want {
			t.Errorf("parseGolangCILintMajor(%q) = %d, want %d", tc.out, got, tc.want)
		}
	}

	v1Args := buildGolangCILintArgs(1, "/tmp/ignored.json", []string{"./pkg/..."})
	wantV1 := []string{"run", "--out-format", "json", "./pkg/..."}
	if !reflect.DeepEqual(v1Args, wantV1) {
		t.Fatalf("v1 args = %v, want %v", v1Args, wantV1)
	}

	v2Args := buildGolangCILintArgs(2, "/tmp/lint.json", []string{"./pkg/..."})
	wantV2 := []string{"run", "--output.json.path", "/tmp/lint.json", "--output.text.path", os.DevNull, "./pkg/..."}
	if !reflect.DeepEqual(v2Args, wantV2) {
		t.Fatalf("v2 args = %v, want %v", v2Args, wantV2)
	}
}

func TestDirtyGofmtFileScoping(t *testing.T) {
	porcelain := strings.Join([]string{
		" M internal/a.go",
		"?? cmd/new.go",
		"R  old/x.go -> new/y.go",
		" D deleted.go",
		"D  staged_deleted.go",
		" M README.md",
	}, "\n")

	files := parseDirtyGoFiles([]byte(porcelain))
	wantFiles := []string{"cmd/new.go", "internal/a.go", "new/y.go"}
	if !reflect.DeepEqual(files, wantFiles) {
		t.Fatalf("parseDirtyGoFiles = %v, want %v", files, wantFiles)
	}

	// Dirty scope with files passes only those files.
	args, ok := gofmtArgs(true, "dirty", files)
	if !ok || !reflect.DeepEqual(args, []string{"-l", "cmd/new.go", "internal/a.go", "new/y.go"}) {
		t.Fatalf("dirty check-only gofmtArgs = (%v, %v)", args, ok)
	}
	wArgs, wOK := gofmtArgs(false, "dirty", files)
	if !wOK || !reflect.DeepEqual(wArgs, []string{"-w", "cmd/new.go", "internal/a.go", "new/y.go"}) {
		t.Fatalf("dirty write gofmtArgs = (%v, %v)", wArgs, wOK)
	}

	// Dirty scope with zero dirty .go files skips gofmt cleanly.
	if skipArgs, skipOK := gofmtArgs(true, "dirty", nil); skipOK || len(skipArgs) != 0 {
		t.Fatalf("expected dirty scope with zero files to skip gofmt, got (%v, %v)", skipArgs, skipOK)
	}

	// All scope targets "."
	allArgs, allOK := gofmtArgs(true, "all", nil)
	if !allOK || !reflect.DeepEqual(allArgs, []string{"-l", "."}) {
		t.Fatalf("all gofmtArgs = (%v, %v)", allArgs, allOK)
	}
}

func TestPinAndClearBenchBaselineUpdatesDeltasImmediately(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	dataDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/bench\n\ngo 1.26.0\n"), 0600)

	staleDelta := 42.5
	initialState := &UIState{
		Version: 1,
		LastTest: &TestRun{
			Level: "benchmark",
			Benchmarks: []BenchResult{
				{
					Name:          "BenchmarkWork-8",
					Iterations:    1000,
					NsPerOp:       200.0,
					BytesPerOp:    64.0,
					AllocsPerOp:   2.0,
					DeltaNsPct:    &staleDelta,
					DeltaBytesPct: &staleDelta,
					DeltaAllocPct: &staleDelta,
				},
			},
		},
		BenchBaseline: map[string]BenchResult{},
		Dismissed:     map[string]bool{},
	}
	if err := SaveUIState(ws, initialState); err != nil {
		t.Fatalf("SaveUIState: %v", err)
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "godoctor-bench-test", Version: "0.0.1"}, nil)
	Register(srv, dataDir)
	cs := connectTestClient(t, srv, uiClientCaps())

	// Pinning baseline immediately recomputes deltas to 0.0%.
	pinRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "godoctor_ui_triage_update",
		Arguments: map[string]any{"workspace": ws, "action": "pin_bench_baseline"},
	})
	if err != nil || pinRes.IsError {
		t.Fatalf("pin_bench_baseline failed: res=%+v err=%v", pinRes, err)
	}
	pinSnap := decodeStructured[SnapshotPayload](t, pinRes)
	b := pinSnap.State.LastTest.Benchmarks[0]
	if b.DeltaNsPct == nil || *b.DeltaNsPct != 0.0 ||
		b.DeltaBytesPct == nil || *b.DeltaBytesPct != 0.0 ||
		b.DeltaAllocPct == nil || *b.DeltaAllocPct != 0.0 {
		t.Fatalf("expected 0.0%% deltas after pin_bench_baseline, got %+v", b)
	}

	// Clearing baseline immediately clears all deltas to nil.
	clearRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "godoctor_ui_triage_update",
		Arguments: map[string]any{"workspace": ws, "action": "clear_bench_baseline"},
	})
	if err != nil || clearRes.IsError {
		t.Fatalf("clear_bench_baseline failed: res=%+v err=%v", clearRes, err)
	}
	clearSnap := decodeStructured[SnapshotPayload](t, clearRes)
	bAfter := clearSnap.State.LastTest.Benchmarks[0]
	if bAfter.DeltaNsPct != nil || bAfter.DeltaBytesPct != nil || bAfter.DeltaAllocPct != nil {
		t.Fatalf("expected nil deltas after clear_bench_baseline, got %+v", bAfter)
	}
}

func TestJobManagerLifecycleAndWireTools(t *testing.T) {
	jm := newJobManager()
	ws := "/tmp/job-test-ws"

	// 1. Start -> active -> log -> complete
	release := make(chan struct{})
	started, err := jm.Start(ws, "test", "complete", "all", func(ctx context.Context, logf func(string)) (*SnapshotPayload, error) {
		logf("step 1")
		<-release
		logf("step 2")
		return &SnapshotPayload{WorkspaceDir: ws, WorkspaceName: "job-test-ws"}, nil
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if started.Status != "running" || started.ID == "" {
		t.Fatalf("expected running job, got %+v", started)
	}
	if active := jm.ActiveForWorkspace(ws); active == nil || active.ID != started.ID {
		t.Fatalf("expected ActiveForWorkspace to return %s, got %+v", started.ID, active)
	}

	// Second concurrent Start on same workspace fails fast.
	if _, err := jm.Start(ws, "test", "complete", "all", func(context.Context, func(string)) (*SnapshotPayload, error) {
		return nil, nil
	}); err == nil {
		t.Fatalf("expected concurrent Start for same workspace to fail")
	}

	close(release)
	var doneStatus *JobStatus
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st, err := jm.Get(ws, started.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if st.Status == "done" {
			doneStatus = st
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if doneStatus == nil || doneStatus.Snapshot == nil || doneStatus.Snapshot.WorkspaceDir != ws || len(doneStatus.Logs) < 2 {
		t.Fatalf("expected completed job with snapshot and logs, got %+v", doneStatus)
	}
	if !strings.HasSuffix(doneStatus.Logs[0], "] step 1") || !strings.HasPrefix(doneStatus.Logs[0], "[") {
		t.Fatalf("expected [HH:MM:SS] formatted log line, got %q", doneStatus.Logs[0])
	}
	if active := jm.ActiveForWorkspace(ws); active != nil {
		t.Fatalf("expected no active job after completion, got %+v", active)
	}

	// 2. Start -> Cancel -> reports Cancelling while unwinding, then transitions to cancelled
	cancelledCh := make(chan struct{})
	releaseCancel := make(chan struct{})
	j2, err := jm.Start(ws, "test", "complete", "dirty", func(ctx context.Context, logf func(string)) (*SnapshotPayload, error) {
		logf("waiting for cancel")
		<-ctx.Done()
		close(cancelledCh)
		<-releaseCancel
		return nil, ctx.Err()
	})
	if err != nil {
		t.Fatalf("Start j2: %v", err)
	}
	cancelSt, err := jm.Cancel(ws, j2.ID)
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if cancelSt.Status != "running" || cancelSt.Progress != "Cancelling..." {
		t.Fatalf("expected honest running/Cancelling... while worker holds lock, got %+v", cancelSt)
	}
	select {
	case <-cancelledCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("job context was not cancelled")
	}
	close(releaseCancel)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if jm.ActiveForWorkspace(ws) == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	finalJ2, err := jm.Get(ws, j2.ID)
	if err != nil || finalJ2.Status != "cancelled" {
		t.Fatalf("expected finished cancelled status, got st=%+v err=%v", finalJ2, err)
	}

	// 3. Wire test for godoctor_ui_job_status, godoctor_ui_job_cancel, and Close() shutdown cleanup
	realWS := t.TempDir()
	canonWS, err := ResolveWorkspaceDir(realWS)
	if err != nil {
		t.Fatalf("ResolveWorkspaceDir: %v", err)
	}
	wireJM := newJobManager()
	srv := mcp.NewServer(&mcp.Implementation{Name: "godoctor-job-wire", Version: "0.0.1"}, nil)
	closeApp := registerWithDeps(srv, t.TempDir(), bind.NewStore[SnapshotPayload](bind.Options{}), wireJM)
	defer closeApp()
	cs := connectTestClient(t, srv, uiClientCaps())

	wireJob, err := wireJM.Start(canonWS, "test", "complete", "all", func(ctx context.Context, logf func(string)) (*SnapshotPayload, error) {
		logf("running wire job")
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if err != nil {
		t.Fatalf("Start wire job: %v", err)
	}

	ctx := context.Background()
	statusRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "godoctor_ui_job_status",
		Arguments: map[string]any{"workspace": canonWS, "job_id": wireJob.ID},
	})
	if err != nil || statusRes.IsError {
		t.Fatalf("godoctor_ui_job_status failed: res=%+v err=%v", statusRes, err)
	}
	polled := decodeStructured[JobStatus](t, statusRes)
	if polled.ID != wireJob.ID || polled.Status != "running" {
		t.Fatalf("unexpected polled status: %+v", polled)
	}

	cancelRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "godoctor_ui_job_cancel",
		Arguments: map[string]any{"workspace": canonWS, "job_id": wireJob.ID},
	})
	if err != nil || cancelRes.IsError {
		t.Fatalf("godoctor_ui_job_cancel failed: res=%+v err=%v", cancelRes, err)
	}
	cancelled := decodeStructured[JobStatus](t, cancelRes)
	if cancelled.Status != "cancelled" && cancelled.Status != "running" {
		t.Fatalf("expected running or cancelled wire status, got %+v", cancelled)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st, gErr := wireJM.Get(canonWS, wireJob.ID)
		if gErr == nil && st.Status == "cancelled" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st, gErr := wireJM.Get(canonWS, wireJob.ID); gErr != nil || st.Status != "cancelled" {
		t.Fatalf("expected wire job to reach cancelled status, got st=%+v err=%v", st, gErr)
	}

	// Verify Close() cancels active jobs on shutdown.
	shutdownDone := make(chan struct{})
	if _, err := wireJM.Start(canonWS, "test", "complete", "all", func(ctx context.Context, _ func(string)) (*SnapshotPayload, error) {
		<-ctx.Done()
		close(shutdownDone)
		return nil, ctx.Err()
	}); err != nil {
		t.Fatalf("Start shutdown job: %v", err)
	}
	closeApp()
	select {
	case <-shutdownDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected Register cleanup func to cancel active background job on shutdown")
	}

	// 4. Bounded recent finished jobs evicts oldest finished entries.
	const maxHist = 4
	capJM := &jobManager{
		mgr:        jobs.NewManager(jobs.Options{MaxHistory: maxHist}),
		activeByWS: make(map[string]string),
		metaByID:   make(map[string]*jobMeta),
	}
	var ids []string
	for i := 0; i < maxHist+2; i++ {
		wsKey := fmt.Sprintf("/tmp/cap-ws-%d", i)
		doneCh := make(chan struct{})
		st, startErr := capJM.Start(wsKey, "test", "complete", "all", func(context.Context, func(string)) (*SnapshotPayload, error) {
			defer close(doneCh)
			return &SnapshotPayload{WorkspaceDir: wsKey}, nil
		})
		if startErr != nil {
			t.Fatalf("capJM.Start(%d): %v", i, startErr)
		}
		ids = append(ids, st.ID)
		<-doneCh
		// Wait for kit manager to transition state and evict finished jobs.
		dl := time.Now().Add(time.Second)
		for time.Now().Before(dl) && capJM.ActiveForWorkspace(wsKey) != nil {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if got := len(capJM.mgr.List()); got != maxHist {
		t.Fatalf("expected finished history bounded to %d, got %d", maxHist, got)
	}
	if _, err := capJM.Get("/tmp/cap-ws-0", ids[0]); err == nil {
		t.Fatalf("expected oldest finished job to be evicted")
	}
	if st, err := capJM.Get(fmt.Sprintf("/tmp/cap-ws-%d", len(ids)-1), ids[len(ids)-1]); err != nil || st.Status != "done" {
		t.Fatalf("expected newest finished job to remain present, got st=%+v err=%v", st, err)
	}
}

func TestAppOnlySnapshotAllowsLargePayloadsOver1MiB(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/large\n\ngo 1.26.0\n"), 0o600); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	canonWS, err := ResolveWorkspaceDir(ws)
	if err != nil {
		t.Fatalf("ResolveWorkspaceDir: %v", err)
	}

	// Create >1.2 MiB of triage items so open_godoctor truncates via leanSnapshot while
	// godoctor_ui_snapshot hydrates the full payload without hitting mcpui's 1 MiB model cap.
	bigMsg := strings.Repeat("x", 1024)
	items := make([]TriageItem, 1300)
	for i := range items {
		items[i] = TriageItem{
			Fingerprint: fmt.Sprintf("fp-%04d", i),
			Stage:       "lint",
			Severity:    "warn",
			Package:     "./pkg/large",
			File:        "pkg/large/file.go",
			Line:        i + 1,
			Message:     bigMsg,
		}
	}
	if err := SaveUIState(canonWS, &UIState{
		Version:   1,
		LastBuild: &GateboardRun{Scope: "all", Items: items},
	}); err != nil {
		t.Fatalf("SaveUIState: %v", err)
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "godoctor-large", Version: "0.0.1"}, nil)
	closeApp := Register(srv, t.TempDir())
	defer closeApp()
	cs := connectTestClient(t, srv, uiClientCaps())

	ctx := context.Background()
	openRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_godoctor",
		Arguments: map[string]any{"workspace": canonWS},
	})
	if err != nil || openRes.IsError {
		t.Fatalf("open_godoctor failed: res=%+v err=%v", openRes, err)
	}
	lean := decodeStructured[SnapshotPayload](t, openRes)
	if !lean.Summary.TruncatedItems || len(lean.State.LastBuild.Items) != maxOpenItems {
		t.Fatalf("expected lean open_godoctor to truncate items to %d, got truncated=%v len=%d",
			maxOpenItems, lean.Summary.TruncatedItems, len(lean.State.LastBuild.Items))
	}

	fullRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "godoctor_ui_snapshot",
		Arguments: map[string]any{"workspace": canonWS},
	})
	if err != nil || fullRes.IsError {
		t.Fatalf("godoctor_ui_snapshot failed on >1 MiB payload: res=%+v err=%v", fullRes, err)
	}
	full := decodeStructured[SnapshotPayload](t, fullRes)
	if len(full.State.LastBuild.Items) != len(items) {
		t.Fatalf("expected full hydrated snapshot with %d items, got %d", len(items), len(full.State.LastBuild.Items))
	}
}

func TestConcurrencyLocks(t *testing.T) {
	ws := t.TempDir()

	// Gateboard fails fast if workspaceRunLock is already held.
	mu := workspaceRunLock(ws)
	mu.Lock()
	_, _, err := RunGateboard(context.Background(), ws, "", GateboardOptions{Scope: "all", CheckOnly: true}, nil)
	mu.Unlock()
	if err == nil {
		t.Fatalf("expected RunGateboard to fail fast while workspaceRunLock is held")
	}

	// Concurrent mutateUIState calls never lose updates under -race.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		fp := fmt.Sprintf("fp-%d", i)
		go func() {
			defer wg.Done()
			if _, mErr := mutateUIState(ws, func(st *UIState) error {
				st.Dismissed[fp] = true
				return nil
			}); mErr != nil {
				t.Errorf("mutateUIState(%s): %v", fp, mErr)
			}
		}()
	}
	wg.Wait()

	finalSt, loadErr := LoadUIState(ws)
	if loadErr != nil {
		t.Fatalf("LoadUIState: %v", loadErr)
	}
	if len(finalSt.Dismissed) != 8 {
		t.Fatalf("expected all 8 concurrent dismissed updates to persist, got %d (%+v)", len(finalSt.Dismissed), finalSt.Dismissed)
	}
}

func TestDetectWorktreeAndLayer2Fallback(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available in PATH")
	}
	ctx := context.Background()
	base := t.TempDir()
	primary := filepath.Join(base, "myrepo")
	linked := filepath.Join(base, "myrepo-wt")
	if err := os.MkdirAll(primary, 0750); err != nil {
		t.Fatalf("mkdir primary: %v", err)
	}

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
		}
	}

	runGit(primary, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(primary, "go.mod"), []byte("module example.com/myrepo\n\ngo 1.26.0\n"), 0600); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	if err := os.WriteFile(filepath.Join(primary, ".godoctor.yaml"), []byte(config.MinimalConfigTemplate), 0600); err != nil {
		t.Fatalf("write primary .godoctor.yaml: %v", err)
	}
	runGit(primary, "add", "go.mod")
	runGit(primary, "commit", "-m", "initial")
	runGit(primary, "worktree", "add", "-b", "feat/wt-test", linked)

	canonPrimary, _ := filepath.EvalSymlinks(primary)
	canonLinked, _ := filepath.EvalSymlinks(linked)

	pInfo, err := worktree.Detect(ctx, canonPrimary)
	if err != nil {
		t.Fatalf("worktree.Detect primary: %v", err)
	}
	if pInfo.Kind != worktree.KindPrimary || pInfo.Branch != "main" || primaryRepoRoot(pInfo) != canonPrimary || pInfo.RepoName != "myrepo" {
		t.Fatalf("unexpected primary worktree info: %+v (want root %s)", pInfo, canonPrimary)
	}

	lInfo, err := worktree.Detect(ctx, canonLinked)
	if err != nil {
		t.Fatalf("worktree.Detect linked: %v", err)
	}
	if lInfo.Kind != worktree.KindLinked || lInfo.Branch != "feat/wt-test" || primaryRepoRoot(lInfo) != canonPrimary || lInfo.RepoName != "myrepo" {
		t.Fatalf("unexpected linked worktree info: %+v (want root %s)", lInfo, canonPrimary)
	}

	// Verify linked worktree inherits Layer 2 .godoctor.yaml from primary repo root when absent in worktree.
	settings := GetSettingsPayload(ctx, canonLinked, t.TempDir(), false, true)
	if !settings.WorkspaceConfigExists || settings.WorkspaceConfigPath != filepath.Join(canonPrimary, ".godoctor.yaml") {
		t.Fatalf("expected linked worktree to fall back to primary .godoctor.yaml, got exists=%v path=%q", settings.WorkspaceConfigExists, settings.WorkspaceConfigPath)
	}
	if settings.Worktree.Kind != worktree.KindLinked {
		t.Fatalf("expected SettingsPayload.Worktree.Kind == linked, got %+v", settings.Worktree)
	}
	cfg := loadWorkspaceConfig(canonLinked, canonPrimary)
	if cfg.LoadedFrom != filepath.Join(canonPrimary, ".godoctor.yaml") {
		t.Fatalf("expected loadWorkspaceConfig to inherit primary config, got %q", cfg.LoadedFrom)
	}
}

func TestParsersAndBenchDeltas(t *testing.T) {
	// Test parseGoTestJSON
	ndjson := `{"Action":"output","Package":"example/p","Test":"TestFail","Output":"boom\n"}
{"Action":"fail","Package":"example/p","Test":"TestFail","Elapsed":0.12}
{"Action":"pass","Package":"example/p","Test":"TestOK","Elapsed":0.01}
`
	p, f, s, fails := parseGoTestJSON([]byte(ndjson))
	if p != 1 || f != 1 || s != 0 || len(fails) != 1 || fails[0].Test != "TestFail" {
		t.Fatalf("unexpected test parse: p=%d f=%d s=%d fails=%+v", p, f, s, fails)
	}

	// Test parseBenchmarks with baseline delta
	benchOut := "BenchmarkFoo-8   1000000   120.0 ns/op   64 B/op   2 allocs/op\n"
	base := map[string]BenchResult{
		"BenchmarkFoo-8": {Name: "BenchmarkFoo-8", NsPerOp: 100.0, BytesPerOp: 64, AllocsPerOp: 2},
	}
	benches := parseBenchmarks([]byte(benchOut), base)
	if len(benches) != 1 || benches[0].DeltaNsPct == nil || *benches[0].DeltaNsPct != 20.0 {
		t.Fatalf("unexpected benchmark parse: %+v", benches)
	}

	// Test parseDeadcodeJSON
	deadJSON := `[{"Path":"example/p","Funcs":[{"Name":"unused","Position":{"File":"/repo/a.go","Line":10}}]}]`
	dead := parseDeadcodeJSON("/repo", []byte(deadJSON), nil)
	if len(dead) != 1 || dead[0].File != "a.go" || dead[0].Line != 10 {
		t.Fatalf("unexpected deadcode parse: %+v", dead)
	}
}

func TestUIStateRoundTripAndCoverage(t *testing.T) {
	ws := t.TempDir()
	st, err := LoadUIState(ws)
	if err != nil {
		t.Fatalf("LoadUIState empty: %v", err)
	}
	st.Dismissed["abc123"] = true
	if err := SaveUIState(ws, st); err != nil {
		t.Fatalf("SaveUIState: %v", err)
	}
	reloaded, err := LoadUIState(ws)
	if err != nil || !reloaded.Dismissed["abc123"] {
		t.Fatalf("reloaded state mismatch: %+v err=%v", reloaded, err)
	}

	// Test ParseCoverageProfile on a minimal Go file
	_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/demo\n\ngo 1.26.0\n"), 0600)
	_ = os.WriteFile(filepath.Join(ws, "demo.go"), []byte("package demo\n\nfunc Add(a, b int) int {\n\tif a < 0 {\n\t\treturn 0\n\t}\n\treturn a + b\n}\n"), 0600)
	covData := "mode: set\nexample.com/demo/demo.go:3.24,4.11 1 1\nexample.com/demo/demo.go:4.11,6.3 1 0\nexample.com/demo/demo.go:7.2,7.14 1 1\n"
	covPath := filepath.Join(ws, "coverage.out")
	_ = os.WriteFile(covPath, []byte(covData), 0600)

	fns, err := ParseCoverageProfile(ws, covPath)
	if err != nil || len(fns) != 1 {
		t.Fatalf("ParseCoverageProfile: fns=%+v err=%v", fns, err)
	}
	if fns[0].Func != "Add" || fns[0].Stmts != 3 || fns[0].Covered != 2 || len(fns[0].UncoveredSpans) != 1 {
		t.Fatalf("unexpected FnCoverage: %+v", fns[0])
	}
}
