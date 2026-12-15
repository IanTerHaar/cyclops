// Package scheduler fires schedules on their cron expressions and restarts
// their containers, one at a time, in the listed order.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/IanTerHaar/cyclops/internal/docker"
	"github.com/IanTerHaar/cyclops/internal/store"
)

// DefaultStopTimeout is used when a schedule has no stop timeout of its own.
const DefaultStopTimeout = 10 * time.Second

// restartGrace is added to the stop timeout to bound one restart call:
// the container also has to start again.
const restartGrace = 2 * time.Minute

// ErrRunning is returned when a schedule is asked to run while it already is.
var ErrRunning = errors.New("schedule is already running")

// parser accepts standard 5-field expressions, descriptors such as @daily
// and @every 1h, and an optional CRON_TZ= or TZ= prefix.
var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// Validate checks a cron expression.
func Validate(expr string) error {
	_, err := parser.Parse(expr)
	return err
}

// NextRuns returns the next n times expr fires after from, in loc.
func NextRuns(expr string, from time.Time, n int, loc *time.Location) ([]time.Time, error) {
	sched, err := parser.Parse(expr)
	if err != nil {
		return nil, err
	}
	out := make([]time.Time, 0, n)
	t := from.In(loc)
	for range n {
		t = sched.Next(t)
		if t.IsZero() {
			break
		}
		out = append(out, t)
	}
	return out, nil
}

// Scheduler is safe for concurrent use.
type Scheduler struct {
	store  *store.Store
	docker docker.Restarter
	log    *slog.Logger
	cron   *cron.Cron
	loc    *time.Location
	now    func() time.Time

	mu      sync.Mutex
	entries map[string]cron.EntryID // schedule ID -> cron entry
	running map[string]bool
	wg      sync.WaitGroup
}

// New creates a scheduler that interprets cron expressions in loc.
func New(st *store.Store, d docker.Restarter, loc *time.Location, log *slog.Logger) *Scheduler {
	if loc == nil {
		loc = time.Local
	}
	if log == nil {
		log = slog.Default()
	}
	return &Scheduler{
		store:   st,
		docker:  d,
		log:     log,
		loc:     loc,
		now:     time.Now,
		cron:    cron.New(cron.WithParser(parser), cron.WithLocation(loc)),
		entries: map[string]cron.EntryID{},
		running: map[string]bool{},
	}
}

// Location is the time zone cron expressions are read in.
func (s *Scheduler) Location() *time.Location { return s.loc }

// Load registers every schedule in the store.
func (s *Scheduler) Load() error {
	var errs []error
	for _, sch := range s.store.ListSchedules() {
		if err := s.Update(sch); err != nil {
			errs = append(errs, fmt.Errorf("schedule %q: %w", sch.Name, err))
		}
	}
	return errors.Join(errs...)
}

// Start starts firing schedules.
func (s *Scheduler) Start() { s.cron.Start() }

// Stop stops firing schedules and waits, until ctx is done, for running ones to finish.
func (s *Scheduler) Stop(ctx context.Context) {
	cronDone := s.cron.Stop()
	done := make(chan struct{})
	go func() {
		<-cronDone.Done()
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		s.log.Warn("stopped before every run had finished")
	}
}

// Add registers a new schedule. It is the same as Update.
func (s *Scheduler) Add(sch store.Schedule) error { return s.Update(sch) }

// Update (re)registers a schedule after it was created or changed.
// A disabled schedule is unregistered.
func (s *Scheduler) Update(sch store.Schedule) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeLocked(sch.ID)
	if !sch.Enabled {
		return nil
	}
	id := sch.ID
	entry, err := s.cron.AddFunc(sch.Cron, func() { s.fire(id) })
	if err != nil {
		return err
	}
	s.entries[id] = entry
	return nil
}

// Remove unregisters a schedule. A run already under way finishes.
func (s *Scheduler) Remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeLocked(id)
}

func (s *Scheduler) removeLocked(id string) {
	if e, ok := s.entries[id]; ok {
		s.cron.Remove(e)
		delete(s.entries, id)
	}
}

// Next is the next time a schedule fires; zero if it is not registered.
func (s *Scheduler) Next(id string) time.Time {
	s.mu.Lock()
	e, ok := s.entries[id]
	s.mu.Unlock()
	if !ok {
		return time.Time{}
	}
	if next := s.cron.Entry(e).Next; !next.IsZero() {
		return next
	}
	// Before Start, cron has not worked out Next yet.
	sch, err := s.store.GetSchedule(id)
	if err != nil {
		return time.Time{}
	}
	runs, err := NextRuns(sch.Cron, s.now(), 1, s.loc)
	if err != nil || len(runs) == 0 {
		return time.Time{}
	}
	return runs[0]
}

// Running reports whether a schedule is being run right now.
func (s *Scheduler) Running(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running[id]
}

// RunNow starts a manual run in the background. It returns ErrRunning if
// the schedule is already running and store.ErrNotFound if it does not exist.
func (s *Scheduler) RunNow(id string) error {
	sch, err := s.store.GetSchedule(id)
	if err != nil {
		return err
	}
	if !s.begin(id) {
		return ErrRunning
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.end(id)
		s.execute(sch, store.TriggerManual)
	}()
	return nil
}

// fire is called by cron. The schedule is read again so the run uses its
// current containers, and nothing happens if it was disabled or deleted.
func (s *Scheduler) fire(id string) {
	sch, err := s.store.GetSchedule(id)
	if err != nil || !sch.Enabled {
		return
	}
	if !s.begin(id) {
		s.log.Warn("skipping run: the previous run is still going", "schedule", sch.Name, "id", id)
		return
	}
	s.wg.Add(1)
	defer s.wg.Done()
	defer s.end(id)
	s.execute(sch, store.TriggerCron)
}

func (s *Scheduler) begin(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running[id] {
		return false
	}
	s.running[id] = true
	return true
}

func (s *Scheduler) end(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.running, id)
}

// execute restarts each container in order. A failure is recorded and the
// run carries on with the next container.
func (s *Scheduler) execute(sch store.Schedule, trigger store.Trigger) store.Run {
	timeout := DefaultStopTimeout
	if sch.StopTimeoutSec > 0 {
		timeout = time.Duration(sch.StopTimeoutSec) * time.Second
	}
	run := store.Run{ScheduleID: sch.ID, StartedAt: s.now().UTC(), Trigger: trigger, Results: []store.Result{}}
	s.log.Info("run started", "schedule", sch.Name, "trigger", trigger, "containers", sch.Containers)

	for _, name := range sch.Containers {
		ctx, cancel := context.WithTimeout(context.Background(), timeout+restartGrace)
		err := s.docker.Restart(ctx, name, timeout)
		cancel()
		res := store.Result{Container: name, OK: err == nil}
		if err != nil {
			res.Error = err.Error()
			s.log.Error("restart failed", "schedule", sch.Name, "container", name, "err", err)
		} else {
			s.log.Info("restarted", "schedule", sch.Name, "container", name)
		}
		run.Results = append(run.Results, res)
	}

	run.FinishedAt = s.now().UTC()
	if err := s.store.AddRun(run); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.log.Error("could not save run", "schedule", sch.Name, "err", err)
	}
	s.log.Info("run finished", "schedule", sch.Name, "ok", run.OK(), "took", run.FinishedAt.Sub(run.StartedAt).Round(time.Millisecond))
	return run
}
