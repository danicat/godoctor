package mcpapp

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	maxFinishedJobs = 16
	maxJobLogLines  = 500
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
	cp.Logs = make([]string, len(j.Logs))
	copy(cp.Logs, j.Logs)
	return &cp
}

// JobStatus describes an asynchronous background job (e.g., level="complete" mutation testing),
// including its final SnapshotPayload upon completion.
type JobStatus struct {
	JobSummary
	Snapshot *SnapshotPayload `json:"snapshot,omitempty"`
}

func (j *JobStatus) clone() *JobStatus {
	if j == nil {
		return nil
	}
	cp := *j
	cp.Logs = make([]string, len(j.Logs))
	copy(cp.Logs, j.Logs)
	if j.Snapshot != nil {
		snapCopy := *j.Snapshot
		cp.Snapshot = &snapCopy
	}
	return &cp
}

type managedJob struct {
	status *JobStatus
	cancel context.CancelFunc
}

// jobManager tracks at most one active background job per workspace and a bounded ring of
// recent finished jobs (max 16).
type jobManager struct {
	mu       sync.Mutex
	seq      uint64
	active   map[string]*managedJob
	finished []*JobStatus
}

func newJobManager() *jobManager {
	return &jobManager{
		active: make(map[string]*managedJob),
	}
}

// Start launches fn in a background goroutine with an independent cancellable context so it
// survives past short MCP tool-call deadlines. Only one active job per workspace is permitted.
func (jm *jobManager) Start(
	workspace, kind, level, scope string,
	fn func(ctx context.Context, logf func(string)) (*SnapshotPayload, error),
) (*JobStatus, error) {
	jm.mu.Lock()
	if existing, ok := jm.active[workspace]; ok && existing.status.Status == "running" {
		jm.mu.Unlock()
		return nil, fmt.Errorf("a background job (%s) is already running for workspace %q", existing.status.ID, workspace)
	}

	jm.seq++
	now := time.Now().UTC()
	id := fmt.Sprintf("job-%d-%d", now.UnixNano(), jm.seq)
	ctx, cancel := context.WithCancel(context.Background())

	st := &JobStatus{
		JobSummary: JobSummary{
			ID:        id,
			Workspace: workspace,
			Kind:      kind,
			Level:     level,
			Scope:     scope,
			Status:    "running",
			Progress:  "Starting...",
			Logs:      []string{},
			StartedAt: now,
			UpdatedAt: now,
		},
	}
	mj := &managedJob{status: st, cancel: cancel}
	jm.active[workspace] = mj
	initial := st.clone()
	jm.mu.Unlock()

	logf := func(msg string) {
		if msg == "" {
			return
		}
		jm.mu.Lock()
		defer jm.mu.Unlock()
		if st.Status == "running" {
			st.Progress = msg
		}
		if len(st.Logs) >= maxJobLogLines {
			st.Logs = append(st.Logs[1:], msg)
		} else {
			st.Logs = append(st.Logs, msg)
		}
		st.UpdatedAt = time.Now().UTC()
	}

	go func() {
		defer cancel()
		snap, err := fn(ctx, logf)

		jm.mu.Lock()
		defer jm.mu.Unlock()

		wasCancelled := st.Status == "cancelled" || errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)
		switch {
		case wasCancelled:
			st.Status = "cancelled"
			st.Progress = "Cancelled"
		case err != nil:
			st.Status = "failed"
			st.Error = err.Error()
			st.Progress = "Failed"
		default:
			st.Status = "done"
			st.Progress = "Complete"
			st.Snapshot = snap
		}
		st.UpdatedAt = time.Now().UTC()

		if cur, ok := jm.active[workspace]; ok && cur == mj {
			delete(jm.active, workspace)
		}
		jm.finished = append(jm.finished, st.clone())
		if len(jm.finished) > maxFinishedJobs {
			jm.finished = jm.finished[len(jm.finished)-maxFinishedJobs:]
		}
	}()

	return initial, nil
}

// Get returns the current status of jobID for workspace (checking active jobs first, then recent history).
func (jm *jobManager) Get(workspace, jobID string) (*JobStatus, error) {
	jm.mu.Lock()
	defer jm.mu.Unlock()

	if mj, ok := jm.active[workspace]; ok {
		if jobID == "" || mj.status.ID == jobID {
			return mj.status.clone(), nil
		}
	}
	for i := len(jm.finished) - 1; i >= 0; i-- {
		st := jm.finished[i]
		if st.Workspace == workspace && (jobID == "" || st.ID == jobID) {
			return st.clone(), nil
		}
	}
	return nil, fmt.Errorf("job %q not found for workspace %q", jobID, workspace)
}

// ActiveForWorkspace returns the currently running job summary for workspace, or nil if none is active.
func (jm *jobManager) ActiveForWorkspace(workspace string) *JobSummary {
	jm.mu.Lock()
	defer jm.mu.Unlock()

	if mj, ok := jm.active[workspace]; ok && mj.status.Status == "running" {
		return mj.status.JobSummary.cloneSummary()
	}
	return nil
}

// Cancel cancels an active background job for workspace and returns its updated status.
func (jm *jobManager) Cancel(workspace, jobID string) (*JobStatus, error) {
	jm.mu.Lock()
	defer jm.mu.Unlock()

	if mj, ok := jm.active[workspace]; ok && (jobID == "" || mj.status.ID == jobID) {
		if mj.status.Status == "running" {
			mj.status.Status = "cancelled"
			mj.status.Progress = "Cancelling..."
			mj.status.UpdatedAt = time.Now().UTC()
		}
		mj.cancel()
		return mj.status.clone(), nil
	}
	for i := len(jm.finished) - 1; i >= 0; i-- {
		st := jm.finished[i]
		if st.Workspace == workspace && (jobID == "" || st.ID == jobID) {
			return st.clone(), nil
		}
	}
	return nil, fmt.Errorf("job %q not found for workspace %q", jobID, workspace)
}
