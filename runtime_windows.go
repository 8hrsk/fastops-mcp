package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// All state is per stdio process. Metrics retain no arguments or file contents.
type toolMetric struct {
	calls, failures, bytes int64
	elapsed                time.Duration
}
type counters struct {
	mu     sync.Mutex
	byName map[string]toolMetric
}

func (c *counters) record(name string, start time.Time, n int, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byName == nil {
		c.byName = make(map[string]toolMetric)
	}
	m := c.byName[name]
	m.calls++
	if err != nil {
		m.failures++
	}
	m.bytes += int64(n)
	m.elapsed += time.Since(start)
	c.byName[name] = m
}

type Empty struct{}

func (w *workspace) metrics(_ context.Context, _ Empty) (string, error) {
	c := &w.stats
	c.mu.Lock()
	defer c.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "fastops %s %s\ntool calls errors avg_ms bytes", version, w.profile)
	for _, key := range slices.Sorted(maps.Keys(c.byName)) {
		m := c.byName[key]
		fmt.Fprintf(&b, "\n%s %d %d %.3f %d", key, m.calls, m.failures, float64(m.elapsed.Microseconds())/1000/float64(m.calls), m.bytes)
	}
	return b.String(), nil
}

type task struct {
	cancel   context.CancelFunc
	done     chan struct{}
	text     string
	err      error
	finished time.Time
}
type taskStore struct {
	mu      sync.Mutex
	tasks   map[uint64]*task
	next    uint64
	stopped bool
	wg      sync.WaitGroup
}

func (s *taskStore) sweep() {
	for id, t := range s.tasks {
		if !t.finished.IsZero() && time.Since(t.finished) > 10*time.Minute {
			delete(s.tasks, id)
		}
	}
}
func (s *taskStore) shutdown() {
	s.mu.Lock()
	s.stopped = true
	for _, t := range s.tasks {
		t.cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}
func (w *workspace) startTask(ctx context.Context, in Command) (string, error) {
	if err := in.validate(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s := &w.jobs
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return "", fmt.Errorf("server stopping")
	}
	if s.tasks == nil {
		s.tasks = make(map[uint64]*task)
	}
	s.sweep()
	if len(s.tasks) >= 32 {
		var victim uint64
		for id, t := range s.tasks {
			if !t.finished.IsZero() && (victim == 0 || t.finished.Before(s.tasks[victim].finished)) {
				victim = id
			}
		}
		if victim == 0 {
			return "", fmt.Errorf("too many pending tasks")
		}
		delete(s.tasks, victim)
	}
	jobCtx, cancel := context.WithCancel(context.Background())
	t := &task{cancel: cancel, done: make(chan struct{})}
	s.next++
	s.tasks[s.next] = t
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		started := time.Now()
		out, err := w.run(jobCtx, in)
		w.stats.record("async_run", started, len(out), err)
		s.mu.Lock()
		defer s.mu.Unlock()
		t.text, t.err, t.finished = out, err, time.Now()
		close(t.done)
	}()
	return fmt.Sprintf("job=%d", s.next), nil
}

type Job struct {
	ID     uint64 `json:"id"`
	Wait   int    `json:"wait_ms,omitempty"`
	Cancel bool   `json:"cancel,omitempty"`
}

func (w *workspace) job(ctx context.Context, in Job) (string, error) {
	if in.Wait < 0 || in.Wait > 30000 {
		return "", fmt.Errorf("wait_ms must be 0..30000")
	}
	s := &w.jobs
	s.mu.Lock()
	s.sweep()
	t := s.tasks[in.ID]
	s.mu.Unlock()
	if t == nil {
		return "", fmt.Errorf("unknown or expired job")
	}
	if in.Cancel {
		t.cancel()
	}
	if in.Wait > 0 {
		timer := time.NewTimer(time.Duration(in.Wait) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-t.done:
		case <-ctx.Done():
			return "", ctx.Err()
		case <-timer.C:
		}
	}
	select {
	case <-t.done:
		if t.err != nil {
			return t.text, t.err
		}
		return "done\n" + t.text, nil
	default:
		if in.Cancel {
			return "cancelling", nil
		}
		return "running", nil
	}
}
