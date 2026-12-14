package jobs

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func newManager(t *testing.T, workers int) *Manager {
	t.Helper()
	m, err := New(t.TempDir(), workers, time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m
}

// start reserves a job and queues the task that mk builds for its directory.
func start(t *testing.T, m *Manager, mk func(dir string) Task) (id, dir string) {
	t.Helper()
	id, dir, err := m.Reserve()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(id, Meta{Title: "test"}, mk(dir)); err != nil {
		t.Fatal(err)
	}
	return id, dir
}

func plain(task Task) func(string) Task {
	return func(string) Task { return task }
}

func writes(name, content string) func(string) Task {
	return func(dir string) Task {
		return func(context.Context, *Reporter) (Result, error) {
			out := filepath.Join(dir, name)
			return Result{Path: out, Name: name}, os.WriteFile(out, []byte(content), 0o600)
		}
	}
}

func waitFor(t *testing.T, m *Manager, id string, want State) Snapshot {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if snap, ok := m.Get(id); ok && snap.State == want {
			return snap
		}
		time.Sleep(2 * time.Millisecond)
	}
	snap, _ := m.Get(id)
	t.Fatalf("job never became %s; last state %q (%s)", want, snap.State, snap.Error)
	return Snapshot{}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestJobSucceeds(t *testing.T) {
	m := newManager(t, 2)
	id, dir := start(t, m, func(dir string) Task {
		return func(ctx context.Context, r *Reporter) (Result, error) {
			r.Stage("Working")
			r.Progress(0.5)
			r.Title("renamed")
			out := filepath.Join(dir, "out.bin")
			return Result{Path: out, Name: "nice name.bin"}, os.WriteFile(out, []byte("hello"), 0o600)
		}
	})

	snap := waitFor(t, m, id, Done)
	if snap.Title != "renamed" || snap.FileName != "nice name.bin" || snap.FileSize != 5 || snap.Progress != 1 {
		t.Errorf("snapshot = %+v", snap)
	}
	path, name, ok := m.File(id)
	if !ok || name != "nice name.bin" || !exists(path) {
		t.Errorf("File = %q, %q, %v", path, name, ok)
	}

	if !m.Remove(id) || exists(dir) {
		t.Error("Remove should forget the job and delete its directory")
	}
	if _, ok := m.Get(id); ok {
		t.Error("the job is still listed after Remove")
	}
}

func TestJobFailureDeletesFiles(t *testing.T) {
	m := newManager(t, 1)
	id, dir := start(t, m, func(dir string) Task {
		return func(context.Context, *Reporter) (Result, error) {
			os.WriteFile(filepath.Join(dir, "input.bin"), []byte("upload"), 0o600)
			return Result{}, errors.New("It broke.")
		}
	})
	snap := waitFor(t, m, id, Failed)
	if snap.Error != "It broke." {
		t.Errorf("error = %q", snap.Error)
	}
	if exists(dir) {
		t.Error("a failed job should not keep its files")
	}
	if _, _, ok := m.File(id); ok {
		t.Error("a failed job has no file to download")
	}
}

func TestJobPanicAndBadResults(t *testing.T) {
	m := newManager(t, 1)
	outside := filepath.Join(t.TempDir(), "elsewhere.bin")
	os.WriteFile(outside, []byte("x"), 0o600)

	tasks := map[string]Task{
		"panic":   func(context.Context, *Reporter) (Result, error) { panic("boom") },
		"outside": func(context.Context, *Reporter) (Result, error) { return Result{Path: outside, Name: "x"}, nil },
		"missing": func(context.Context, *Reporter) (Result, error) { return Result{Path: "nope", Name: "x"}, nil },
	}
	for name, task := range tasks {
		id, _ := start(t, m, plain(task))
		if snap := waitFor(t, m, id, Failed); snap.Error == "" {
			t.Errorf("%s: no error recorded", name)
		}
	}
	if !exists(outside) {
		t.Error("a file outside the job directory was touched")
	}
}

func TestCancelRunningAndQueued(t *testing.T) {
	m := newManager(t, 1)
	running := make(chan struct{})
	stopped := make(chan struct{})
	first, firstDir := start(t, m, plain(func(ctx context.Context, r *Reporter) (Result, error) {
		close(running)
		<-ctx.Done()
		close(stopped)
		return Result{}, ctx.Err()
	}))
	var ran atomic.Bool
	second, secondDir := start(t, m, plain(func(context.Context, *Reporter) (Result, error) {
		ran.Store(true)
		return Result{}, errors.New("should never run")
	}))

	<-running
	if snap, _ := m.Get(second); snap.State != Queued {
		t.Fatalf("with one worker the second job should wait, got %s", snap.State)
	}
	m.Remove(second)
	if exists(secondDir) {
		t.Error("removing a queued job should delete its directory at once")
	}

	m.Remove(first)
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("removing a running job did not cancel it")
	}
	// The worker deletes the directory after the task returns.
	for deadline := time.Now().Add(5 * time.Second); exists(firstDir) && time.Now().Before(deadline); {
		time.Sleep(2 * time.Millisecond)
	}
	if exists(firstDir) {
		t.Error("the cancelled job's directory was not deleted")
	}

	// The worker is free again and skips the removed job.
	third, _ := start(t, m, plain(func(context.Context, *Reporter) (Result, error) { return Result{}, errors.New("x") }))
	waitFor(t, m, third, Failed)
	if ran.Load() {
		t.Error("a job removed while queued still ran")
	}
}

func TestExpiry(t *testing.T) {
	m := newManager(t, 1)
	done, _ := start(t, m, writes("out.bin", "x"))
	waitFor(t, m, done, Done)

	release := make(chan struct{})
	busy, _ := start(t, m, plain(func(ctx context.Context, r *Reporter) (Result, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return Result{}, errors.New("x")
	}))
	waitFor(t, m, busy, Running)
	defer close(release)

	if ids := m.expired(time.Now().Add(59 * time.Minute)); len(ids) != 0 {
		t.Errorf("expired before the TTL: %v", ids)
	}
	// Only finished jobs expire, however long a running one has been going.
	ids := m.expired(time.Now().Add(61 * time.Minute))
	if len(ids) != 1 || ids[0] != done {
		t.Errorf("expired = %v; want only the finished job", ids)
	}
}

func TestCloseDeletesEverything(t *testing.T) {
	root := t.TempDir()
	m, err := New(root, 1, time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	id, dir := start(t, m, writes("out.bin", "x"))
	waitFor(t, m, id, Done)
	m.Close()
	if exists(dir) {
		t.Error("Close left a job directory behind")
	}
}

func TestStaleDirectoriesArePurged(t *testing.T) {
	root := t.TempDir()
	stale := filepath.Join(root, "job-0123456789abcdef0123456789abcdef")
	other := filepath.Join(root, "keep-me")
	os.MkdirAll(filepath.Join(stale, "sub"), 0o700)
	os.Mkdir(other, 0o700)

	m, err := New(root, 1, time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if exists(stale) || !exists(other) {
		t.Errorf("stale removed = %v, unrelated kept = %v", !exists(stale), exists(other))
	}
}

func TestDiscardAndIDs(t *testing.T) {
	m := newManager(t, 1)
	id, dir, err := m.Reserve()
	if err != nil {
		t.Fatal(err)
	}
	m.Discard("../../etc") // must be ignored, not turned into a path
	m.Discard(id)
	if exists(dir) {
		t.Error("Discard left the directory behind")
	}
	if _, err := m.Start("../../etc", Meta{}, nil); err == nil {
		t.Error("Start accepted an invalid id")
	}
	if m.Remove("nope") {
		t.Error("Remove reported success for an unknown job")
	}
}
