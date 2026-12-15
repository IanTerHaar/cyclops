// Package store keeps schedules and their run history in a single JSON file.
//
// Every change is written to a temporary file in the same directory, synced,
// and renamed over the old file, so a crash never leaves a half-written file.
package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// MaxRunsPerSchedule is how many runs of each schedule are kept.
const MaxRunsPerSchedule = 50

// ErrNotFound is returned when a schedule does not exist.
var ErrNotFound = errors.New("schedule not found")

// Trigger says what started a run.
type Trigger string

// Run triggers.
const (
	TriggerCron   Trigger = "cron"
	TriggerManual Trigger = "manual"
)

// Schedule restarts a list of containers, in order, whenever Cron fires.
type Schedule struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Cron           string    `json:"cron"`
	Containers     []string  `json:"containers"`
	Enabled        bool      `json:"enabled"`
	StopTimeoutSec int       `json:"stopTimeoutSec"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// Result is the outcome of restarting one container.
type Result struct {
	Container string `json:"container"`
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
}

// Run is one execution of a schedule.
type Run struct {
	ScheduleID string    `json:"scheduleId"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt"`
	Trigger    Trigger   `json:"trigger"`
	Results    []Result  `json:"results"`
}

// OK reports whether every container in the run restarted.
func (r Run) OK() bool {
	for _, res := range r.Results {
		if !res.OK {
			return false
		}
	}
	return true
}

type fileData struct {
	Version   int              `json:"version"`
	Schedules []Schedule       `json:"schedules"`
	Runs      map[string][]Run `json:"runs"` // schedule ID -> runs, oldest first
}

// Store is safe for concurrent use.
type Store struct {
	mu   sync.Mutex
	path string
	data fileData
	now  func() time.Time
}

// Open loads the store at path, or starts an empty one if the file does not exist.
func Open(path string) (*Store, error) {
	s := &Store{path: path, now: time.Now, data: fileData{Version: 1, Runs: map[string][]Run{}}}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if err := json.Unmarshal(b, &s.data); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if s.data.Runs == nil {
		s.data.Runs = map[string][]Run{}
	}
	return s, nil
}

// ListSchedules returns every schedule, sorted by name.
func (s *Store) ListSchedules() []Schedule {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Schedule, len(s.data.Schedules))
	for i, sch := range s.data.Schedules {
		out[i] = cloneSchedule(sch)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

// GetSchedule returns the schedule with the given ID.
func (s *Store) GetSchedule(id string) (Schedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexOf(id)
	if i < 0 {
		return Schedule{}, ErrNotFound
	}
	return cloneSchedule(s.data.Schedules[i]), nil
}

// CreateSchedule stores a new schedule, giving it an ID and timestamps.
func (s *Store) CreateSchedule(sch Schedule) (Schedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := newID()
	if err != nil {
		return Schedule{}, err
	}
	now := s.now().UTC()
	sch = cloneSchedule(sch)
	sch.ID, sch.CreatedAt, sch.UpdatedAt = id, now, now
	s.data.Schedules = append(s.data.Schedules, sch)
	if err := s.save(); err != nil {
		s.data.Schedules = s.data.Schedules[:len(s.data.Schedules)-1]
		return Schedule{}, err
	}
	return cloneSchedule(sch), nil
}

// UpdateSchedule replaces the schedule with sch.ID, keeping its CreatedAt.
func (s *Store) UpdateSchedule(sch Schedule) (Schedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexOf(sch.ID)
	if i < 0 {
		return Schedule{}, ErrNotFound
	}
	old := s.data.Schedules[i]
	sch = cloneSchedule(sch)
	sch.CreatedAt = old.CreatedAt
	sch.UpdatedAt = s.now().UTC()
	s.data.Schedules[i] = sch
	if err := s.save(); err != nil {
		s.data.Schedules[i] = old
		return Schedule{}, err
	}
	return cloneSchedule(sch), nil
}

// DeleteSchedule removes a schedule and its run history.
func (s *Store) DeleteSchedule(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexOf(id)
	if i < 0 {
		return ErrNotFound
	}
	oldSchedules := slices.Clone(s.data.Schedules)
	oldRuns, hadRuns := s.data.Runs[id]
	s.data.Schedules = slices.Delete(s.data.Schedules, i, i+1)
	delete(s.data.Runs, id)
	if err := s.save(); err != nil {
		s.data.Schedules = oldSchedules
		if hadRuns {
			s.data.Runs[id] = oldRuns
		}
		return err
	}
	return nil
}

// AddRun records a run, keeping only the newest MaxRunsPerSchedule runs of its schedule.
// Runs of schedules that were deleted in the meantime are dropped.
func (s *Store) AddRun(run Run) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.indexOf(run.ScheduleID) < 0 {
		return ErrNotFound
	}
	old := s.data.Runs[run.ScheduleID]
	runs := append(slices.Clone(old), cloneRun(run))
	if len(runs) > MaxRunsPerSchedule {
		runs = runs[len(runs)-MaxRunsPerSchedule:]
	}
	s.data.Runs[run.ScheduleID] = runs
	if err := s.save(); err != nil {
		s.data.Runs[run.ScheduleID] = old
		return err
	}
	return nil
}

// Runs returns the run history of a schedule, newest first.
func (s *Store) Runs(id string) []Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	runs := s.data.Runs[id]
	out := make([]Run, len(runs))
	for i, r := range runs {
		out[len(runs)-1-i] = cloneRun(r)
	}
	return out
}

// LastRun returns the newest run of a schedule.
func (s *Store) LastRun(id string) (Run, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	runs := s.data.Runs[id]
	if len(runs) == 0 {
		return Run{}, false
	}
	return cloneRun(runs[len(runs)-1]), true
}

func (s *Store) indexOf(id string) int {
	return slices.IndexFunc(s.data.Schedules, func(sch Schedule) bool { return sch.ID == id })
}

// save writes the data atomically. The caller holds s.mu.
func (s *Store) save() error {
	b, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".cyclops-*.json.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // no-op once renamed
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("save %s: %w", s.path, err)
	}
	return nil
}

func newID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func cloneSchedule(s Schedule) Schedule {
	s.Containers = slices.Clone(s.Containers)
	if s.Containers == nil {
		s.Containers = []string{}
	}
	return s
}

func cloneRun(r Run) Run {
	r.Results = slices.Clone(r.Results)
	if r.Results == nil {
		r.Results = []Result{}
	}
	return r
}
