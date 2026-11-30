package command

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Toshik1978/tgshd/pkg/health"
	"github.com/Toshik1978/tgshd/pkg/health/config"
	"github.com/Toshik1978/tgshd/pkg/health/detail"
)

type call struct {
	argv     []string
	hasDead  bool
	deadline time.Time
}

type fakeRunner struct {
	probe func(ctx context.Context) (int, error)
	out   string
	fix   func() (int, error)
	mu    sync.Mutex
	calls []call
}

func (f *fakeRunner) Run(ctx context.Context, argv []string) (int, []byte, error) {
	deadline, dl := ctx.Deadline()
	f.mu.Lock()
	f.calls = append(f.calls, call{argv: argv, hasDead: dl, deadline: deadline})
	f.mu.Unlock()
	if argv[0] == "/fix" {
		if f.fix != nil {
			code, err := f.fix()
			return code, nil, err
		}
		return 0, nil, nil
	}
	code, err := f.probe(ctx)

	return code, []byte(f.out), err
}

type fakeDocker struct {
	restarts  []string
	restartEr error
	started   time.Time
	startedEr error
}

func (d *fakeDocker) Restart(_ context.Context, name string) error {
	d.restarts = append(d.restarts, name)
	return d.restartEr
}

func (d *fakeDocker) StartedAt(context.Context, string) (time.Time, error) {
	return d.started, d.startedEr
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func exit(code int) func(context.Context) (int, error) {
	return func(context.Context) (int, error) { return code, nil }
}

func base() config.Command {
	return config.Command{
		Name:    "port-guard",
		Run:     []string{"/probe"},
		Timeout: config.Duration(time.Minute),
		Report:  config.ReportAlert,
	}
}

func fixCfg(f config.Fix) config.Command {
	c := base()
	c.Fix = &f
	return c
}

func epochTime() time.Time { return time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) }

func newCheck(cfg config.Command, r Runner, d Docker, c *clock) *Check {
	return New(cfg, r, d, c.now, nil)
}

func TestVerdicts(t *testing.T) {
	tests := []struct {
		name    string
		probe   func(context.Context) (int, error)
		want    health.Verdict
		wantErr bool
	}{
		{"exit 0", exit(0), health.Good, false},
		{"exit 1", exit(1), health.Bad, false},
		{"timeout", func(context.Context) (int, error) { return -1, context.DeadlineExceeded }, health.Bad, false},
		{"not found", func(context.Context) (int, error) { return -1, exec.ErrNotFound }, health.Unknown, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ck := newCheck(base(), &fakeRunner{probe: tt.probe}, nil, &clock{epochTime()})
			res := ck.Run(context.Background())
			if (res.Err != nil) != tt.wantErr {
				t.Fatalf("err = %v", res.Err)
			}
			if tt.wantErr {
				if len(res.Readings) != 0 {
					t.Fatalf("readings on error: %v", res.Readings)
				}
				return
			}
			if len(res.Readings) != 1 {
				t.Fatalf("readings = %v", res.Readings)
			}
			r := res.Readings[0]
			if r.Key != "command/port-guard" || r.Verdict != tt.want || r.Kind != health.State {
				t.Fatalf("reading = %+v", r)
			}
			if tt.want == health.Bad && r.Text == "" {
				t.Fatal("empty text")
			}
		})
	}
}

func TestProbeGetsDeadline(t *testing.T) {
	r := &fakeRunner{probe: exit(0)}
	newCheck(base(), r, nil, &clock{epochTime()}).Run(context.Background())
	if len(r.calls) != 1 || !r.calls[0].hasDead {
		t.Fatalf("calls = %+v", r.calls)
	}
}

func TestNilDockerIsRuntimeError(t *testing.T) {
	ck := New(
		fixCfg(config.Fix{After: 1, RestartContainer: "w", MaxPerHour: 3}),
		&fakeRunner{probe: exit(1)},
		nil,
		(&clock{epochTime()}).now,
		nil,
	)
	res := ck.Run(context.Background())
	if res.Err == nil || len(res.Readings) != 1 || res.Readings[0].Verdict != health.Bad {
		t.Fatalf("res = %+v", res)
	}
	if len(ck.TakeFixes()) != 0 {
		t.Fatal("fix recorded")
	}
}

func TestParentCancelIsError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := &fakeRunner{probe: func(ctx context.Context) (int, error) { return -1, ctx.Err() }}
	res := newCheck(base(), r, nil, &clock{epochTime()}).Run(ctx)
	if res.Err == nil {
		t.Fatal("want error")
	}
}

func TestNoFixWithoutConfig(t *testing.T) {
	r := &fakeRunner{probe: exit(1)}
	ck := newCheck(base(), r, nil, &clock{epochTime()})
	for range 5 {
		ck.Run(context.Background())
	}
	if len(r.calls) != 5 || len(ck.TakeFixes()) != 0 {
		t.Fatalf("calls = %d", len(r.calls))
	}
}

func TestRestartContainerAfterStrikes(t *testing.T) {
	d := &fakeDocker{started: epochTime().Add(-time.Hour)}
	r := &fakeRunner{probe: exit(1)}
	fix := config.Fix{
		After:            2,
		RestartContainer: "worker",
		MaxPerHour:       3,
		GraceAfterStart:  config.Duration(2 * time.Minute),
	}
	ck := newCheck(fixCfg(fix), r, d, &clock{epochTime()})

	ck.Run(context.Background())
	if len(d.restarts) != 0 {
		t.Fatal("restarted after one strike")
	}
	res := ck.Run(context.Background())
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if len(d.restarts) != 1 || d.restarts[0] != "worker" {
		t.Fatalf("restarts = %v", d.restarts)
	}
	fx := ck.TakeFixes()
	if len(fx) != 1 || fx[0].Key != "command/port-guard/fix" || !fx[0].Send || fx[0].Text == "" ||
		!fx[0].At.Equal(epochTime()) {
		t.Fatalf("fixes = %+v", fx)
	}
	if len(ck.TakeFixes()) != 0 {
		t.Fatal("not drained")
	}
	// strikes reset: the next single failure does not fix
	ck.Run(context.Background())
	if len(d.restarts) != 1 {
		t.Fatal("second fix too early")
	}
}

func TestJournalKeepsFixOutOfTelegram(t *testing.T) {
	cfg := fixCfg(config.Fix{After: 1, RestartContainer: "worker", MaxPerHour: 3})
	cfg.Report = config.ReportJournal
	ck := newCheck(
		cfg,
		&fakeRunner{probe: exit(1)},
		&fakeDocker{started: epochTime().Add(-time.Hour)},
		&clock{epochTime()},
	)
	ck.Run(context.Background())
	fx := ck.TakeFixes()
	if len(fx) != 1 || fx[0].Send {
		t.Fatalf("fixes = %+v", fx)
	}
}

func TestRateLimitSlidingHour(t *testing.T) {
	d := &fakeDocker{started: epochTime().Add(-24 * time.Hour)}
	clk := &clock{epochTime()}
	ck := newCheck(
		fixCfg(config.Fix{After: 1, RestartContainer: "w", MaxPerHour: 3}),
		&fakeRunner{probe: exit(1)},
		d,
		clk,
	)
	for i := range 3 {
		clk.t = epochTime().Add(time.Duration(i) * 10 * time.Minute)
		ck.Run(context.Background())
	}
	clk.t = epochTime().Add(30 * time.Minute)
	ck.Run(context.Background())
	if len(d.restarts) != 3 {
		t.Fatalf("restarts = %d, want 3", len(d.restarts))
	}
	// the first fix (t=0) leaves the window after 60m
	clk.t = epochTime().Add(61 * time.Minute)
	ck.Run(context.Background())
	if len(d.restarts) != 4 {
		t.Fatalf("restarts = %d, want 4", len(d.restarts))
	}
}

func TestContainerGrace(t *testing.T) {
	d := &fakeDocker{started: epochTime().Add(-time.Minute)}
	fix := config.Fix{After: 1, RestartContainer: "w", MaxPerHour: 3, GraceAfterStart: config.Duration(2 * time.Minute)}
	ck := newCheck(fixCfg(fix), &fakeRunner{probe: exit(1)}, d, &clock{epochTime()})
	ck.Run(context.Background())
	if len(d.restarts) != 0 || len(ck.TakeFixes()) != 0 {
		t.Fatal("fixed within grace")
	}
}

func TestStartedAtErrorIsPartialFailure(t *testing.T) {
	d := &fakeDocker{startedEr: errors.New("no socket")}
	ck := newCheck(
		fixCfg(config.Fix{After: 1, RestartContainer: "w", MaxPerHour: 3}),
		&fakeRunner{probe: exit(1)},
		d,
		&clock{epochTime()},
	)
	res := ck.Run(context.Background())
	if res.Err == nil || len(res.Readings) != 1 || res.Readings[0].Verdict != health.Bad {
		t.Fatalf("res = %+v", res)
	}
	if len(d.restarts) != 0 {
		t.Fatal("restarted blind")
	}
}

func TestRestartFailureRecorded(t *testing.T) {
	d := &fakeDocker{started: epochTime().Add(-time.Hour), restartEr: errors.New("boom")}
	ck := newCheck(
		fixCfg(config.Fix{After: 1, RestartContainer: "w", MaxPerHour: 3}),
		&fakeRunner{probe: exit(1)},
		d,
		&clock{epochTime()},
	)
	res := ck.Run(context.Background())
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	fx := ck.TakeFixes()
	if len(fx) != 1 || fx[0].Text == "" {
		t.Fatalf("fixes = %+v", fx)
	}
}

func TestRunFixAndGraceSinceLastFix(t *testing.T) {
	r := &fakeRunner{probe: exit(1)}
	clk := &clock{epochTime()}
	fix := config.Fix{After: 1, Run: []string{"/fix"}, MaxPerHour: 5, GraceAfterStart: config.Duration(2 * time.Minute)}
	ck := newCheck(fixCfg(fix), r, nil, clk)
	count := func() int {
		n := 0
		for _, c := range r.calls {
			if c.argv[0] == "/fix" {
				n++
			}
		}

		return n
	}
	ck.Run(context.Background())
	if count() != 1 {
		t.Fatalf("fix runs = %d", count())
	}
	clk.t = epochTime().Add(time.Minute)
	ck.Run(context.Background())
	if count() != 1 {
		t.Fatal("fix within grace of the last fix")
	}
	clk.t = epochTime().Add(3 * time.Minute)
	ck.Run(context.Background())
	if count() != 2 {
		t.Fatalf("fix runs = %d", count())
	}
}

func TestRunFixNonZeroRecorded(t *testing.T) {
	r := &fakeRunner{probe: exit(1), fix: func() (int, error) { return 3, nil }}
	ck := newCheck(fixCfg(config.Fix{After: 1, Run: []string{"/fix"}, MaxPerHour: 5}), r, nil, &clock{epochTime()})
	ck.Run(context.Background())
	if fx := ck.TakeFixes(); len(fx) != 1 || fx[0].Text == "" {
		t.Fatalf("fixes = %+v", fx)
	}
}

func TestGoodResetsStrikes(t *testing.T) {
	code := 1
	r := &fakeRunner{probe: func(context.Context) (int, error) { return code, nil }}
	d := &fakeDocker{started: epochTime().Add(-time.Hour)}
	ck := newCheck(fixCfg(config.Fix{After: 2, RestartContainer: "w", MaxPerHour: 3}), r, d, &clock{epochTime()})
	ck.Run(context.Background())
	code = 0
	ck.Run(context.Background())
	code = 1
	ck.Run(context.Background())
	if len(d.restarts) != 0 {
		t.Fatal("strikes not reset")
	}
}

func TestExportRestore(t *testing.T) {
	d := &fakeDocker{started: epochTime().Add(-24 * time.Hour)}
	cfg := fixCfg(config.Fix{After: 2, RestartContainer: "w", MaxPerHour: 1})
	clk := &clock{epochTime()}
	a := newCheck(cfg, &fakeRunner{probe: exit(1)}, d, clk)
	a.Run(context.Background())
	data, err := a.Export()
	if err != nil {
		t.Fatal(err)
	}
	b := newCheck(cfg, &fakeRunner{probe: exit(1)}, d, clk)
	if err := b.Restore(data); err != nil {
		t.Fatal(err)
	}
	b.Run(context.Background())
	if len(d.restarts) != 1 {
		t.Fatalf("restarts = %d", len(d.restarts))
	}
	// the fix history is restored: the 1-per-hour limit holds
	data, _ = b.Export()
	c := newCheck(cfg, &fakeRunner{probe: exit(1)}, d, clk)
	if err := c.Restore(data); err != nil {
		t.Fatal(err)
	}
	c.Run(context.Background())
	c.Run(context.Background())
	if len(d.restarts) != 1 {
		t.Fatalf("restarts = %d, want 1", len(d.restarts))
	}
	if err := c.Restore([]byte("{bad")); err == nil {
		t.Fatal("want error")
	}
	if err := c.Restore(nil); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentRunsFixOnce(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{}, 8)
	d := &blockingDocker{
		started: epochTime().Add(-time.Hour),
		release: release,
		entered: entered,
	}
	cfg := fixCfg(config.Fix{After: 1, RestartContainer: "w", MaxPerHour: 5})
	ck := newCheck(cfg, &fakeRunner{probe: exit(1)}, d, &clock{epochTime()})

	var wg sync.WaitGroup

	for range 4 {
		wg.Go(func() {
			ck.Run(context.Background())
		})
	}

	<-entered
	// let the other runs reach the in-flight guard, then finish the restart
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()

	if n := d.count(); n != 1 {
		t.Fatalf("restarts = %d, want 1", n)
	}

	if fx := ck.TakeFixes(); len(fx) != 1 {
		t.Fatalf("fixes = %d, want 1", len(fx))
	}
}

type blockingDocker struct {
	fakeDocker

	mu      sync.Mutex
	n       int
	release chan struct{}
	entered chan struct{}
}

func (b *blockingDocker) Restart(context.Context, string) error {
	b.mu.Lock()
	b.n++
	b.mu.Unlock()

	b.entered <- struct{}{}
	<-b.release

	return nil
}

func (b *blockingDocker) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.n
}

func TestDryRunReportsTheFixWithoutTakingIt(t *testing.T) {
	tests := []struct {
		name string
		fix  config.Fix
		want string
	}{
		{
			"restart",
			config.Fix{After: 1, MaxPerHour: 3, RestartContainer: "web"},
			"command port-guard: fix would restart container web",
		},
		{
			"run",
			config.Fix{After: 1, MaxPerHour: 3, Run: []string{"/fix", "--token=hidden"}},
			"command port-guard: fix would run /fix",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &fakeRunner{probe: exit(1)}
			d := &fakeDocker{}
			c := &clock{t: epochTime()}
			ck := New(fixCfg(tt.fix), r, d, c.now, nil, WithDryRun())

			res := ck.Run(context.Background())
			if res.Err != nil || len(res.Readings) != 1 || res.Readings[0].Verdict != health.Bad {
				t.Fatalf("result = %+v", res)
			}
			if len(r.calls) != 1 || r.calls[0].argv[0] != "/probe" || len(d.restarts) != 0 {
				t.Fatalf("calls = %+v, restarts = %v: a dry run only probes", r.calls, d.restarts)
			}
			fixes := ck.TakeFixes()
			if len(fixes) != 1 || fixes[0].Text != tt.want {
				t.Fatalf("fixes = %+v, want %q", fixes, tt.want)
			}
		})
	}
}

// TestHungProbeJudgedBeforeTheRunDeadline: a probe whose own timeout is longer
// than what is left of the run is cut short of the run's deadline and judged
// Bad, so the runner gets the reading (a PROBLEM, a strike towards the fix)
// instead of abandoning the run.
func TestHungProbeJudgedBeforeTheRunDeadline(t *testing.T) {
	parent, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	r := &fakeRunner{probe: func(ctx context.Context) (int, error) {
		<-ctx.Done()

		return -1, ctx.Err()
	}}
	res := newCheck(base(), r, nil, &clock{epochTime()}).Run(parent)

	if parent.Err() != nil {
		t.Fatal("the run returned only after its deadline")
	}
	if res.Err != nil || len(res.Readings) != 1 {
		t.Fatalf("res = %+v", res)
	}
	rd := res.Readings[0]
	if rd.Verdict != health.Bad || rd.Text != "command port-guard: probe did not finish before the run deadline" {
		t.Fatalf("reading = %+v", rd)
	}
}

// TestProbeTimeoutTextNamesTheTimeout: a probe that times out within a run
// with room to spare reports its configured timeout.
func TestProbeTimeoutTextNamesTheTimeout(t *testing.T) {
	cfg := base()
	cfg.Timeout = config.Duration(50 * time.Millisecond)
	r := &fakeRunner{probe: func(ctx context.Context) (int, error) {
		<-ctx.Done()

		return -1, ctx.Err()
	}}
	res := newCheck(cfg, r, nil, &clock{epochTime()}).Run(context.Background())
	if len(res.Readings) != 1 || res.Readings[0].Text != "command port-guard: probe timed out after 50ms" {
		t.Fatalf("res = %+v", res)
	}
}

// TestFixEndsBeforeTheRunDeadline: the fix gets its timeout, but no more than
// what is left of the run less the margin, so its record is never lost with
// an abandoned run.
func TestFixEndsBeforeTheRunDeadline(t *testing.T) {
	parent, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	parentDL, _ := parent.Deadline()

	r := &fakeRunner{probe: exit(1)}
	ck := newCheck(fixCfg(config.Fix{After: 1, Run: []string{"/fix"}, MaxPerHour: 3}), r, nil, &clock{epochTime()})
	ck.Run(parent)

	if len(r.calls) != 2 || r.calls[1].argv[0] != "/fix" {
		t.Fatalf("calls = %+v", r.calls)
	}
	if dl := r.calls[1].deadline; !dl.Before(parentDL) {
		t.Fatalf("fix deadline %v is not before the run deadline %v", dl, parentDL)
	}
}

func outCfg(expect, forbid string, tv config.TimeoutVerdict) config.Command {
	c := base()
	c.ExpectOutput, c.ForbidOutput, c.TimeoutVerdict = expect, forbid, tv

	return c
}

func timeoutProbe(context.Context) (int, error) { return -1, context.DeadlineExceeded }

// A probe that prints trouble and exits 0 is Bad, and the text names the
// pattern key, never the output (US5 acceptance 4).
func TestForbidOutput(t *testing.T) {
	tests := []struct {
		name   string
		forbid string
		out    string
		code   int
		want   health.Verdict
		text   string
	}{
		{"match", `(?i)degraded`, "array DEGRADED sdb\n", 0, health.Bad, "output matched forbid_output"},
		{"no match", `(?i)degraded`, "all clean\n", 0, health.Good, ""},
		{"exit wins over output", `degraded`, "degraded", 2, health.Bad, "probe exited with status 2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &fakeRunner{probe: exit(tt.code), out: tt.out}
			ck := newCheck(outCfg("", tt.forbid, config.TimeoutBroken), r, nil, &clock{epochTime()})
			res := ck.Run(context.Background())
			if res.Err != nil || len(res.Readings) != 1 {
				t.Fatalf("res = %+v", res)
			}
			got := res.Readings[0]
			if got.Verdict != tt.want || !strings.Contains(got.Text, tt.text) {
				t.Fatalf("reading = %+v", got)
			}
			if strings.Contains(got.Text, "DEGRADED") || strings.Contains(got.Text, "sdb") {
				t.Fatalf("text leaks output: %q", got.Text)
			}
		})
	}
}

func TestExpectOutput(t *testing.T) {
	tests := []struct {
		name   string
		expect string
		out    string
		want   health.Verdict
	}{
		{"match", `^OK\b`, "OK 3 peers\n", health.Good},
		{"no match", `^OK\b`, "secret-token-123\n", health.Bad},
		{"empty output", `^OK\b`, "", health.Bad},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &fakeRunner{probe: exit(0), out: tt.out}
			ck := newCheck(outCfg(tt.expect, "", config.TimeoutBroken), r, nil, &clock{epochTime()})
			res := ck.Run(context.Background())
			got := res.Readings[0]
			if got.Verdict != tt.want {
				t.Fatalf("reading = %+v", got)
			}
			if tt.want == health.Bad &&
				(!strings.Contains(got.Text, "output did not match expect_output") || strings.Contains(got.Text, "secret")) {
				t.Fatalf("text = %q", got.Text)
			}
		})
	}
}

func TestForbidBeatsExpect(t *testing.T) {
	r := &fakeRunner{probe: exit(0), out: "OK but degraded"}
	ck := newCheck(outCfg(`^OK`, `degraded`, config.TimeoutBroken), r, nil, &clock{epochTime()})
	res := ck.Run(context.Background())
	if got := res.Readings[0]; got.Verdict != health.Bad || !strings.Contains(got.Text, "forbid_output") {
		t.Fatalf("reading = %+v", got)
	}
}

func TestTimeoutUnreadable(t *testing.T) {
	fix := config.Fix{After: 3, Run: []string{"/fix"}, MaxPerHour: 3}
	cfg := outCfg("", "", config.TimeoutUnreadable)
	cfg.Fix = &fix
	r := &fakeRunner{probe: exit(1)}
	ck := newCheck(cfg, r, nil, &clock{epochTime()})
	ck.Run(context.Background()) // one strike
	ck.TakeFixes()
	before, _ := ck.Export()

	r.probe = timeoutProbe
	res := ck.Run(context.Background())
	// The Unknown reading alone stands for the timeout: the runner reports it
	// once it has lasted the threshold, so no run error is raised beside it.
	if res.Err != nil || len(res.Readings) != 1 {
		t.Fatalf("res = %+v", res)
	}
	if got := res.Readings[0]; got.Verdict != health.Unknown || !got.Transient ||
		got.Key != "command/port-guard" || got.Text == "" {
		t.Fatalf("reading = %+v", got)
	}
	after, _ := ck.Export()
	if !bytes.Equal(before, after) {
		t.Fatalf("state changed: %s -> %s", before, after)
	}
	if len(ck.TakeFixes()) != 0 {
		t.Fatal("fix ran on an unreadable timeout")
	}
}

func TestTimeoutBrokenIsDefault(t *testing.T) {
	for _, tv := range []config.TimeoutVerdict{config.TimeoutBroken, ""} {
		r := &fakeRunner{probe: timeoutProbe}
		res := newCheck(outCfg("", "", tv), r, nil, &clock{epochTime()}).Run(context.Background())
		if got := res.Readings[0]; got.Verdict != health.Bad || !strings.Contains(got.Text, "timed out") {
			t.Fatalf("%q: reading = %+v", tv, got)
		}
	}
}

func TestInvalidOutputPatternIsCheckerError(t *testing.T) {
	for _, cfg := range []config.Command{outCfg(`(`, "", ""), outCfg("", `[a-`, "")} {
		r := &fakeRunner{probe: exit(0)}
		res := newCheck(cfg, r, nil, &clock{epochTime()}).Run(context.Background())
		if res.Err == nil || len(res.Readings) != 0 || len(r.calls) != 0 {
			t.Fatalf("res = %+v, calls = %d", res, len(r.calls))
		}
	}
}

func valueCfg(capture, format string) config.Command {
	cfg := base()
	cfg.Value = &config.Value{Capture: capture, Format: format}

	return cfg
}

func runValue(t *testing.T, cfg config.Command, r *fakeRunner, opts ...Option) health.Reading {
	t.Helper()
	ck := New(cfg, r, nil, (&clock{epochTime()}).now, nil, opts...)
	res := ck.Run(context.Background())
	if res.Err != nil || len(res.Readings) != 1 {
		t.Fatalf("result = %+v", res)
	}

	return res.Readings[0]
}

func TestValueDetailInTexts(t *testing.T) {
	cfg := valueCfg(`no answer within (\d+s) from (\S+)`, "no answer within {1} from {2}")
	out := "job-probe: no answer within 15s from worker\n"
	tests := []struct {
		name  string
		probe func(context.Context) (int, error)
		out   string
		want  health.Verdict
		text  string
	}{
		{
			"non-zero exit", exit(1), out, health.Bad,
			"command port-guard: probe exited with status 1; no answer within 15s from worker",
		},
		{
			"zero exit", exit(0), out, health.Good,
			"command port-guard: no answer within 15s from worker",
		},
		{"capture not found, bad", exit(1), "fine", health.Bad, "command port-guard: probe exited with status 1"},
		{"capture not found, good", exit(0), "fine", health.Good, ""},
		{
			"timeout shows no detail", func(context.Context) (int, error) { return -1, context.DeadlineExceeded }, out,
			health.Bad, "command port-guard: probe timed out after 1m0s",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := runValue(t, cfg, &fakeRunner{probe: tt.probe, out: tt.out})
			if r.Verdict != tt.want || r.Text != tt.text {
				t.Fatalf("reading = %+v, want %v %q", r, tt.want, tt.text)
			}
		})
	}
}

func TestValueDetailUnreadableTimeoutHasNone(t *testing.T) {
	cfg := valueCfg(`(\d+)`, "")
	cfg.TimeoutVerdict = config.TimeoutUnreadable
	r := runValue(t, cfg, &fakeRunner{
		probe: func(context.Context) (int, error) { return -1, context.DeadlineExceeded }, out: "42",
	})
	if r.Verdict != health.Unknown || r.Text != "command port-guard: probe timed out after 1m0s" {
		t.Fatalf("reading = %+v", r)
	}
}

func TestValueDetailIsMasked(t *testing.T) {
	cfg := valueCfg(`token=(\S+)`, "")
	m := detail.NewMasker([]string{"s3cr3t-token"})
	r := runValue(t, cfg, &fakeRunner{probe: exit(1), out: "token=s3cr3t-token"}, WithMasker(m))
	prefix := "command port-guard: probe exited with status 1; "
	if strings.Contains(r.Text, "s3cr3t-token") || !strings.HasPrefix(r.Text, prefix) {
		t.Fatalf("text = %q", r.Text)
	}
}

func TestValueDetailOnForbidAndExpect(t *testing.T) {
	cfg := valueCfg(`n=(\d+)`, "n is {1}")
	cfg.ForbidOutput = "bad"
	r := runValue(t, cfg, &fakeRunner{probe: exit(0), out: "bad n=7"})
	if want := "command port-guard: output matched forbid_output; n is 7"; r.Text != want {
		t.Fatalf("text = %q, want %q", r.Text, want)
	}
}

// TestValueBreachOnForbidAndExpect: a failed pattern stands, and a value
// that also breaks a limit names the limit, as the http check does.
func TestValueBreachOnForbidAndExpect(t *testing.T) {
	forbid := limitCfg(new(500.0), nil, "")
	forbid.ForbidOutput = "degraded"
	expect := limitCfg(nil, new(10.0), "")
	expect.ExpectOutput = "healthy"

	tests := []struct {
		name string
		cfg  config.Command
		out  string
		text string
	}{
		{
			"forbid",
			forbid,
			"degraded temp 812",
			"command port-guard: output matched forbid_output; temp 812 C (above 500)",
		},
		{"expect", expect, "temp 3", "command port-guard: output did not match expect_output; temp 3 C (below 10)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := runValue(t, tt.cfg, &fakeRunner{probe: exit(0), out: tt.out})
			if r.Verdict != health.Bad || r.Text != tt.text {
				t.Fatalf("reading = %+v, want bad %q", r, tt.text)
			}
		})
	}
}

func TestNoValueBlockTextsUnchanged(t *testing.T) {
	r := runValue(t, base(), &fakeRunner{probe: exit(1), out: "n=7"})
	if r.Text != "command port-guard: probe exited with status 1" {
		t.Fatalf("text = %q", r.Text)
	}
	if g := runValue(t, base(), &fakeRunner{probe: exit(0), out: "n=7"}); g.Text != "" {
		t.Fatalf("good text = %q", g.Text)
	}
}

func TestBadValueConfigIsCheckerError(t *testing.T) {
	cfg := valueCfg(`(`, "")
	res := New(cfg, &fakeRunner{probe: exit(0)}, nil, (&clock{epochTime()}).now, nil).Run(context.Background())
	if res.Err == nil || len(res.Readings) != 0 {
		t.Fatalf("result = %+v", res)
	}
}

func TestResolvedTextCarriesRecoveringDetail(t *testing.T) {
	cfg := valueCfg(`temp (\d+)`, "temp {1} C")
	now := epochTime()
	eng := health.NewEngine()
	apply := func(code int, out string) []health.Alert {
		res := New(cfg, &fakeRunner{probe: exit(code), out: out}, nil, func() time.Time { return now }, nil).
			Run(context.Background())
		a := eng.Apply(now, "command", health.Timing{Interval: time.Minute}, res.Readings)
		now = now.Add(time.Minute)

		return a
	}
	if a := apply(1, "temp 91"); len(a) != 1 || a[0].Kind != health.AlertProblem ||
		a[0].Text != "command port-guard: probe exited with status 1; temp 91 C" {
		t.Fatalf("problem = %+v", a)
	}
	a := apply(0, "temp 60")
	if len(a) != 1 || a[0].Kind != health.AlertResolved || a[0].Text != "command port-guard: temp 60 C" {
		t.Fatalf("resolved = %+v", a)
	}
}

func limitCfg(above, below *float64, policy config.NonNumeric) config.Command {
	cfg := valueCfg(`temp (\S+)`, "temp {1} C")
	cfg.Value.Above, cfg.Value.Below, cfg.Value.NonNumeric = above, below, policy

	return cfg
}

func strikesOf(t *testing.T, ck *Check) int {
	t.Helper()
	var s struct {
		Strikes int `json:"strikes"`
	}
	data, _ := ck.Export()
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}

	return s.Strikes
}

func TestValueLimitVerdicts(t *testing.T) {
	tests := []struct {
		name    string
		cfg     config.Command
		probe   func(context.Context) (int, error)
		out     string
		verdict health.Verdict
		text    string
		strikes int
	}{
		{
			"in range",
			limitCfg(new(75.0), new(10.0), ""),
			exit(0),
			"temp 60",
			health.Good,
			"command port-guard: temp 60 C",
			0,
		},
		{
			"equal above is good",
			limitCfg(new(75.0), nil, ""),
			exit(0),
			"temp 75",
			health.Good,
			"command port-guard: temp 75 C",
			0,
		},
		{
			"equal below is good",
			limitCfg(nil, new(10.0), ""),
			exit(0),
			"temp 10",
			health.Good,
			"command port-guard: temp 10 C",
			0,
		},
		{
			"above",
			limitCfg(new(75.0), nil, ""),
			exit(0),
			"temp 91",
			health.Bad,
			"command port-guard: temp 91 C (above 75)",
			1,
		},
		{
			"below",
			limitCfg(nil, new(10.0), ""),
			exit(0),
			"temp 3",
			health.Bad,
			"command port-guard: temp 3 C (below 10)",
			1,
		},
		{
			"problem", limitCfg(new(75.0), nil, config.NonNumericProblem), exit(0), "temp hot", health.Bad,
			`command port-guard: value "hot" is not a number`, 1,
		},
		{
			"problem on a missing value",
			limitCfg(new(75.0), nil, config.NonNumericProblem),
			exit(0),
			"nothing",
			health.Bad,
			`command port-guard: value not found`,
			1,
		},
		{
			"unreadable on a missing value",
			limitCfg(new(75.0), nil, config.NonNumericUnreadable),
			exit(0),
			"nothing",
			health.Unknown,
			`command port-guard: value not found`,
			0,
		},
		{
			"exit stands over a breach and names the limit", limitCfg(new(75.0), nil, ""), exit(1), "temp 91",
			health.Bad, "command port-guard: probe exited with status 1; temp 91 C (above 75)", 1,
		},
		{
			"exit stands over a problem value", limitCfg(new(75.0), nil, config.NonNumericProblem), exit(1),
			"temp hot", health.Bad, `command port-guard: probe exited with status 1; value "hot" is not a number`, 1,
		},
		{
			"exit stands over an in-range value", limitCfg(new(75.0), nil, ""), exit(1), "temp 60", health.Bad,
			"command port-guard: probe exited with status 1; temp 60 C", 1,
		},
		{
			"exit stands over ignore", limitCfg(new(75.0), nil, ""), exit(1), "temp hot", health.Bad,
			"command port-guard: probe exited with status 1; temp hot C", 1,
		},
		{
			"exit stands over unreadable",
			limitCfg(new(75.0), nil, config.NonNumericUnreadable),
			exit(1),
			"temp hot",
			health.Bad,
			"command port-guard: probe exited with status 1; temp hot C",
			1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ck := New(tt.cfg, &fakeRunner{probe: tt.probe, out: tt.out}, nil, (&clock{epochTime()}).now, nil)
			res := ck.Run(context.Background())
			if res.Err != nil || len(res.Readings) != 1 {
				t.Fatalf("result = %+v", res)
			}
			if got := res.Readings[0]; got.Verdict != tt.verdict || got.Text != tt.text ||
				got.Key != "command/port-guard" {
				t.Fatalf("reading = %+v", got)
			}
			if s := strikesOf(t, ck); s != tt.strikes {
				t.Fatalf("strikes = %d, want %d", s, tt.strikes)
			}
		})
	}
}

func TestValueUnreadableOnGoodRun(t *testing.T) {
	cfg := limitCfg(new(75.0), nil, config.NonNumericUnreadable)
	fix := config.Fix{After: 1, RestartContainer: "w", MaxPerHour: 3}
	cfg.Fix = &fix
	r := &fakeRunner{probe: exit(1), out: "temp 1"}
	ck := newCheck(cfg, r, nil, &clock{epochTime()})
	ck.Run(context.Background()) // one strike
	ck.TakeFixes()

	r.probe, r.out = exit(0), "temp hot"
	res := ck.Run(context.Background())
	if res.Err != nil || len(res.Readings) != 1 {
		t.Fatalf("result = %+v", res)
	}
	got := res.Readings[0]
	if got.Verdict != health.Unknown || !got.Transient || got.Key != "command/port-guard" ||
		got.Text != `command port-guard: value "hot" is not a number` {
		t.Fatalf("reading = %+v", got)
	}
	if s := strikesOf(t, ck); s != 1 {
		t.Fatalf("strikes = %d, want 1", s)
	}
	if len(ck.TakeFixes()) != 0 {
		t.Fatal("fix ran on an unreadable value")
	}
}

func TestValueIgnoreOnGoodRunLeavesCondition(t *testing.T) {
	for _, policy := range []config.NonNumeric{config.NonNumericIgnore, ""} {
		r := &fakeRunner{probe: exit(1), out: "temp 1"}
		ck := newCheck(limitCfg(new(75.0), nil, policy), r, nil, &clock{epochTime()})
		ck.Run(context.Background()) // one strike
		r.probe, r.out = exit(0), "temp hot"

		res := ck.Run(context.Background())
		if res.Err != nil || len(res.Readings) != 0 {
			t.Fatalf("%q: result = %+v", policy, res)
		}
		if s := strikesOf(t, ck); s != 1 {
			t.Fatalf("%q: strikes = %d, want 1", policy, s)
		}
	}
}

func TestValueBreachCountsStrikeAndFix(t *testing.T) {
	cfg := limitCfg(new(75.0), nil, "")
	cfg.Fix = &config.Fix{After: 2, RestartContainer: "worker", MaxPerHour: 3}
	d := &fakeDocker{started: epochTime().Add(-time.Hour)}
	ck := newCheck(cfg, &fakeRunner{probe: exit(0), out: "temp 91"}, d, &clock{epochTime()})
	ck.Run(context.Background())
	if len(d.restarts) != 0 {
		t.Fatal("fix ran before its strikes")
	}
	ck.Run(context.Background())
	if len(d.restarts) != 1 {
		t.Fatalf("two breaches did not take the fix: %v", d.restarts)
	}
}
