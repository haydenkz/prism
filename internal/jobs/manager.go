// Package jobs runs tasks on a bounded worker pool and keeps their state in
// memory. Every job owns a directory under the manager's root; removing the
// job removes the directory.
package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type State string

const (
	Queued  State = "queued"
	Running State = "running"
	Done    State = "done"
	Failed  State = "failed"
)

const (
	dirPrefix     = "job-"
	queueCapacity = 256
)

// ErrBusy is returned by Start when too many jobs are already waiting.
var ErrBusy = errors.New("too many jobs are waiting; try again in a moment")

// Meta is what the user sees about a job before it produces anything.
type Meta struct {
	Icon   string // "link", "video", "audio" or "image"
	Title  string
	Detail string
}

// Result is the file a finished task hands back. Path must be inside the job
// directory.
type Result struct {
	Path string
	Name string
}

type Task func(ctx context.Context, r *Reporter) (Result, error)

// Snapshot is a copy of a job's state that is safe to read without locking.
type Snapshot struct {
	ID       string
	Icon     string
	Title    string
	Detail   string
	State    State
	Stage    string
	Progress float64 // 0–1, negative when unknown
	Error    string
	FileName string
	FileSize int64
}

type job struct {
	id   string
	dir  string
	meta Meta
	task Task

	// Guarded by Manager.mu.
	state    State
	stage    string
	progress float64
	err      string
	path     string
	name     string
	size     int64
	finished time.Time
	cancel   context.CancelFunc
	removed  bool
}

func (j *job) snapshot() Snapshot {
	return Snapshot{
		ID:       j.id,
		Icon:     j.meta.Icon,
		Title:    j.meta.Title,
		Detail:   j.meta.Detail,
		State:    j.state,
		Stage:    j.stage,
		Progress: j.progress,
		Error:    j.err,
		FileName: j.name,
		FileSize: j.size,
	}
}

type Manager struct {
	root string
	ttl  time.Duration
	log  *slog.Logger

	ctx  context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup

	queue chan *job

	mu    sync.Mutex
	jobs  map[string]*job
	order []string // creation order, oldest first
}

// New prepares root, deletes job directories left over from a previous run
// (their state lived in memory and is gone) and starts the workers.
func New(root string, workers int, ttl time.Duration, log *slog.Logger) (*Manager, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, fmt.Errorf("create work directory: %w", err)
	}
	stale, err := filepath.Glob(filepath.Join(root, dirPrefix+"*"))
	if err != nil {
		return nil, err
	}
	for _, dir := range stale {
		if err := os.RemoveAll(dir); err != nil {
			log.Warn("could not remove stale job directory", "dir", dir, "err", err)
		}
	}

	ctx, stop := context.WithCancel(context.Background())
	m := &Manager{
		root:  root,
		ttl:   ttl,
		log:   log,
		ctx:   ctx,
		stop:  stop,
		queue: make(chan *job, queueCapacity),
		jobs:  make(map[string]*job),
	}
	for range workers {
		m.wg.Go(m.work)
	}
	m.wg.Go(m.sweep)
	return m, nil
}

// Close cancels running tasks, waits for the workers to exit and deletes every
// job's files: the jobs themselves only exist in this process.
func (m *Manager) Close() {
	m.stop()
	m.wg.Wait()

	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.jobs {
		m.removeDir(j.dir)
	}
}

// Reserve allocates an ID and an empty directory for a job that is still being
// prepared, for example while its upload streams in. Follow it with Start or
// Discard.
func (m *Manager) Reserve() (id, dir string, err error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	id = hex.EncodeToString(buf)
	dir = m.dir(id)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", "", err
	}
	return id, dir, nil
}

// Discard deletes the directory of a reservation that never became a job.
func (m *Manager) Discard(id string) {
	m.mu.Lock()
	_, started := m.jobs[id]
	m.mu.Unlock()
	if started || !validID(id) {
		return
	}
	m.removeDir(m.dir(id))
}

// Start queues a reserved job.
func (m *Manager) Start(id string, meta Meta, task Task) (Snapshot, error) {
	if !validID(id) {
		return Snapshot{}, errors.New("invalid job id")
	}
	j := &job{id: id, dir: m.dir(id), meta: meta, task: task, state: Queued, progress: -1}

	m.mu.Lock()
	defer m.mu.Unlock()
	select {
	case m.queue <- j:
	default:
		return Snapshot{}, ErrBusy
	}
	m.jobs[id] = j
	m.order = append(m.order, id)
	return j.snapshot(), nil
}

func (m *Manager) Get(id string) (Snapshot, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return Snapshot{}, false
	}
	return j.snapshot(), true
}

// List returns every job, newest first.
func (m *Manager) List() []Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Snapshot, 0, len(m.order))
	for i := len(m.order) - 1; i >= 0; i-- {
		out = append(out, m.jobs[m.order[i]].snapshot())
	}
	return out
}

// File returns the output of a finished job.
func (m *Manager) File(id string) (path, name string, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, found := m.jobs[id]
	if !found || j.state != Done {
		return "", "", false
	}
	return j.path, j.name, true
}

// Remove forgets a job and deletes its files, cancelling it first if it is
// still running.
func (m *Manager) Remove(id string) bool {
	m.mu.Lock()
	j, ok := m.jobs[id]
	if !ok {
		m.mu.Unlock()
		return false
	}
	delete(m.jobs, id)
	for i, v := range m.order {
		if v == id {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
	j.removed = true
	running := j.cancel != nil
	if running {
		j.cancel() // the worker deletes the directory once the task has stopped
	}
	m.mu.Unlock()

	if !running {
		m.removeDir(j.dir)
	}
	return true
}

func (m *Manager) work() {
	for {
		select {
		case <-m.ctx.Done():
			return
		case j := <-m.queue:
			m.run(j)
		}
	}
}

func (m *Manager) run(j *job) {
	m.mu.Lock()
	if j.removed {
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(m.ctx)
	j.cancel = cancel
	j.state = Running
	m.mu.Unlock()

	res, err := runTask(ctx, j.task, &Reporter{m: m, j: j})
	cancel()

	var size int64
	if err == nil {
		size, err = m.checkResult(j, res)
	}

	m.mu.Lock()
	j.cancel = nil
	j.finished = time.Now()
	removed := j.removed
	switch {
	case removed:
	case err != nil:
		j.state = Failed
		j.err = err.Error()
		if errors.Is(err, context.Canceled) {
			j.err = "Cancelled."
		}
	default:
		j.state = Done
		j.progress = 1
		j.path, j.name, j.size = res.Path, res.Name, size
	}
	m.mu.Unlock()

	switch {
	case removed:
		m.removeDir(j.dir)
	case err != nil:
		// Nothing can be downloaded from a failed job; don't keep the upload around.
		m.removeDir(j.dir)
		m.log.Warn("job failed", "id", j.id, "title", j.meta.Title, "err", err)
	default:
		m.log.Info("job done", "id", j.id, "file", res.Name, "bytes", size)
	}
}

func runTask(ctx context.Context, task Task, r *Reporter) (res Result, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("Something went wrong inside Prism: %v", p)
		}
	}()
	return task(ctx, r)
}

func (m *Manager) checkResult(j *job, res Result) (int64, error) {
	rel, err := filepath.Rel(j.dir, res.Path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return 0, errors.New("Something went wrong: the result was written to the wrong place.")
	}
	info, err := os.Stat(res.Path)
	if err != nil || !info.Mode().IsRegular() {
		return 0, errors.New("Something went wrong: no file was produced.")
	}
	return info.Size(), nil
}

// sweep removes finished jobs once they are older than the TTL.
func (m *Manager) sweep() {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case now := <-tick.C:
			for _, id := range m.expired(now) {
				m.Remove(id)
			}
		}
	}
}

func (m *Manager) expired(now time.Time) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var ids []string
	for id, j := range m.jobs {
		if !j.finished.IsZero() && now.Sub(j.finished) > m.ttl {
			ids = append(ids, id)
		}
	}
	return ids
}

func (m *Manager) dir(id string) string {
	return filepath.Join(m.root, dirPrefix+id)
}

func (m *Manager) removeDir(dir string) {
	if err := os.RemoveAll(dir); err != nil {
		m.log.Warn("could not remove job directory", "dir", dir, "err", err)
	}
}

func validID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

// Reporter lets a running task publish its progress.
type Reporter struct {
	m *Manager
	j *job
}

func (r *Reporter) Stage(s string) {
	r.m.mu.Lock()
	r.j.stage = s
	r.m.mu.Unlock()
}

// Progress takes a fraction between 0 and 1; a negative value means unknown.
func (r *Reporter) Progress(f float64) {
	f = min(f, 1)
	r.m.mu.Lock()
	r.j.progress = f
	r.m.mu.Unlock()
}

func (r *Reporter) Title(s string) {
	r.m.mu.Lock()
	r.j.meta.Title = s
	r.m.mu.Unlock()
}
