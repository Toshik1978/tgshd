package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/Toshik1978/tgshd/pkg/health"
	"github.com/Toshik1978/tgshd/pkg/health/memguard"
	"github.com/Toshik1978/tgshd/pkg/telegram/route"
)

// scriptedLister answers ContainerNames with each error of errs in turn (nil
// lists one container); the last one repeats.
type scriptedLister struct {
	errs []error
	n    int
}

func (l *scriptedLister) ContainerNames(context.Context) (map[string]string, error) {
	err := l.errs[min(l.n, len(l.errs)-1)]
	l.n++
	if err != nil {
		return nil, err
	}

	return map[string]string{"id1": "web"}, nil
}

// noSocketErr is the shape of the Docker client's error when its unix socket
// does not exist: the dial's ENOENT stays reachable through the wrapping.
func noSocketErr() error {
	dial := &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.ENOENT)}

	return fmt.Errorf("list containers: failed to connect to the docker API: %w", dial)
}

func TestNameRefresherLogLevel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		errs      []error
		wantWarns int
		wantDebug int
	}{
		{name: "no socket on a host without docker", errs: []error{noSocketErr()}, wantDebug: 1},
		{name: "daemon down", errs: []error{errors.New("docker down")}, wantWarns: 1},
		{name: "socket gone after a list", errs: []error{nil, noSocketErr()}, wantWarns: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			core, logs := observer.New(zapcore.DebugLevel)
			r := &nameRefresher{
				names:  newContainerNames(),
				lister: &scriptedLister{errs: tt.errs},
				log:    zap.New(core),
				who:    "Memory check",
			}
			for range 3 {
				r.refresh(t.Context())
			}

			msgs := logs.FilterMessageSnippet("cannot list containers")
			if n := msgs.FilterLevelExact(zapcore.WarnLevel).Len(); n != tt.wantWarns {
				t.Errorf("warnings = %d, want %d", n, tt.wantWarns)
			}
			if n := msgs.FilterLevelExact(zapcore.DebugLevel).Len(); n != tt.wantDebug {
				t.Errorf("debug lines = %d, want %d", n, tt.wantDebug)
			}
		})
	}
}

// routeRunner is a guardRunner that records what the reporter pushes.
type routeRunner struct {
	modes  []string
	routes []pushedRoute
}

type pushedRoute struct {
	check, key, text, record string
	route                    route.Route
}

func (r *routeRunner) PushMode(_ context.Context, _, _, text, _ string, _ health.Mode) {
	r.modes = append(r.modes, text)
}

func (r *routeRunner) PushRoute(_ context.Context, check, key, text, record string, rt route.Route) {
	r.routes = append(r.routes, pushedRoute{check, key, text, record, rt})
}

func (r *routeRunner) CheckerError(string, string) {}

// TestGuardReporterDangerOverIsSilentOnAlerts: danger over goes to the Alerts
// topic, silently, through PushRoute (contracts/messages.md, "Memory guard
// danger over"); every other outcome still goes through PushMode.
func TestGuardReporterDangerOverIsSilentOnAlerts(t *testing.T) {
	t.Parallel()

	r := &routeRunner{}
	rep := guardReporter{runner: r}
	over := memguard.Message{
		Key:  "memory/guard/host",
		Text: "memory guard: danger over (since 14:05)",
		Mode: health.ModeDefault,
	}
	rep.Report(context.Background(), memguard.Outcome{Kind: memguard.OutcomeDangerOver}, over)
	rep.Report(context.Background(), memguard.Outcome{Kind: memguard.OutcomeRestarted},
		memguard.Message{Key: "memory/guard/web", Text: "memory: restarted web"})

	want := pushedRoute{
		check: "memory", key: "memory/guard/host", text: over.Text, record: over.Text,
		route: route.Route{Topic: route.TopicAlerts, Silent: true},
	}
	if len(r.routes) != 1 || r.routes[0] != want {
		t.Fatalf("routes = %+v, want [%+v]", r.routes, want)
	}
	if len(r.modes) != 1 || r.modes[0] != "memory: restarted web" {
		t.Errorf("PushMode texts = %v, want only the restart", r.modes)
	}
}

// TestGuardClockIsInTheOperatorsZone: the guard's times, and so the "since" of
// danger over, are in the configured location, whatever zone the host clock
// reports.
func TestGuardClockIsInTheOperatorsZone(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+3", 3*60*60)
	at := time.Date(2026, 12, 5, 11, 5, 0, 0, time.UTC)
	g := &memoryGuard{host: &guardHost{clock: fixedClock{at}, loc: loc}}

	now := g.loopClock().Now()
	if !now.Equal(at) || now.Location() != loc {
		t.Fatalf("Now() = %v (%v), want %v in %v", now, now.Location(), at, loc)
	}
	cfg := memguard.Config{Channel: health.ModeDefault}
	msg := cfg.Message(memguard.Outcome{Kind: memguard.OutcomeDangerOver, At: now, Since: now})
	if want := "memory guard: danger over (since 14:05)"; msg.Text != want {
		t.Errorf("text = %q, want %q", msg.Text, want)
	}
}

type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time                     { return c.t }
func (fixedClock) After(time.Duration) <-chan time.Time { return nil }
