package job

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// ErrBusy is returned when another job is already running.
var ErrBusy = errors.New("job already running")

// ErrNotFound is returned when a job ID is unknown.
var ErrNotFound = errors.New("job not found")

// Manager owns the in-process job registry and enforces one active job.
type Manager struct {
	mu      sync.Mutex
	jobs    map[string]*Job
	active  string
	maxLogs int
	seq     atomic.Uint64
}

// NewManager creates a job manager. maxLogs <= 0 uses the default (2000).
func NewManager(maxLogs int) *Manager {
	return &Manager{
		jobs:    make(map[string]*Job),
		maxLogs: maxLogs,
	}
}

// Start creates and starts a job. The run function executes in a goroutine;
// when it returns nil the job succeeds, and when it returns an error the job
// fails. The caller may also call Job.Fail/Complete/Cancel explicitly.
func (m *Manager) Start(typ string, params map[string]any, steps []string,
	run func(context.Context, *Job) error) (*Job, error) {
	if run == nil {
		return nil, fmt.Errorf("job run function is nil")
	}
	if len(steps) == 0 {
		return nil, fmt.Errorf("job has no steps")
	}

	m.mu.Lock()
	if m.active != "" {
		m.mu.Unlock()
		return nil, ErrBusy
	}
	id := m.nextID()
	j := newJob(id, typ, params, steps, m.maxLogs)
	ctx, cancel := context.WithCancel(context.Background())
	j.cancel = cancel
	j.startedAt = time.Now().UTC()
	m.jobs[id] = j
	m.active = id
	m.mu.Unlock()

	go func() {
		defer m.finish(id)
		defer func() {
			if r := recover(); r != nil {
				j.Fail(fmt.Errorf("job panic: %v", r))
			}
		}()
		if err := run(ctx, j); err != nil {
			j.Fail(err)
			return
		}
		j.Complete(nil)
	}()
	return j, nil
}

// Get returns a snapshot of one job.
func (m *Manager) Get(id string) (View, error) {
	m.mu.Lock()
	j := m.jobs[id]
	m.mu.Unlock()
	if j == nil {
		return View{}, ErrNotFound
	}
	return j.View(), nil
}

// List returns all current jobs, newest first.
func (m *Manager) List() []View {
	m.mu.Lock()
	jobs := make([]*Job, 0, len(m.jobs))
	for _, j := range m.jobs {
		jobs = append(jobs, j)
	}
	m.mu.Unlock()

	out := make([]View, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, j.View())
	}
	sort.Slice(out, func(i, k int) bool {
		return out[i].CreatedAt.After(out[k].CreatedAt)
	})
	return out
}

// Cancel requests cancellation of one job.
func (m *Manager) Cancel(id string) error {
	m.mu.Lock()
	j := m.jobs[id]
	m.mu.Unlock()
	if j == nil {
		return ErrNotFound
	}
	j.Cancel()
	return nil
}

// Logs returns a page of one job's in-memory log.
func (m *Manager) Logs(id string, offset int) ([]string, int, bool, error) {
	m.mu.Lock()
	j := m.jobs[id]
	m.mu.Unlock()
	if j == nil {
		return nil, 0, false, ErrNotFound
	}
	lines, next, dropped := j.Logs(offset)
	return lines, next, dropped, nil
}

func (m *Manager) finish(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active == id {
		m.active = ""
	}
}

func (m *Manager) nextID() string {
	return fmt.Sprintf("j-%d-%d", time.Now().UnixNano(), m.seq.Add(1))
}
