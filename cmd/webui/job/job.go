// Package job implements the in-memory job state used by the WebUI workflow.
//
// It is intentionally small: one process, one active job, no persistence.
// Production orchestration is handled outside the WebUI by scalebox.
package job

import (
	"context"
	"fmt"
	"maps"
	"sync"
	"time"
)

// Job and step status values. They are plain strings so they can be returned
// directly by the REST API.
const (
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusCanceled  = "canceled"

	StepPending   = "pending"
	StepRunning   = "running"
	StepSucceeded = "succeeded"
	StepFailed    = "failed"
	StepCanceled  = "canceled"
	StepSkipped   = "skipped"
)

const defaultMaxLogs = 2000

// StepView is a point-in-time copy of one step.
type StepView struct {
	Name       string         `json:"name"`
	Status     string         `json:"status"`
	StartedAt  time.Time      `json:"started_at,omitzero"`
	FinishedAt time.Time      `json:"finished_at,omitzero"`
	Result     map[string]any `json:"result,omitempty"`
	Error      string         `json:"error,omitempty"`
}

// View is a point-in-time copy of a job, safe to serialize from a handler.
type View struct {
	ID          string         `json:"id"`
	Type        string         `json:"type"`
	Status      string         `json:"status"`
	CurrentStep string         `json:"current_step,omitempty"`
	Steps       []StepView     `json:"steps"`
	Params      map[string]any `json:"params,omitempty"`
	Result      map[string]any `json:"result,omitempty"`
	Error       string         `json:"error,omitempty"`
	CreatedAt   time.Time      `json:"created_at"`
	StartedAt   time.Time      `json:"started_at,omitzero"`
	FinishedAt  time.Time      `json:"finished_at,omitzero"`
}

type step struct {
	name       string
	status     string
	startedAt  time.Time
	finishedAt time.Time
	result     map[string]any
	err        string
}

// Job is one in-memory run. Its state is guarded by mu because the pipeline
// goroutine and HTTP handlers access it concurrently.
type Job struct {
	mu sync.Mutex

	id          string
	typ         string
	status      string
	currentStep string
	steps       []step
	params      map[string]any
	result      map[string]any
	err         string

	createdAt  time.Time
	startedAt  time.Time
	finishedAt time.Time

	logs    []string
	logBase int
	maxLogs int
	cancel  context.CancelFunc
}

func newJob(id, typ string, params map[string]any, stepNames []string, maxLogs int) *Job {
	if maxLogs <= 0 {
		maxLogs = defaultMaxLogs
	}
	steps := make([]step, 0, len(stepNames))
	for _, name := range stepNames {
		steps = append(steps, step{name: name, status: StepPending})
	}
	return &Job{
		id:        id,
		typ:       typ,
		status:    StatusRunning,
		steps:     steps,
		params:    cloneMap(params),
		createdAt: time.Now().UTC(),
		maxLogs:   maxLogs,
	}
}

// ID returns the job identifier.
func (j *Job) ID() string { return j.id }

// Params returns a copy of the workflow request stored with the job.
func (j *Job) Params() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	return cloneMap(j.params)
}

// BeginStep marks the named step as running.
func (j *Job) BeginStep(name string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status != StatusRunning {
		return fmt.Errorf("job is %s", j.status)
	}
	for i := range j.steps {
		if j.steps[i].name != name {
			continue
		}
		j.steps[i].status = StepRunning
		j.steps[i].startedAt = time.Now().UTC()
		j.currentStep = name
		return nil
	}
	return fmt.Errorf("unknown job step %q", name)
}

// EndStep marks the current step as succeeded and stores its result.
func (j *Job) EndStep(result map[string]any) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.currentStep == "" {
		return
	}
	for i := range j.steps {
		if j.steps[i].name != j.currentStep {
			continue
		}
		j.steps[i].status = StepSucceeded
		j.steps[i].finishedAt = time.Now().UTC()
		j.steps[i].result = cloneMap(result)
		j.currentStep = ""
		return
	}
}

// Fail marks the current step and the job as failed, and skips remaining
// pending steps. It is idempotent.
func (j *Job) Fail(err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status == StatusSucceeded || j.status == StatusCanceled || j.status == StatusFailed {
		return
	}
	if err == nil {
		err = fmt.Errorf("job failed")
	}
	j.err = err.Error()
	j.finishedAt = time.Now().UTC()
	j.markCurrentStep(StepFailed, j.err)
	j.skipPending()
	j.status = StatusFailed
}

// Complete marks the job as succeeded and skips any pending steps.
func (j *Job) Complete(result map[string]any) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status != StatusRunning {
		return
	}
	j.markCurrentStep(StepSucceeded, "")
	j.status = StatusSucceeded
	j.result = cloneMap(result)
	j.finishedAt = time.Now().UTC()
	j.skipPending()
}

// Cancel requests cancellation and marks the job as canceled. The active CLI
// process is terminated through the job context.
func (j *Job) Cancel() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status != StatusRunning {
		return
	}
	if j.cancel != nil {
		j.cancel()
	}
	j.status = StatusCanceled
	j.err = "canceled"
	j.finishedAt = time.Now().UTC()
	j.markCurrentStep(StepCanceled, "canceled")
	j.skipPending()
}

// Log appends one line to the bounded in-memory log.
func (j *Job) Log(line string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.logs = append(j.logs, line)
	if len(j.logs) > j.maxLogs {
		drop := len(j.logs) - j.maxLogs
		j.logs = append([]string(nil), j.logs[drop:]...)
		j.logBase += drop
	}
}

// Logs returns lines starting at offset. dropped is true when offset refers
// to lines that have already been trimmed from the buffer.
func (j *Job) Logs(offset int) (lines []string, next int, dropped bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if offset < j.logBase {
		offset = j.logBase
		dropped = true
	}
	if offset > j.logBase+len(j.logs) {
		offset = j.logBase + len(j.logs)
	}
	start := offset - j.logBase
	lines = append([]string(nil), j.logs[start:]...)
	return lines, offset + len(lines), dropped
}

// View returns a copy of the job state.
func (j *Job) View() View {
	j.mu.Lock()
	defer j.mu.Unlock()
	steps := make([]StepView, len(j.steps))
	for i, s := range j.steps {
		steps[i] = StepView{
			Name:       s.name,
			Status:     s.status,
			StartedAt:  s.startedAt,
			FinishedAt: s.finishedAt,
			Result:     cloneMap(s.result),
			Error:      s.err,
		}
	}
	return View{
		ID:          j.id,
		Type:        j.typ,
		Status:      j.status,
		CurrentStep: j.currentStep,
		Steps:       steps,
		Params:      cloneMap(j.params),
		Result:      cloneMap(j.result),
		Error:       j.err,
		CreatedAt:   j.createdAt,
		StartedAt:   j.startedAt,
		FinishedAt:  j.finishedAt,
	}
}

func (j *Job) markCurrentStep(status, message string) {
	if j.currentStep == "" {
		return
	}
	for i := range j.steps {
		if j.steps[i].name != j.currentStep {
			continue
		}
		j.steps[i].status = status
		j.steps[i].finishedAt = time.Now().UTC()
		j.steps[i].err = message
		j.currentStep = ""
		return
	}
}

func (j *Job) skipPending() {
	for i := range j.steps {
		if j.steps[i].status == StepPending {
			j.steps[i].status = StepSkipped
		}
	}
}

func cloneMap(in map[string]any) map[string]any {
	return maps.Clone(in)
}
