package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sub", "cyclops.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return s, path
}

func TestCreateLoadUpdateDelete(t *testing.T) {
	s, path := openTemp(t)

	created, err := s.CreateSchedule(Schedule{Name: "nightly", Cron: "0 3 * * *", Containers: []string{"a", "b"}, Enabled: true, StopTimeoutSec: 10})
	if err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.CreatedAt.IsZero() || !created.CreatedAt.Equal(created.UpdatedAt) {
		t.Fatalf("ID and timestamps not set: %+v", created)
	}

	// Reopen from disk.
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s2.GetSchedule(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "nightly" || len(got.Containers) != 2 || got.Containers[1] != "b" || !got.Enabled {
		t.Fatalf("schedule not persisted: %+v", got)
	}

	// Update keeps CreatedAt and moves UpdatedAt.
	s2.now = func() time.Time { return created.CreatedAt.Add(time.Hour) }
	got.Name = "renamed"
	got.CreatedAt = time.Time{}
	upd, err := s2.UpdateSchedule(got)
	if err != nil {
		t.Fatal(err)
	}
	if upd.Name != "renamed" || !upd.CreatedAt.Equal(created.CreatedAt) || !upd.UpdatedAt.After(created.UpdatedAt) {
		t.Fatalf("bad update: %+v", upd)
	}

	if err := s2.AddRun(Run{ScheduleID: created.ID, Trigger: TriggerManual}); err != nil {
		t.Fatal(err)
	}
	if err := s2.DeleteSchedule(created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.GetSchedule(created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if len(s2.Runs(created.ID)) != 0 {
		t.Fatal("runs not deleted with schedule")
	}
	if err := s2.DeleteSchedule(created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if _, err := s2.UpdateSchedule(Schedule{ID: "nope"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}

	// No temp files left behind.
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("expected only cyclops.json, found %d entries", len(entries))
	}
}

func TestReturnedSchedulesAreCopies(t *testing.T) {
	s, _ := openTemp(t)
	sch, _ := s.CreateSchedule(Schedule{Name: "x", Containers: []string{"a"}})
	sch.Containers[0] = "changed"
	got, _ := s.GetSchedule(sch.ID)
	if got.Containers[0] != "a" {
		t.Fatal("caller mutated stored schedule")
	}
}

func TestListSortedByName(t *testing.T) {
	s, _ := openTemp(t)
	for _, n := range []string{"b", "C", "a"} {
		if _, err := s.CreateSchedule(Schedule{Name: n}); err != nil {
			t.Fatal(err)
		}
	}
	list := s.ListSchedules()
	if list[0].Name != "a" || list[1].Name != "b" || list[2].Name != "C" {
		t.Fatalf("not sorted: %v", list)
	}
}

func TestRunHistoryCapped(t *testing.T) {
	s, path := openTemp(t)
	sch, _ := s.CreateSchedule(Schedule{Name: "x"})
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range MaxRunsPerSchedule + 7 {
		r := Run{ScheduleID: sch.ID, StartedAt: base.Add(time.Duration(i) * time.Minute), Trigger: TriggerCron,
			Results: []Result{{Container: "a", OK: i%2 == 0}}}
		if err := s.AddRun(r); err != nil {
			t.Fatal(err)
		}
	}
	runs := s.Runs(sch.ID)
	if len(runs) != MaxRunsPerSchedule {
		t.Fatalf("want %d runs, got %d", MaxRunsPerSchedule, len(runs))
	}
	newest := base.Add(time.Duration(MaxRunsPerSchedule+6) * time.Minute)
	if !runs[0].StartedAt.Equal(newest) {
		t.Fatalf("runs not newest first: %v", runs[0].StartedAt)
	}
	if !runs[len(runs)-1].StartedAt.Equal(base.Add(7 * time.Minute)) {
		t.Fatalf("oldest runs not dropped: %v", runs[len(runs)-1].StartedAt)
	}
	last, ok := s.LastRun(sch.ID)
	if !ok || !last.StartedAt.Equal(newest) {
		t.Fatalf("bad LastRun: %+v", last)
	}

	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(s2.Runs(sch.ID)) != MaxRunsPerSchedule {
		t.Fatal("capped history not persisted")
	}
}

func TestAddRunForDeletedSchedule(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.AddRun(Run{ScheduleID: "gone"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestRunOK(t *testing.T) {
	if !(Run{Results: []Result{{OK: true}, {OK: true}}}).OK() {
		t.Fatal("all ok should be OK")
	}
	if (Run{Results: []Result{{OK: true}, {OK: false}}}).OK() {
		t.Fatal("one failure should not be OK")
	}
}

func TestOpenCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cyclops.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("expected a parse error")
	}
}
