// Package job models a measurement job: its configuration, an explicit
// lifecycle, and a tick scheduler that calls rosetta.Engine per tick. The
// engine itself is unchanged.
package job

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sebrandon1/rosetta"
	"github.com/sebrandon1/rosetta/scope"
)

// State is a job's lifecycle state.
type State string

// Job states.
const (
	StatePending   State = "PENDING"
	StateRunning   State = "RUNNING"
	StateSuspended State = "SUSPENDED"
	StateCompleted State = "COMPLETED"
	StateFailed    State = "FAILED"
)

// ErrIllegalTransition is returned when a move is not in the transition table.
var ErrIllegalTransition = errors.New("illegal job transition")

// transitions is the complete set of legal moves.
var transitions = map[State][]State{
	StatePending:   {StateRunning, StateCompleted},
	StateRunning:   {StateSuspended, StateCompleted, StateFailed},
	StateSuspended: {StateRunning, StateCompleted},
}

// Config describes a job.
type Config struct {
	JobID         string
	DefinitionIDs []string
	Clusters      []scope.Cluster
	Interval      time.Duration
	ReportingMode string
}

// Clock drives tick scheduling and timestamps. The zero value is not usable;
// use RealClock.
type Clock interface {
	Now() time.Time
	After(time.Duration) <-chan time.Time
}

// RealClock is the wall clock.
type RealClock struct{}

// Now returns the current time.
func (RealClock) Now() time.Time { return time.Now() }

// After waits for the duration.
func (RealClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Job is a measurement job. Methods are safe for concurrent use.
type Job struct {
	cfg     Config
	engine  *rosetta.Engine
	clock   Clock
	mu      sync.Mutex
	state   State
	lastErr error
}

// New validates cfg and returns a pending job. Engine behavior is untouched;
// the engine is only called from Tick and Run.
func New(cfg Config, engine *rosetta.Engine, clock Clock) (*Job, error) {
	switch {
	case engine == nil:
		return nil, fmt.Errorf("job: %w: engine", rosetta.ErrIncompleteEngine)
	case cfg.JobID == "":
		return nil, errors.New("job: JobID is required")
	case len(cfg.DefinitionIDs) == 0:
		return nil, errors.New("job: no definitions")
	case len(cfg.Clusters) == 0:
		return nil, errors.New("job: no clusters")
	case cfg.Interval <= 0:
		return nil, errors.New("job: Interval must be positive")
	}
	if clock == nil {
		clock = RealClock{}
	}
	return &Job{cfg: cfg, engine: engine, clock: clock, state: StatePending}, nil
}

// Config returns the job's configuration.
func (j *Job) Config() Config { return j.cfg }

// State returns the current state.
func (j *Job) State() State {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.state
}

// Err returns the error that moved the job to FAILED, if any.
func (j *Job) Err() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.lastErr
}

// Start moves a pending job to RUNNING.
func (j *Job) Start() error { return j.move(StateRunning) }

// Suspend moves a running job to SUSPENDED.
func (j *Job) Suspend() error { return j.move(StateSuspended) }

// Resume moves a suspended job back to RUNNING.
func (j *Job) Resume() error { return j.move(StateRunning) }

// Stop moves the job to COMPLETED from any non-terminal state.
func (j *Job) Stop() error { return j.move(StateCompleted) }

func (j *Job) move(to State) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, legal := range transitions[j.state] {
		if legal == to {
			j.state = to
			return nil
		}
	}
	return fmt.Errorf("%w: %s -> %s", ErrIllegalTransition, j.state, to)
}

// Tick evaluates the job once. It is legal only while RUNNING.
func (j *Job) Tick(ctx context.Context) (rosetta.Result, error) {
	j.mu.Lock()
	state := j.state
	j.mu.Unlock()
	if state != StateRunning {
		return rosetta.Result{}, fmt.Errorf("%w: tick while %s", ErrIllegalTransition, state)
	}
	res, err := j.engine.Evaluate(ctx, rosetta.Request{
		JobID:         j.cfg.JobID,
		DefinitionIDs: j.cfg.DefinitionIDs,
		Clusters:      j.cfg.Clusters,
		At:            j.clock.Now(),
	})
	if err != nil {
		j.mu.Lock()
		j.state = StateFailed
		j.lastErr = err
		j.mu.Unlock()
	}
	return res, err
}

// Run ticks until the context is cancelled or the job leaves RUNNING, calling
// handle for each result. It returns the context error on cancellation.
func (j *Job) Run(ctx context.Context, handle func(rosetta.Result)) error {
	for {
		select {
		case <-ctx.Done():
			_ = j.Stop()
			return ctx.Err()
		case <-j.clock.After(j.cfg.Interval):
			if j.State() != StateRunning {
				return nil
			}
			res, err := j.Tick(ctx)
			if err != nil {
				return err
			}
			if handle != nil {
				handle(res)
			}
		}
	}
}
