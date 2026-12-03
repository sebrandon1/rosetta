package job

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sebrandon1/rosetta"
	"github.com/sebrandon1/rosetta/project"
	"github.com/sebrandon1/rosetta/scope"
	"github.com/sebrandon1/rosetta/thanos"
)

type emptyQuerier struct{}

func (emptyQuerier) Query(context.Context, string, time.Time) (thanos.Result, error) {
	return thanos.Result{}, nil
}

type fakeClock struct {
	now   time.Time
	ticks chan time.Time
}

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) After(time.Duration) <-chan time.Time { return c.ticks }

func TestTransitions(t *testing.T) {
	cases := []struct {
		name string
		from State
		move func(*Job) error
		want State
	}{
		{"start", StatePending, (*Job).Start, StateRunning},
		{"suspend", StateRunning, (*Job).Suspend, StateSuspended},
		{"resume", StateSuspended, (*Job).Resume, StateRunning},
		{"stop pending", StatePending, (*Job).Stop, StateCompleted},
		{"stop running", StateRunning, (*Job).Stop, StateCompleted},
		{"stop suspended", StateSuspended, (*Job).Stop, StateCompleted},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			j := newJob(t)
			j.state = tc.from
			if err := tc.move(j); err != nil {
				t.Fatal(err)
			}
			if j.State() != tc.want {
				t.Errorf("state = %s, want %s", j.State(), tc.want)
			}
		})
	}
}

func TestIllegalTransitions(t *testing.T) {
	cases := []struct {
		name string
		from State
		move func(*Job) error
	}{
		{"start twice", StateRunning, (*Job).Start},
		{"resume running", StateRunning, (*Job).Resume},
		{"suspend pending", StatePending, (*Job).Suspend},
		{"start completed", StateCompleted, (*Job).Start},
		{"stop completed", StateCompleted, (*Job).Stop},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			j := newJob(t)
			j.state = tc.from
			if err := tc.move(j); !errors.Is(err, ErrIllegalTransition) {
				t.Fatalf("err = %v, want ErrIllegalTransition", err)
			}
		})
	}
}

func TestNewValidatesConfig(t *testing.T) {
	eng := testEngine(t)
	good := Config{JobID: "j", DefinitionIDs: []string{"d"}, Clusters: []scope.Cluster{{Name: "c"}}, Interval: time.Minute}
	if _, err := New(good, eng, nil); err != nil {
		t.Fatal(err)
	}
	bad := []Config{
		{DefinitionIDs: good.DefinitionIDs, Clusters: good.Clusters, Interval: time.Minute},
		{JobID: "j", Clusters: good.Clusters, Interval: time.Minute},
		{JobID: "j", DefinitionIDs: good.DefinitionIDs, Interval: time.Minute},
		{JobID: "j", DefinitionIDs: good.DefinitionIDs, Clusters: good.Clusters},
	}
	for _, cfg := range bad {
		if _, err := New(cfg, eng, nil); err == nil {
			t.Errorf("New(%+v) succeeded, want error", cfg)
		}
	}
	if _, err := New(good, nil, nil); err == nil {
		t.Error("New with no engine succeeded")
	}
}

func TestRealClockAndConfig(t *testing.T) {
	clock := RealClock{}
	if clock.Now().IsZero() {
		t.Error("Now returned the zero time")
	}
	select {
	case <-clock.After(time.Nanosecond):
	case <-time.After(time.Second):
		t.Error("After did not fire")
	}
	j := newJob(t)
	if j.Config().JobID != "j" {
		t.Errorf("config = %+v", j.Config())
	}
}

func TestTickRequiresRunning(t *testing.T) {
	j := newJob(t)
	if _, err := j.Tick(context.Background()); !errors.Is(err, ErrIllegalTransition) {
		t.Fatalf("err = %v, want ErrIllegalTransition", err)
	}
}

func TestTickFailureMovesToFailed(t *testing.T) {
	cfg, eng := testConfigEngine(t)
	eng.Catalog = nil // makes Evaluate fail
	j, err := New(cfg, eng, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Tick(context.Background()); err == nil {
		t.Fatal("Tick succeeded, want error")
	}
	if j.State() != StateFailed || j.Err() == nil {
		t.Errorf("state = %s, err = %v; want FAILED with the error", j.State(), j.Err())
	}
}

func TestRunTicksAndStops(t *testing.T) {
	cfg, eng := testConfigEngine(t)
	clock := &fakeClock{now: time.Unix(1700000000, 0), ticks: make(chan time.Time, 1)}
	j, err := New(cfg, eng, clock)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Start(); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handled := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- j.Run(ctx, func(rosetta.Result) { handled <- struct{}{} })
	}()

	clock.ticks <- clock.now
	select {
	case <-handled:
	case <-time.After(2 * time.Second):
		t.Fatal("run did not handle a tick")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("run err = %v, want context.Canceled", err)
	}
	if j.State() != StateCompleted {
		t.Errorf("state = %s, want COMPLETED", j.State())
	}
}

func newJob(t *testing.T) *Job {
	t.Helper()
	cfg, eng := testConfigEngine(t)
	j, err := New(cfg, eng, nil)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func testConfigEngine(t *testing.T) (Config, *rosetta.Engine) {
	t.Helper()
	return Config{
		JobID:         "j",
		DefinitionIDs: []string{"d"},
		Clusters:      []scope.Cluster{{Name: "c"}},
		Interval:      time.Minute,
	}, testEngine(t)
}

func testEngine(t *testing.T) *rosetta.Engine {
	t.Helper()
	c, err := rosetta.NewDefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	return &rosetta.Engine{Catalog: c, Querier: emptyQuerier{}, Resolver: project.StaticResolver{}}
}
