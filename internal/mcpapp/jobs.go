package mcpapp

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/danicat/mcp-app-kit/jobs"
)

// JobSummary holds the non-recursive status fields of a background job for embedding
// in SnapshotPayload without creating a recursive JSON schema cycle.
type JobSummary struct {
	ID        string    `json:"id"`
	Workspace string    `json:"workspace"`
	Kind      string    `json:"kind"`
	Level     string    `json:"level"`
	Scope     string    `json:"scope"`
	Status    string    `json:"status"` // "running" | "done" | "failed" | "cancelled"
	Progress  string    `json:"progress"`
	Logs      []string  `json:"logs"`
	StartedAt time.Time `json:"started_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Error     string    `json:"error,omitempty"`
}

func (j *JobSummary) cloneSummary() *JobSummary {
	if j == nil {
		return nil
	}
	cp := *j
	cp.Logs = append([]string(nil), j.Logs...)
	return &cp
}

// JobStatus describes an asynchronous background job (e.g., level="complete" mutation testing),
// including its final SnapshotPayload upon completion.
type JobStatus struct {
	JobSummary
	Snapshot *SnapshotPayload `json:"snapshot,omitempty"`
}

type jobMeta struct {
	workspace  string
	level      string
	scope      string
	cancelling bool
}

// jobManager wraps github.com/danicat/mcp-app-kit/jobs.Manager to enforce at most
// one active job per workspace and map kit snapshots to GoDoctor's JobStatus schema.
type jobManager struct {
	mgr        *jobs.Manager
	mu         sync.Mutex
	activeByWS map[string]string
	metaByID   map[string]*jobMeta
}

func newJobManager() *jobManager {
	return &jobManager{
		mgr:        jobs.NewManager(jobs.Options{}),
		activeByWS: make(map[string]string),
		metaByID:   make(map[string]*jobMeta),
	}
}

// Close cancels all running background jobs on server shutdown.
func (jm *jobManager) Close() {
	jm.mgr.Close()
}

// Start launches fn in a background goroutine with an independent cancellable context
// so multi-minute Selene runs outlive MCP tool calls. At most one active job per workspace is allowed.
func (jm *jobManager) Start(
	workspace, kind, level, scope string,
	fn func(ctx context.Context, logf func(string)) (*SnapshotPayload, error),
) (*JobStatus, error) {
	jm.mu.Lock()
	defer jm.mu.Unlock()

	if activeID, ok := jm.activeByWS[workspace]; ok {
		if snap, found := jm.mgr.Status(activeID); found && snap.State == jobs.StateRunning {
			return nil, fmt.Errorf("a background job (%s) is already running for workspace %q", activeID, workspace)
		}
		delete(jm.activeByWS, workspace)
	}
	for id := range jm.metaByID {
		if _, found := jm.mgr.Status(id); !found {
			delete(jm.metaByID, id)
		}
	}

	meta := &jobMeta{workspace: workspace, level: level, scope: scope}
	snap, err := jm.mgr.Start(context.Background(), kind, func(ctx context.Context, rep *jobs.Reporter) (any, error) {
		rep.SetStage("Starting...")
		res, runErr := fn(ctx, func(msg string) {
			if msg != "" {
				rep.SetStage(msg)
				rep.Log(msg)
			}
		})
		switch {
		case errors.Is(runErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
			rep.SetStage("Cancelled")
			if runErr == nil {
				return nil, ctx.Err()
			}
			return nil, runErr
		case runErr != nil:
			rep.SetStage("Failed")
			return nil, runErr
		default:
			rep.SetStage("Complete")
			return res, nil
		}
	})
	if err != nil {
		return nil, err
	}

	jm.activeByWS[workspace] = snap.ID
	jm.metaByID[snap.ID] = meta
	return snapshotToJobStatus(snap, *meta), nil
}

// Get returns the current status of jobID for workspace (active job first, then recent history).
func (jm *jobManager) Get(workspace, jobID string) (*JobStatus, error) {
	targetID, meta, ok := jm.resolveJob(workspace, jobID)
	if !ok {
		return nil, fmt.Errorf("job %q not found for workspace %q", jobID, workspace)
	}
	snap, found := jm.mgr.Status(targetID)
	if !found {
		return nil, fmt.Errorf("job %q not found for workspace %q", jobID, workspace)
	}
	return snapshotToJobStatus(snap, meta), nil
}

// ActiveForWorkspace returns the currently running job summary for workspace, or nil if none is active.
func (jm *jobManager) ActiveForWorkspace(workspace string) *JobSummary {
	jm.mu.Lock()
	id := jm.activeByWS[workspace]
	var meta jobMeta
	if m := jm.metaByID[id]; m != nil {
		meta = *m
	}
	jm.mu.Unlock()

	if id == "" {
		return nil
	}
	snap, found := jm.mgr.Status(id)
	if !found || snap.State != jobs.StateRunning {
		jm.mu.Lock()
		if jm.activeByWS[workspace] == id {
			delete(jm.activeByWS, workspace)
		}
		jm.mu.Unlock()
		return nil
	}
	return snapshotToJobStatus(snap, meta).JobSummary.cloneSummary()
}

// Cancel requests cancellation of an active background job and returns its real current status.
// While the worker is still unwinding (holding workspaceRunLock), Status stays "running" with
// Progress "Cancelling..." until the goroutine exits and jobs.Manager marks it StateCancelled.
func (jm *jobManager) Cancel(workspace, jobID string) (*JobStatus, error) {
	targetID, meta, ok := jm.resolveJob(workspace, jobID)
	if !ok {
		return nil, fmt.Errorf("job %q not found for workspace %q", jobID, workspace)
	}

	jm.mu.Lock()
	if m := jm.metaByID[targetID]; m != nil {
		m.cancelling = true
		meta = *m
	}
	jm.mu.Unlock()

	snap, err := jm.mgr.Cancel(targetID)
	if err != nil {
		return nil, fmt.Errorf("job %q not found for workspace %q", jobID, workspace)
	}
	return snapshotToJobStatus(snap, meta), nil
}

func (jm *jobManager) resolveJob(workspace, jobID string) (string, jobMeta, bool) {
	jm.mu.Lock()
	defer jm.mu.Unlock()

	if jobID != "" {
		m := jm.metaByID[jobID]
		if m == nil || m.workspace != workspace {
			return "", jobMeta{}, false
		}
		return jobID, *m, true
	}
	if activeID := jm.activeByWS[workspace]; activeID != "" {
		if snap, found := jm.mgr.Status(activeID); found && snap.State == jobs.StateRunning {
			return activeID, *jm.metaByID[activeID], true
		}
	}
	for _, s := range jm.mgr.List() {
		if m := jm.metaByID[s.ID]; m != nil && m.workspace == workspace {
			return s.ID, *m, true
		}
	}
	return "", jobMeta{}, false
}

func snapshotToJobStatus(snap jobs.Snapshot, meta jobMeta) *JobStatus {
	status := mapJobState(snap.State)
	progress := snap.Stage
	if snap.State == jobs.StateRunning && meta.cancelling {
		progress = "Cancelling..."
	}
	if progress == "" {
		switch status {
		case "running":
			progress = "Starting..."
		case "done":
			progress = "Complete"
		case "failed":
			progress = "Failed"
		case "cancelled":
			progress = "Cancelled"
		}
	}

	logs := make([]string, len(snap.Logs))
	for i, entry := range snap.Logs {
		logs[i] = fmt.Sprintf("[%s] %s", entry.Timestamp.UTC().Format("15:04:05"), entry.Message)
	}

	startedAt := snap.StartedAt.UTC()
	updatedAt := startedAt
	if snap.FinishedAt != nil {
		updatedAt = snap.FinishedAt.UTC()
	} else if len(snap.Logs) > 0 {
		updatedAt = snap.Logs[len(snap.Logs)-1].Timestamp.UTC()
	}

	st := &JobStatus{
		JobSummary: JobSummary{
			ID:        snap.ID,
			Workspace: meta.workspace,
			Kind:      snap.Kind,
			Level:     meta.level,
			Scope:     meta.scope,
			Status:    status,
			Progress:  progress,
			Logs:      logs,
			StartedAt: startedAt,
			UpdatedAt: updatedAt,
			Error:     snap.Error,
		},
	}
	if res, ok := snap.Result.(*SnapshotPayload); ok && res != nil {
		cp := *res
		st.Snapshot = &cp
	}
	return st
}

func mapJobState(state jobs.State) string {
	switch state {
	case jobs.StateRunning:
		return "running"
	case jobs.StateSucceeded:
		return "done"
	case jobs.StateFailed:
		return "failed"
	case jobs.StateCancelled:
		return "cancelled"
	default:
		return string(state)
	}
}
