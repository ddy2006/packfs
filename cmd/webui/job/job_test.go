package job

import (
	"context"
	"errors"
	"testing"
	"time"
)

func waitStatus(t *testing.T, m *Manager, id, want string) View {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		v, err := m.Get(id)
		if err != nil {
			t.Fatalf("get job %s: %v", id, err)
		}
		if v.Status == want {
			return v
		}
		if v.Status != StatusRunning {
			t.Fatalf("job status = %s (%s), want %s", v.Status, v.Error, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
	v, _ := m.Get(id)
	t.Fatalf("timeout waiting for %s; last status=%s", want, v.Status)
	return View{}
}

func TestManagerCompletesJob(t *testing.T) {
	m := NewManager(10)
	release := make(chan struct{})
	j, err := m.Start("test", map[string]any{"x": 1}, []string{"a", "b"},
		func(ctx context.Context, j *Job) error {
			if err := j.BeginStep("a"); err != nil {
				return err
			}
			j.Log("step a")
			j.EndStep(map[string]any{"n": 1})
			<-release
			if err := j.BeginStep("b"); err != nil {
				return err
			}
			j.EndStep(nil)
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	v := waitStatus(t, m, j.ID(), StatusSucceeded)
	if len(v.Steps) != 2 || v.Steps[0].Status != StepSucceeded || v.Steps[1].Status != StepSucceeded {
		t.Fatalf("unexpected steps: %+v", v.Steps)
	}
	if v.Result != nil {
		t.Fatalf("unexpected job result: %+v", v.Result)
	}
	lines, next, dropped := j.Logs(0)
	if len(lines) != 1 || lines[0] != "step a" || next != 1 || dropped {
		t.Fatalf("unexpected logs: lines=%v next=%d dropped=%v", lines, next, dropped)
	}
}

func TestManagerRejectsConcurrentJob(t *testing.T) {
	m := NewManager(0)
	release := make(chan struct{})
	started := make(chan struct{})
	j, err := m.Start("test", nil, []string{"a"}, func(ctx context.Context, j *Job) error {
		close(started)
		<-release
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if _, err := m.Start("test", nil, []string{"a"}, func(context.Context, *Job) error { return nil }); !errors.Is(err, ErrBusy) {
		t.Fatalf("second Start error = %v, want ErrBusy", err)
	}
	close(release)
	waitStatus(t, m, j.ID(), StatusSucceeded)
	// The manager must accept a new job after the first one releases its slot.
	j2, err := m.Start("test", nil, []string{"a"}, func(context.Context, *Job) error { return nil })
	if err != nil {
		t.Fatalf("start after completion: %v", err)
	}
	waitStatus(t, m, j2.ID(), StatusSucceeded)
}

func TestManagerFailsAndSkipsRemaining(t *testing.T) {
	m := NewManager(10)
	j, err := m.Start("test", nil, []string{"a", "b"}, func(ctx context.Context, j *Job) error {
		if err := j.BeginStep("a"); err != nil {
			return err
		}
		return errors.New("boom")
	})
	if err != nil {
		t.Fatal(err)
	}
	v := waitStatus(t, m, j.ID(), StatusFailed)
	if v.Steps[0].Status != StepFailed || v.Steps[0].Error != "boom" {
		t.Fatalf("unexpected failed step: %+v", v.Steps[0])
	}
	if v.Steps[1].Status != StepSkipped {
		t.Fatalf("unexpected pending step: %+v", v.Steps[1])
	}
	if v.Error != "boom" {
		t.Fatalf("job error = %q", v.Error)
	}
}

func TestManagerCancel(t *testing.T) {
	m := NewManager(10)
	started := make(chan struct{})
	j, err := m.Start("test", nil, []string{"a", "b"}, func(ctx context.Context, j *Job) error {
		if err := j.BeginStep("a"); err != nil {
			return err
		}
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if err := m.Cancel(j.ID()); err != nil {
		t.Fatal(err)
	}
	v := waitStatus(t, m, j.ID(), StatusCanceled)
	if v.Steps[0].Status != StepCanceled || v.Steps[1].Status != StepSkipped {
		t.Fatalf("unexpected canceled steps: %+v", v.Steps)
	}
	if err := m.Cancel("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel missing error = %v", err)
	}
}

func TestLogBufferDropsOldLines(t *testing.T) {
	j := newJob("id", "test", nil, []string{"a"}, 2)
	j.Log("one")
	j.Log("two")
	j.Log("three")

	lines, next, dropped := j.Logs(0)
	if !dropped || len(lines) != 2 || lines[0] != "two" || lines[1] != "three" || next != 3 {
		t.Fatalf("unexpected trimmed logs: lines=%v next=%d dropped=%v", lines, next, dropped)
	}
	lines, next, dropped = j.Logs(1)
	if dropped || len(lines) != 2 || next != 3 {
		t.Fatalf("unexpected offset logs: lines=%v next=%d dropped=%v", lines, next, dropped)
	}
}
