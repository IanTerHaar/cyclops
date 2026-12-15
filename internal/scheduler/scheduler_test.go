package scheduler

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/IanTerHaar/cyclops/internal/docker"
	"github.com/IanTerHaar/cyclops/internal/store"
)

// fakeDocker records restarts. Names in fail return an error; while block
// is non-nil every restart waits for it to be closed.
type fakeDocker struct {
	mu       sync.Mutex
	restarts []string
	timeouts []time.Duration
	fail     map[string]error
	block    chan struct{}
	started  chan string
}

func (f *fakeDocker) ListContainers(context.Context) ([]docker.Container, error) { return nil, nil }

func (f *fakeDocker) Restart(ctx context.Context, name string, timeout time.Duration) error {
	if f.started != nil {
		f.started <- name
	}
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarts = append(f.restarts, name)
	f.timeouts = append(f.timeouts, timeout)
	return f.fail[name]
}

func (f *fakeDocker) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.restarts)
}

func setup(t *testing.T, fd *fakeDocker) (*Scheduler, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "cyclops.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := New(st, fd, time.UTC, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.Stop(ctx)
	})
	return s, st
}

func create(t *testing.T, st *store.Store, sch store.Schedule) store.Schedule {
	t.Helper()
	if sch.Cron == "" {
		sch.Cron = "0 3 * * *"
	}
	out, err := st.CreateSchedule(sch)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRestartsInOrderAndContinuesAfterFailure(t *testing.T) {
	fd := &fakeDocker{fail: map[string]error{"b": docker.ErrNotFound}}
	s, st := setup(t, fd)
	sch := create(t, st, store.Schedule{Name: "x", Containers: []string{"a", "b", "c"}, Enabled: true, StopTimeoutSec: 25})

	run := s.execute(sch, store.TriggerManual)

	if got := fd.got(); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("restart order: %v", got)
	}
	if fd.timeouts[0] != 25*time.Second {
		t.Fatalf("stop timeout not passed: %v", fd.timeouts[0])
	}
	if run.OK() || !run.Results[0].OK || run.Results[1].OK || !run.Results[2].OK {
		t.Fatalf("unexpected results: %+v", run.Results)
	}
	if run.Results[1].Error != docker.ErrNotFound.Error() {
		t.Fatalf("error not recorded: %q", run.Results[1].Error)
	}
	saved := st.Runs(sch.ID)
	if len(saved) != 1 || saved[0].Trigger != store.TriggerManual || saved[0].FinishedAt.IsZero() {
		t.Fatalf("run not saved: %+v", saved)
	}
}

func TestDefaultStopTimeout(t *testing.T) {
	fd := &fakeDocker{}
	s, st := setup(t, fd)
	sch := create(t, st, store.Schedule{Name: "x", Containers: []string{"a"}, Enabled: true})
	s.execute(sch, store.TriggerManual)
	if fd.timeouts[0] != DefaultStopTimeout {
		t.Fatalf("got %v", fd.timeouts[0])
	}
}

func TestOverlappingRunsAreSkipped(t *testing.T) {
	fd := &fakeDocker{block: make(chan struct{}), started: make(chan string, 10)}
	s, st := setup(t, fd)
	sch := create(t, st, store.Schedule{Name: "x", Containers: []string{"a"}, Enabled: true})

	if err := s.RunNow(sch.ID); err != nil {
		t.Fatal(err)
	}
	<-fd.started // first run is now inside Restart
	if !s.Running(sch.ID) {
		t.Fatal("should report running")
	}
	if err := s.RunNow(sch.ID); !errors.Is(err, ErrRunning) {
		t.Fatalf("manual overlap: want ErrRunning, got %v", err)
	}
	s.fire(sch.ID) // cron overlap: returns at once without restarting
	if len(fd.started) != 0 {
		t.Fatal("overlapping cron run was not skipped")
	}

	close(fd.block)
	waitFor(t, func() bool { return !s.Running(sch.ID) })
	if got := fd.got(); len(got) != 1 {
		t.Fatalf("want exactly one restart, got %v", got)
	}
	if n := len(st.Runs(sch.ID)); n != 1 {
		t.Fatalf("want one run recorded, got %d", n)
	}
}

func TestDisabledSchedulesDoNotFire(t *testing.T) {
	fd := &fakeDocker{}
	s, st := setup(t, fd)
	sch := create(t, st, store.Schedule{Name: "off", Containers: []string{"a"}, Enabled: false})

	if err := s.Load(); err != nil {
		t.Fatal(err)
	}
	if len(s.cron.Entries()) != 0 || !s.Next(sch.ID).IsZero() {
		t.Fatal("disabled schedule was registered")
	}
	// A schedule disabled after cron already picked it up does nothing either.
	s.fire(sch.ID)
	if len(fd.got()) != 0 {
		t.Fatal("disabled schedule fired")
	}

	// Enabling registers it; disabling again unregisters it.
	sch.Enabled = true
	if err := s.Update(sch); err != nil {
		t.Fatal(err)
	}
	if len(s.cron.Entries()) != 1 || s.Next(sch.ID).IsZero() {
		t.Fatal("enabled schedule not registered")
	}
	sch.Enabled = false
	if err := s.Update(sch); err != nil {
		t.Fatal(err)
	}
	if len(s.cron.Entries()) != 0 {
		t.Fatal("disabled schedule still registered")
	}
}

func TestCronFires(t *testing.T) {
	fd := &fakeDocker{}
	s, st := setup(t, fd)
	create(t, st, store.Schedule{Name: "fast", Cron: "@every 1s", Containers: []string{"a"}, Enabled: true})
	create(t, st, store.Schedule{Name: "off", Cron: "@every 1s", Containers: []string{"never"}, Enabled: false})
	if err := s.Load(); err != nil {
		t.Fatal(err)
	}
	s.Start()
	waitFor(t, func() bool { return len(fd.got()) > 0 })
	if slices.Contains(fd.got(), "never") {
		t.Fatal("disabled schedule fired")
	}
}

func TestRemove(t *testing.T) {
	s, st := setup(t, &fakeDocker{})
	sch := create(t, st, store.Schedule{Name: "x", Containers: []string{"a"}, Enabled: true})
	if err := s.Add(sch); err != nil {
		t.Fatal(err)
	}
	s.Remove(sch.ID)
	if len(s.cron.Entries()) != 0 {
		t.Fatal("not removed")
	}
}

func TestRunNowUnknown(t *testing.T) {
	s, _ := setup(t, &fakeDocker{})
	if err := s.RunNow("missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestValidate(t *testing.T) {
	for _, ok := range []string{"* * * * *", "0 3 * * 0", "*/15 9-17 * * 1-5", "@daily", "@hourly", "@every 90m", "CRON_TZ=Europe/London 0 3 * * *"} {
		if err := Validate(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "* * * *", "0 0 3 * * *", "61 * * * *", "@sometimes", "hello"} {
		if err := Validate(bad); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}
}

func TestNextRuns(t *testing.T) {
	from := time.Date(2026, 3, 10, 2, 30, 0, 0, time.UTC)
	got, err := NextRuns("0 3 * * *", from, 3, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	want := []time.Time{
		time.Date(2026, 3, 10, 3, 0, 0, 0, time.UTC),
		time.Date(2026, 3, 11, 3, 0, 0, 0, time.UTC),
		time.Date(2026, 3, 12, 3, 0, 0, 0, time.UTC),
	}
	if !slices.EqualFunc(got, want, time.Time.Equal) {
		t.Fatalf("got %v", got)
	}

	// Expressions are read in the scheduler's zone.
	jhb := time.FixedZone("SAST", 2*60*60)
	got, _ = NextRuns("0 3 * * *", from, 1, jhb)
	if !got[0].Equal(time.Date(2026, 3, 11, 1, 0, 0, 0, time.UTC)) {
		t.Fatalf("zone ignored: %v", got[0])
	}

	if _, err := NextRuns("nope", from, 5, time.UTC); err == nil {
		t.Fatal("expected an error")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
