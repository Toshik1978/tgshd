package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/fx/fxtest"
	"go.uber.org/zap"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/Toshik1978/tgshd/pkg/doh"
	"github.com/Toshik1978/tgshd/pkg/health"
	"github.com/Toshik1978/tgshd/pkg/health/check/command"
	"github.com/Toshik1978/tgshd/pkg/health/check/freshness"
	"github.com/Toshik1978/tgshd/pkg/health/check/httpcheck"
	"github.com/Toshik1978/tgshd/pkg/health/check/memory"
	hcfg "github.com/Toshik1978/tgshd/pkg/health/config"
	"github.com/Toshik1978/tgshd/pkg/health/detail"
	"github.com/Toshik1978/tgshd/pkg/health/runner"
	"github.com/Toshik1978/tgshd/pkg/health/store"
	"github.com/Toshik1978/tgshd/pkg/host/docker"
)

// fakeDocker is a dockerAPI over a fixed container table.
type fakeDocker struct {
	mu         sync.Mutex
	containers map[string]docker.Container
	err        error
	restarted  []string
	stopped    []string
	closed     bool
	lists      int
}

func (f *fakeDocker) List(context.Context) ([]docker.Container, error) {
	f.mu.Lock()
	f.lists++
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	out := make([]docker.Container, 0, len(f.containers))
	for name := range f.containers {
		out = append(out, f.containers[name])
	}

	return out, nil
}

func (f *fakeDocker) Names(context.Context) (map[string]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	names := make(map[string]string, len(f.containers))
	for name := range f.containers {
		names[f.containers[name].ID] = name
	}

	return names, nil
}

func (f *fakeDocker) Inspect(_ context.Context, name string) (docker.Container, error) {
	if f.err != nil {
		return docker.Container{}, f.err
	}
	c, ok := f.containers[name]
	if !ok {
		return docker.Container{}, fmt.Errorf("inspect container %q: %w", name, docker.ErrNotFound)
	}

	return c, nil
}

func (f *fakeDocker) Restart(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.restarted = append(f.restarted, name)

	return f.err
}

func (f *fakeDocker) Stop(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.stopped = append(f.stopped, name)

	return f.err
}

func (f *fakeDocker) Close() error {
	f.closed = true

	return nil
}

func (f *fakeDocker) restarts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.restarted)
}

// fakeProbe is a command.Runner returning a fixed exit code per argv[0].
type fakeProbe struct {
	mu    sync.Mutex
	codes map[string]int
	out   map[string]string
	ran   [][]string
}

func (f *fakeProbe) Run(_ context.Context, argv []string) (int, []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.ran = append(f.ran, slices.Clone(argv))

	return f.codes[argv[0]], []byte(f.out[argv[0]]), nil
}

func (f *fakeProbe) runs() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.ran)
}

func lazyOver(api dockerAPI, err error) *lazyDocker {
	return &lazyDocker{newClient: func() (dockerAPI, error) { return api, err }}
}

func commonOf(interval, threshold time.Duration) hcfg.Common {
	return hcfg.Common{
		Interval: hcfg.Duration(interval), Threshold: hcfg.Duration(threshold), Mode: hcfg.ModeTLG,
	}
}

func TestServiceChecksFollowTheConfig(t *testing.T) {
	t.Parallel()

	d := lazyOver(&fakeDocker{}, nil)
	logger := zap.NewNop()
	for _, hs := range []*healthSetup{{}, {Config: &hcfg.Config{}}} {
		for name, set := range map[string]checkSet{
			"containers": containersChecks(hs, d), "http": httpChecks(hs, d, nil),
			"freshness": freshnessChecks(hs), "command": commandChecks(hs, d, nil, logger),
		} {
			if len(set.Checks)+len(set.Errors)+len(set.Persisters)+len(set.Background)+len(set.Fixes) != 0 {
				t.Fatalf("%s without a section: %+v", name, set)
			}
		}
	}

	hs := &healthSetup{Config: &hcfg.Config{
		Containers: &hcfg.Containers{Common: commonOf(time.Minute, 0)},
		HTTP: []hcfg.HTTP{
			{Name: "app", URL: "https://app.example.org/", Common: commonOf(time.Minute, 0)},
			{Name: "api", URL: "https://api.example.org/", Common: commonOf(time.Minute, 0)},
		},
		Freshness: []hcfg.Freshness{
			{Name: "backup", Path: "/var/lib/example/backup.stamp", Common: commonOf(time.Minute, 0)},
			{Name: "sync", Path: "/var/lib/example/sync.stamp", Common: commonOf(time.Minute, 0)},
		},
		Command: []hcfg.Command{{
			Name: "queue", Run: []string{"/usr/local/bin/queue-ok"}, Timeout: hcfg.Duration(time.Second),
			Common: commonOf(time.Minute, 0),
		}},
	}}
	if set := containersChecks(hs, d); len(set.Checks) != 1 || set.Checks[0].Name != containersCheckName ||
		len(set.Persisters) != 1 {
		t.Fatalf("containers section: %+v", set)
	}
	if set := httpChecks(hs, d, nil); len(set.Checks) != 2 || len(set.Errors) != 0 {
		t.Fatalf("http entries: %+v", set)
	}
	// One shared state persists every freshness entry.
	if set := freshnessChecks(hs); len(set.Checks) != 2 || len(set.Persisters) != 1 {
		t.Fatalf("freshness entries: %+v", set)
	}
	if set := commandChecks(hs, d, nil, logger); len(set.Checks) != 1 || len(set.Persisters) != 1 ||
		len(set.Fixes) != 1 || set.Checks[0].Name != "command/queue" {
		t.Fatalf("command entries: %+v", set)
	}
}

func TestBuildHTTPChecksUsesEachEntrysSettings(t *testing.T) {
	t.Parallel()

	entries := []hcfg.HTTP{
		{
			Name: "app", URL: "https://app.example.org/", Timeout: hcfg.Duration(time.Second),
			Status: [2]int{200, 399}, DependsOn: "command/queue",
			Interval: hcfg.Duration(2 * time.Minute), Threshold: hcfg.Duration(10 * time.Minute),
			Mode: hcfg.ModeSMS,
		},
		{
			Name: "api", URL: "https://api.example.org/", Timeout: hcfg.Duration(time.Second),
			Status: [2]int{200, 299}, DoH: "https://doh.example.org/dns-query",
			Interval: hcfg.Duration(time.Minute), Mode: hcfg.ModeTLG, NeedsInternet: true,
		},
		{Name: "broken", URL: "ftp://files.example.org/", Common: commonOf(time.Minute, 0)},
	}

	set := buildHTTPChecks(entries, lazyOver(&fakeDocker{}, nil), nil)
	if len(set.Checks) != 2 {
		t.Fatalf("checks = %+v", set.Checks)
	}
	app, api := set.Checks[0], set.Checks[1]
	if app.Name != "http/app" || app.DependsOn != "command/queue" || app.Interval != 2*time.Minute ||
		app.Threshold != 10*time.Minute || app.Mode != health.ModeSMS || app.NeedsInternet {
		t.Fatalf("app = %+v", app)
	}
	if api.Name != "http/api" || api.DependsOn != "" || !api.NeedsInternet || api.Interval != time.Minute {
		t.Fatalf("api = %+v", api)
	}
	if len(set.Errors) != 1 || set.Errors[0].Key != "config/http/broken/invalid" {
		t.Fatalf("errors = %+v, want the unbuildable entry reported", set.Errors)
	}
}

func TestHTTPCheckJudgesItsContainer(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	d := lazyOver(&fakeDocker{containers: map[string]docker.Container{
		"web": {Name: "web", Running: true, Health: "unhealthy"},
	}}, nil)
	set := buildHTTPChecks([]hcfg.HTTP{{
		Name: "app", URL: srv.URL, Timeout: hcfg.Duration(5 * time.Second), Status: [2]int{200, 399},
		Container: "web", Common: commonOf(time.Minute, 0),
	}}, d, nil)

	res := set.Checks[0].Run(t.Context())
	if !hasKey(res.Readings, "http/app", health.Bad) || res.Err != nil {
		t.Fatalf("result = %+v, want Bad for the unhealthy container", res)
	}
}

func TestHTTPCheckJudgesAMissingContainerDown(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	d := lazyOver(&fakeDocker{containers: map[string]docker.Container{}}, nil)
	set := buildHTTPChecks([]hcfg.HTTP{{
		Name: "app", URL: srv.URL, Timeout: hcfg.Duration(5 * time.Second), Status: [2]int{200, 399},
		Container: "web", Common: commonOf(time.Minute, 0),
	}}, d, nil)

	res := set.Checks[0].Run(t.Context())
	if !hasKey(res.Readings, "http/app", health.Bad) || res.Err != nil {
		t.Fatalf("result = %+v, want Bad for the missing container", res)
	}
	if got := res.Readings[0].Text; !strings.Contains(got, "container web does not exist") {
		t.Fatalf("text = %q, want the missing container named", got)
	}
}

func TestLazyDockerMapsAMissingContainer(t *testing.T) {
	t.Parallel()

	errOther := errors.New("engine API unavailable")

	tests := []struct {
		name         string
		api          *fakeDocker
		wantNotFound bool
	}{
		{"missing container", &fakeDocker{containers: map[string]docker.Container{}}, true},
		{"other failure", &fakeDocker{err: errOther}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := lazyOver(tt.api, nil).ContainerHealthy(t.Context(), "web")
			if err == nil {
				t.Fatal("ContainerHealthy() error = nil, want an error")
			}
			if got := errors.Is(err, httpcheck.ErrContainerNotFound); got != tt.wantNotFound {
				t.Fatalf("errors.Is(%v, ErrContainerNotFound) = %v, want %v", err, got, tt.wantNotFound)
			}
		})
	}
}

func TestMissingDockerLeavesOnlyDockerChecksUnknown(t *testing.T) {
	// The real adapter against a socket that does not exist (FR-019).
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(t.TempDir(), "missing.sock"))

	stamp := filepath.Join(t.TempDir(), "backup.stamp")
	if err := os.WriteFile(stamp, []byte(strconv.FormatInt(time.Now().Unix(), 10)), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	hs := &healthSetup{Config: &hcfg.Config{
		Containers: &hcfg.Containers{Common: commonOf(time.Minute, 0)},
		HTTP: []hcfg.HTTP{
			{
				Name: "app", URL: srv.URL, Timeout: hcfg.Duration(5 * time.Second), Status: [2]int{200, 399},
				Container: "web", Common: commonOf(time.Minute, 0),
			},
			{
				Name: "plain", URL: srv.URL, Timeout: hcfg.Duration(5 * time.Second), Status: [2]int{200, 399},
				Common: commonOf(time.Minute, 0),
			},
		},
		Freshness: []hcfg.Freshness{{
			Name: "backup", Path: stamp, Content: hcfg.ContentEpoch, MaxAge: hcfg.Duration(time.Hour),
			Common: commonOf(time.Minute, 0),
		}},
	}}
	lc := fxtest.NewLifecycle(t)
	d := newLazyDocker(lc)
	lc.RequireStart()
	defer lc.RequireStop()
	set := mergeCheckSets([]checkSet{containersChecks(hs, d), httpChecks(hs, d, nil), freshnessChecks(hs)})
	if len(set.Errors) != 0 {
		t.Fatalf("start errors = %+v; a missing Docker must not stop anything", set.Errors)
	}

	results := map[string]health.CheckResult{}
	for _, c := range set.Checks {
		results[c.Name] = c.Run(t.Context())
	}
	for _, name := range []string{"containers", "http/app"} {
		if res := results[name]; res.Err == nil || len(res.Readings) != 0 {
			t.Fatalf("%s = %+v, want a checker error and no verdict", name, res)
		}
	}
	if !hasKey(results["http/plain"].Readings, "http/plain", health.Good) {
		t.Fatalf("http/plain = %+v, want Good", results["http/plain"])
	}
	if !hasKey(results["freshness/backup"].Readings, "freshness/backup", health.Good) {
		t.Fatalf("freshness/backup = %+v, want Good", results["freshness/backup"])
	}
}

func TestLazyDocker(t *testing.T) {
	t.Parallel()

	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	api := &fakeDocker{containers: map[string]docker.Container{
		"web":      {Name: "web", Running: true, Health: "healthy", StartedAt: started},
		"plain":    {Name: "plain", Running: true},
		"none":     {Name: "none", Running: true, Health: "none"},
		"starting": {Name: "starting", Running: true, Health: "starting"},
		"sick":     {Name: "sick", Running: true, Health: "unhealthy"},
		"stopped":  {Name: "stopped", Status: "exited"},
	}}
	builds := 0
	failing := true
	d := &lazyDocker{newClient: func() (dockerAPI, error) {
		builds++
		if failing {
			return nil, errors.New("bad DOCKER_HOST")
		}

		return api, nil
	}}

	if _, err := d.List(t.Context()); err == nil {
		t.Fatal("List without a client: want error")
	}
	if _, err := d.ContainerHealthy(t.Context(), "web"); err == nil {
		t.Fatal("ContainerHealthy without a client: want error")
	}
	if err := d.Close(); err != nil {
		t.Fatalf("Close without a client: %v", err)
	}

	failing = false
	for name, want := range map[string]bool{
		"web": true, "plain": true, "none": true, "starting": false, "sick": false, "stopped": false,
	} {
		got, err := d.ContainerHealthy(t.Context(), name)
		if err != nil || got != want {
			t.Fatalf("ContainerHealthy(%s) = %v, %v; want %v", name, got, err, want)
		}
	}
	if _, err := d.ContainerHealthy(t.Context(), "absent"); err == nil {
		t.Fatal("ContainerHealthy(absent): want error")
	}
	if got, err := d.StartedAt(t.Context(), "web"); err != nil || !got.Equal(started) {
		t.Fatalf("StartedAt = %v, %v", got, err)
	}
	list, err := d.List(t.Context())
	if err != nil || len(list) != len(api.containers) {
		t.Fatalf("List = %+v, %v", list, err)
	}
	if err := d.Restart(t.Context(), "web"); err != nil || !slices.Equal(api.restarts(), []string{"web"}) {
		t.Fatalf("Restart: %v, restarted %v", err, api.restarts())
	}
	if builds != 3 {
		t.Fatalf("builds = %d, want retries until the client is built, then reuse", builds)
	}
	if err := d.Close(); err != nil || !api.closed {
		t.Fatalf("Close: %v, closed %v", err, api.closed)
	}
}

func TestBytesKV(t *testing.T) {
	t.Parallel()

	chk := command.New(hcfg.Command{Name: "queue", Run: []string{"queue-ok"}}, &fakeProbe{}, nil, time.Now, nil)
	kv := bytesKV{state: chk}
	if err := kv.Restore(""); err != nil {
		t.Fatalf("Restore of nothing (a fresh install): %v", err)
	}
	if err := kv.Restore(`{"strikes":1}`); err != nil {
		t.Fatal(err)
	}
	if got, err := kv.Export(); err != nil || !strings.Contains(got, `"strikes":1`) {
		t.Fatalf("Export = %q, %v", got, err)
	}
	if err := kv.Restore("{"); err == nil {
		t.Fatal("Restore of garbage: want error")
	}
}

func TestContainersStateSurvivesARestart(t *testing.T) {
	t.Parallel()

	api := &fakeDocker{containers: map[string]docker.Container{
		"web": {Name: "web", RestartPolicy: "always", Running: true, Status: "running"},
	}}
	set := buildContainersCheck(&hcfg.Containers{Common: commonOf(time.Minute, 0)}, lazyOver(api, nil), time.Now)
	if err := set.Persisters[0].Restore(store.State{}); err != nil {
		t.Fatalf("restore on a fresh install: %v", err)
	}
	set.Checks[0].Run(t.Context())

	var st store.State
	if err := set.Persisters[0].Save(&st); err != nil || !strings.Contains(st.KV[containersStateKey], "web") {
		t.Fatalf("saved kv = %v, %v", st.KV, err)
	}
}

func TestFreshnessStatePersists(t *testing.T) {
	t.Parallel()

	s := newFreshnessState([]string{"backup", "sync"})
	at := time.Unix(1_700_000_000, 0)
	stored := freshness.NewKVState(nil)
	stored.SetFirstMissing("backup", at)
	kv := stored.Export()
	kv["kernel.state"] = "not mine"

	if err := s.Restore(store.State{KV: kv}); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.FirstMissing("backup"); !ok || !got.Equal(at) {
		t.Fatalf("FirstMissing = %v, %v", got, ok)
	}
	s.SetFirstMissing("sync", at)
	s.ClearFirstMissing("backup")

	// The store's kv is upsert-only, like the real one: a cleared mark must
	// be overwritten, or a restart would restore it.
	st := store.State{KV: maps.Clone(kv)}
	st.KV["kernel.state"] = "kept"
	saved := store.State{}
	if err := s.Save(&saved); err != nil {
		t.Fatal(err)
	}
	maps.Copy(st.KV, saved.KV)
	if st.KV["kernel.state"] != "kept" {
		t.Fatalf("saved kv = %v, want the other keys kept", st.KV)
	}

	restarted := newFreshnessState([]string{"backup", "sync"})
	if err := restarted.Restore(st); err != nil {
		t.Fatal(err)
	}
	if got, ok := restarted.FirstMissing("backup"); ok {
		t.Fatalf("cleared mark came back after a restart: %v", got)
	}
	if got, ok := restarted.FirstMissing("sync"); !ok || !got.Equal(at) {
		t.Fatalf("FirstMissing(sync) after a restart = %v, %v", got, ok)
	}
}

func TestOSFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	small := filepath.Join(dir, "stamp")
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(small, []byte("1700000000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(big, make([]byte, maxStampBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}

	var f osFiles
	if data, err := f.ReadFile(small); err != nil || string(data) != "1700000000\n" {
		t.Fatalf("ReadFile = %q, %v", data, err)
	}
	if _, err := f.ReadFile(big); err == nil {
		t.Fatal("ReadFile of an oversized file: want error")
	}
	if mt, err := f.ModTime(small); err != nil || mt.IsZero() {
		t.Fatalf("ModTime = %v, %v", mt, err)
	}
	for _, read := range []func(string) error{
		func(p string) error { _, err := f.ReadFile(p); return err },
		func(p string) error { _, err := f.ModTime(p); return err },
	} {
		if err := read(filepath.Join(dir, "missing")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("missing file error = %v, want fs.ErrNotExist", err)
		}
	}
}

// failingCommand is a command entry whose probe fails and is fixed after one
// failure.
func failingCommand(fix hcfg.Fix, report hcfg.Report) hcfg.Command {
	fix.After, fix.MaxPerHour = 1, 3

	return hcfg.Command{
		Name: "queue", Run: []string{"queue-ok"}, Timeout: hcfg.Duration(time.Second), Fix: &fix,
		Report: report, Common: commonOf(time.Minute, 0),
	}
}

func TestCommandFixesAreHandedToTheRunner(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		report hcfg.Report
		mode   hcfg.Mode
		send   bool
	}{{hcfg.ReportAlert, hcfg.ModeSMS, true}, {hcfg.ReportJournal, hcfg.ModeTLGOrSMS, false}} {
		probe := &fakeProbe{codes: map[string]int{"queue-ok": 1}}
		api := &fakeDocker{containers: map[string]docker.Container{"worker": {Name: "worker"}}}
		cmd := failingCommand(hcfg.Fix{RestartContainer: "worker"}, tt.report)
		cmd.Mode = tt.mode
		set := buildCommandChecks([]hcfg.Command{cmd}, probe, lazyOver(api, nil), false, zap.NewNop(), nil)

		res := set.Checks[0].Run(t.Context())
		if !hasKey(res.Readings, "command/queue", health.Bad) {
			t.Fatalf("result = %+v", res)
		}
		if !slices.Equal(api.restarts(), []string{"worker"}) {
			t.Fatalf("restarted = %v, the daemon fixes", api.restarts())
		}
		fixes := set.Fixes[0].TakeFixes()
		if len(fixes) != 1 || fixes[0].Check != "command" || fixes[0].Key != "command/queue/fix" ||
			fixes[0].Send != tt.send || fixes[0].Mode != health.Mode(tt.mode) ||
			!strings.Contains(fixes[0].Text, "restarted container worker") {
			t.Fatalf("report %s: fixes = %+v", tt.report, fixes)
		}
		if again := set.Fixes[0].TakeFixes(); len(again) != 0 {
			t.Fatalf("fixes taken twice: %+v", again)
		}
	}
}

func TestCommandOutputPatternsReachTheCheck(t *testing.T) {
	t.Parallel()

	probe := &fakeProbe{
		codes: map[string]int{"queue-ok": 0},
		out:   map[string]string{"queue-ok": "queue DEGRADED\n"},
	}
	cmd := failingCommand(hcfg.Fix{RestartContainer: "worker"}, hcfg.ReportAlert)
	cmd.Fix = nil
	cmd.ForbidOutput = "DEGRADED"
	set := buildCommandChecks([]hcfg.Command{cmd}, probe, lazyOver(&fakeDocker{}, nil), false, zap.NewNop(), nil)

	res := set.Checks[0].Run(t.Context())
	if !hasKey(res.Readings, "command/queue", health.Bad) || !strings.Contains(res.Readings[0].Text, "forbid_output") {
		t.Fatalf("result = %+v", res)
	}
}

func TestOneShotCommandChecksNeverFix(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		fix  hcfg.Fix
		want string
	}{
		{"restart", hcfg.Fix{RestartContainer: "worker"}, "command queue: fix would restart container worker"},
		{"run", hcfg.Fix{Run: []string{"queue-fix", "--secret-arg"}}, "command queue: fix would run queue-fix"},
		// A fix command identical to the probe still never runs.
		{"same argv", hcfg.Fix{Run: []string{"queue-ok"}}, "command queue: fix would run queue-ok"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			probe := &fakeProbe{codes: map[string]int{"queue-ok": 1}}
			api := &fakeDocker{containers: map[string]docker.Container{"worker": {Name: "worker"}}}
			cmd := failingCommand(tt.fix, hcfg.ReportAlert)
			set := buildCommandChecks([]hcfg.Command{cmd}, probe, lazyOver(api, nil), true, zap.NewNop(), nil)

			res := set.Checks[0].Run(t.Context())
			if !hasKey(res.Readings, "command/queue", health.Bad) || res.Err != nil {
				t.Fatalf("result = %+v", res)
			}
			if runs := probe.runs(); len(runs) != 1 || !slices.Equal(runs[0], []string{"queue-ok"}) {
				t.Fatalf("ran %v, want the probe only", runs)
			}
			if len(api.restarts()) != 0 {
				t.Fatalf("restarted %v in a one-shot run", api.restarts())
			}
			fixes := set.Fixes[0].TakeFixes()
			if len(fixes) != 1 || fixes[0].Text != tt.want {
				t.Fatalf("fixes = %+v, want %q", fixes, tt.want)
			}

			// The next run probes again.
			set.Checks[0].Run(t.Context())
			if runs := probe.runs(); len(runs) != 2 || !slices.Equal(runs[1], []string{"queue-ok"}) {
				t.Fatalf("ran %v, want the probe again", runs)
			}
		})
	}
}

func TestRunCheckOnceReportsButNeverRunsFixes(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "fixed")
	body := "command:\n" +
		"  - name: queue\n" +
		"    run: [\"false\"]\n" +
		"    timeout: 10s\n" +
		"    fix:\n" +
		"      after: 1\n" +
		"      run: [\"touch\", \"" + marker + "\"]\n"
	path, _ := writeHealthConfig(t, body)
	cio, stdout, stderr := testIO(nil, time.Unix(0, 0))

	if code := runCheckOnce(t.Context(), &config{HealthConfig: path}, cio); code != exitOK {
		t.Fatalf("code = %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the fix command ran in check --once: %v", err)
	}
	out := stdout.String()
	for _, want := range []string{
		"BAD command/queue: command queue: probe exited with status 1\n",
		"WOULD FIX command/queue/fix: command queue: fix would run touch\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout lacks %q:\n%s", want, out)
		}
	}
}

func TestDaemonCommandFixRuns(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "fixed")
	cmd := failingCommand(hcfg.Fix{Run: []string{"touch", marker}}, hcfg.ReportJournal)
	cmd.Run = []string{"false"}
	hs := &healthSetup{Config: &hcfg.Config{Command: []hcfg.Command{cmd}}}
	set := commandChecks(hs, lazyOver(&fakeDocker{}, nil), nil, zap.NewNop())

	set.Checks[0].Run(t.Context())
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the daemon's fix did not run: %v", err)
	}
	if fixes := set.Fixes[0].TakeFixes(); len(fixes) != 1 || fixes[0].Send {
		t.Fatalf("fixes = %+v", fixes)
	}
}

func TestMergeCheckSetsKeepsFixes(t *testing.T) {
	t.Parallel()

	a, b := &fakeFixSource{}, &fakeFixSource{}
	set := mergeCheckSets([]checkSet{{Fixes: []runner.FixSource{a}}, {Fixes: []runner.FixSource{b}}})
	if len(set.Fixes) != 2 {
		t.Fatalf("fixes = %v", set.Fixes)
	}
}

type fakeFixSource struct{ fixes []runner.Fix }

func (f *fakeFixSource) TakeFixes() []runner.Fix {
	out := f.fixes
	f.fixes = nil

	return out
}

func TestFreshnessStateKeepsStamps(t *testing.T) {
	t.Parallel()

	s := newFreshnessState([]string{"backup", "sync"})
	at := time.Unix(1_700_000_000, 0)
	s.RecordStamp("backup", at)
	s.RecordNoStamp("sync", false)

	saved := store.State{}
	if err := s.Save(&saved); err != nil {
		t.Fatal(err)
	}
	// Upsert-only kv: an entry without a stamp is saved empty.
	if saved.KV["freshness.backup.stamp"] != "1700000000" || saved.KV["freshness.backup.read_ok"] != "1" ||
		saved.KV["freshness.sync.stamp"] != "" || saved.KV["freshness.sync.read_ok"] != "0" {
		t.Fatalf("saved kv = %v", saved.KV)
	}

	restarted := newFreshnessState([]string{"backup", "sync"})
	if err := restarted.Restore(saved); err != nil {
		t.Fatal(err)
	}
	got := store.State{}
	if err := restarted.Save(&got); err != nil {
		t.Fatal(err)
	}
	if got.KV["freshness.backup.stamp"] != "1700000000" || got.KV["freshness.sync.read_ok"] != "0" {
		t.Fatalf("stamps lost across a restart: %v", got.KV)
	}
}

// TestSummaryGroups: each service check's summary_group, keyed by its check
// name; checks without one are left out.
func TestSummaryGroups(t *testing.T) {
	t.Parallel()

	group := func(g string) hcfg.Common { return hcfg.Common{SummaryGroup: g} }
	cfg := &hcfg.Config{
		Network:    &hcfg.Network{Common: group("base")},
		UPS:        &hcfg.UPS{Common: group("base")},
		Containers: &hcfg.Containers{},
		HTTP: []hcfg.HTTP{
			{Name: "api", URL: "https://api.example.org/", Common: group("web")},
			{Name: "plain", URL: "https://plain.example.org/"},
		},
		Freshness: []hcfg.Freshness{{Name: "db-dump", Path: "/var/lib/example/db.stamp", Common: group("backups")}},
		Command: []hcfg.Command{{
			Name: "port-guard", Run: []string{"/usr/local/bin/port-ok"}, Timeout: hcfg.Duration(time.Second),
			Common: group("jobs"),
		}},
	}
	want := map[string]string{
		"network": "base", "ups": "base", "http/api": "web", "freshness/db-dump": "backups",
		"command/port-guard": "jobs",
	}
	if got := summaryGroups(cfg); !maps.Equal(got, want) {
		t.Errorf("groups = %v, want %v", got, want)
	}
	if got := summaryGroups(nil); len(got) != 0 {
		t.Errorf("no config: groups = %v", got)
	}

	// Drift guard: every grouped name is the name of a check built from the
	// same configuration.
	hs := &healthSetup{Config: cfg}
	d := lazyOver(&fakeDocker{}, nil)
	set := mergeCheckSets([]checkSet{
		buildNetworkCheck(cfg.Network, fakeGateway{}, fakePinger{}),
		buildUPSCheck(cfg.UPS, true, nil, "ups"),
		containersChecks(hs, d), httpChecks(hs, d, nil), freshnessChecks(hs), commandChecks(hs, d, nil, zap.NewNop()),
	})
	if len(set.Errors) != 0 {
		t.Fatalf("start errors: %+v", set.Errors)
	}
	for name := range summaryGroups(cfg) {
		if !slices.ContainsFunc(set.Checks, func(c health.Check) bool { return c.Name == name }) {
			t.Errorf("group key %q names no built check", name)
		}
	}
}

// TestFreshnessChecksFeedTheSummaryStamps: the freshness checks hand their
// shared state to the summary, which reads each entry's stamp from it.
func TestFreshnessChecksFeedTheSummaryStamps(t *testing.T) {
	t.Parallel()

	hs := &healthSetup{Config: &hcfg.Config{Freshness: []hcfg.Freshness{{Name: "backup"}}}}
	set := freshnessChecks(hs)
	state, ok := set.Stamps.(*freshnessState)
	if !ok || len(set.Persisters) != 1 || set.Persisters[0] != state {
		t.Fatalf("stamps = %#v, want the persisted freshness state", set.Stamps)
	}
	at := time.Unix(1_700_000_000, 0)
	state.RecordStamp("backup", at)
	if stamp, present, readOK := set.Stamps.Stamp("backup"); !stamp.Equal(at) || !present || !readOK {
		t.Errorf("stamp = %v %v %v", stamp, present, readOK)
	}
	if empty := freshnessChecks(&healthSetup{Config: &hcfg.Config{}}); empty.Stamps != nil {
		t.Errorf("no freshness checks: stamps = %v, want a nil interface", empty.Stamps)
	}
}

func TestMergeCheckSetsKeepsSummaryFeeds(t *testing.T) {
	t.Parallel()

	stamps, probe := newFreshnessState(nil), &probeState{}
	set := mergeCheckSets([]checkSet{{}, {Stamps: stamps}, {Probe: probe}, {}})
	if set.Stamps != stamps || set.Probe != probe {
		t.Fatalf("stamps = %v, probe = %v", set.Stamps, set.Probe)
	}
	if empty := mergeCheckSets(nil); empty.Stamps != nil || empty.Probe != nil {
		t.Fatalf("no feeds: stamps = %v, probe = %v, want nil interfaces", empty.Stamps, empty.Probe)
	}
}

type fakeLookup struct {
	addrs []netip.Addr
	err   error
}

func (f fakeLookup) Lookup(context.Context, string) ([]netip.Addr, error) { return f.addrs, f.err }

func TestDoHResolverMapsErrors(t *testing.T) {
	t.Parallel()

	errOther := errors.New("DNS error SERVFAIL")
	addr := netip.MustParseAddr("192.0.2.7")

	tests := []struct {
		name      string
		in        error
		addrs     []netip.Addr
		want      error
		wantOther bool
	}{
		{name: "success", addrs: []netip.Addr{addr}},
		{name: "nxdomain", in: fmt.Errorf("lookup: %w", doh.ErrNXDomain), want: httpcheck.ErrNameNotFound},
		{name: "no data", in: fmt.Errorf("lookup: %w", doh.ErrNoAddresses), want: httpcheck.ErrNoAddress},
		{name: "other error passes through", in: errOther, want: errOther, wantOther: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := dohResolver{fakeLookup{addrs: tt.addrs, err: tt.in}}.Lookup(t.Context(), "www.example.org")
			if tt.want == nil {
				if err != nil || len(got) != 1 || got[0] != addr {
					t.Fatalf("Lookup() = %v, %v, want the address", got, err)
				}

				return
			}
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
			if tt.wantOther && (errors.Is(err, httpcheck.ErrNameNotFound) || errors.Is(err, httpcheck.ErrNoAddress)) {
				t.Errorf("error = %v must not map onto a sentinel", err)
			}
		})
	}
}

// TestFreshnessURLEntryReadsItsStampOverHTTP: a url entry is read through the
// httpstamp adapter, with a header whose secret comes from the environment.
func TestFreshnessURLEntryReadsItsStampOverHTTP(t *testing.T) {
	t.Setenv("TEST_STAMP_TOKEN", "s3cret-value")

	now := time.Now()
	var gotHeader atomic.Value // the handler runs on the server's goroutine
	gotHeader.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader.Store(r.Header.Get("X-Token"))
		_, _ = fmt.Fprint(w, now.Add(-time.Hour).Unix())
	}))
	defer srv.Close()

	hs := &healthSetup{Config: &hcfg.Config{Freshness: []hcfg.Freshness{{
		Name: "dump", URL: srv.URL, Content: hcfg.ContentEpoch, MaxAge: hcfg.Duration(26 * time.Hour),
		Timeout: hcfg.Duration(5 * time.Second), Common: commonOf(time.Minute, 0),
		Headers: []hcfg.Header{{Name: "X-Token", ValueEnv: "TEST_STAMP_TOKEN"}},
	}}}}
	set := freshnessChecks(hs)

	res := set.Checks[0].Run(t.Context())
	if res.Err != nil || !hasKey(res.Readings, "freshness/dump", health.Good) {
		t.Fatalf("result = %+v, want OK from the fetched stamp", res)
	}
	if got := gotHeader.Load(); got != "s3cret-value" {
		t.Errorf("header = %q, want the env secret", got)
	}
	want := now.Add(-time.Hour).Unix()
	if stamp, present, readOK := set.Stamps.Stamp("dump"); !present || !readOK || stamp.Unix() != want {
		t.Errorf("stamp = %v %v %v", stamp, present, readOK)
	}
}

// TestHTTPCheckJudgesTheFirstResponseOfARedirect: without follow_redirects a
// redirecting server is judged on its 302, not on the page behind it.
func TestHTTPCheckJudgesTheFirstResponseOfARedirect(t *testing.T) {
	t.Parallel()

	var followed atomic.Bool // the handler runs on the server's goroutine
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/final" {
			followed.Store(true)

			return
		}
		http.Redirect(w, r, "/final", http.StatusFound)
	}))
	defer srv.Close()

	entry := func(status [2]int) hcfg.HTTP {
		return hcfg.HTTP{
			Name: "app", URL: srv.URL, Timeout: hcfg.Duration(5 * time.Second), Status: status,
			Common: commonOf(time.Minute, 0),
		}
	}
	bad := buildHTTPChecks([]hcfg.HTTP{entry([2]int{200, 299})}, lazyOver(&fakeDocker{}, nil), nil).Checks[0].Run(
		t.Context(),
	)
	if !hasKey(bad.Readings, "http/app", health.Bad) {
		t.Fatalf("result = %+v, want Bad: the 302 is outside 200-299", bad)
	}
	ok := buildHTTPChecks([]hcfg.HTTP{entry([2]int{300, 399})}, lazyOver(&fakeDocker{}, nil), nil).Checks[0].Run(
		t.Context(),
	)
	if !hasKey(ok.Readings, "http/app", health.Good) {
		t.Fatalf("result = %+v, want OK: the 302 is inside 300-399", ok)
	}
	if followed.Load() {
		t.Error("the redirect was followed")
	}
}

// TestHTTPCheckResolvesThroughItsDoHEndpoint: an entry that sets doh resolves
// the host through that endpoint, and the target is dialled at the answer.
func TestHTTPCheckResolvesThroughItsDoHEndpoint(t *testing.T) {
	t.Parallel()

	web := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer web.Close()
	webURL, err := url.Parse(web.URL)
	if err != nil {
		t.Fatal(err)
	}
	port := webURL.Port()

	var asked []string
	var mu sync.Mutex
	dohSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var q dnsmessage.Message
		if err := q.Unpack(body); err != nil || len(q.Questions) != 1 {
			http.Error(w, "bad query", http.StatusBadRequest)

			return
		}
		mu.Lock()
		asked = append(asked, q.Questions[0].Name.String())
		mu.Unlock()
		resp := dnsmessage.Message{Questions: q.Questions}
		resp.ID, resp.Response = q.ID, true
		if q.Questions[0].Type == dnsmessage.TypeA {
			resp.Answers = []dnsmessage.Resource{
				{
					Header: dnsmessage.ResourceHeader{
						Name:  q.Questions[0].Name,
						Type:  dnsmessage.TypeA,
						Class: dnsmessage.ClassINET,
						TTL:   60,
					},
					Body: &dnsmessage.AResource{A: [4]byte{127, 0, 0, 1}},
				},
			}
		}
		packed, _ := resp.Pack()
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(packed)
	}))
	defer dohSrv.Close()

	set := buildHTTPChecks([]hcfg.HTTP{{
		Name: "app", URL: "http://app.example.org:" + port + "/", DoH: dohSrv.URL,
		Timeout: hcfg.Duration(5 * time.Second), Status: [2]int{200, 299}, Common: commonOf(time.Minute, 0),
	}}, lazyOver(&fakeDocker{}, nil), nil)

	res := set.Checks[0].Run(t.Context())
	if res.Err != nil || !hasKey(res.Readings, "http/app", health.Good) {
		t.Fatalf("result = %+v, want OK through the DoH answer", res)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) == 0 || asked[0] != "app.example.org." {
		t.Errorf("DoH queries = %v, want app.example.org.", asked)
	}
}

// TestCommandCheckJudgesItsOutputThroughTheRunner: the daemon's probe runner
// captures output, and the check judges expect_output on it.
func TestCommandCheckJudgesItsOutputThroughTheRunner(t *testing.T) {
	t.Parallel()

	script := filepath.Join(t.TempDir(), "probe.sh")
	// Run through /bin/sh rather than exec'ing the script: a parallel test's
	// fork can inherit the write descriptor and fail the exec with ETXTBSY.
	if err := os.WriteFile(script, []byte("echo 'queue DEGRADED'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	entry := hcfg.Command{
		Name: "queue", Run: []string{"/bin/sh", script}, Timeout: hcfg.Duration(5 * time.Second),
		ExpectOutput: "HEALTHY", Common: commonOf(time.Minute, 0),
	}
	set := commandChecks(
		&healthSetup{Config: &hcfg.Config{Command: []hcfg.Command{entry}}},
		lazyOver(&fakeDocker{}, nil),
		nil,
		zap.NewNop(),
	)

	res := set.Checks[0].Run(t.Context())
	if !hasKey(res.Readings, "command/queue", health.Bad) || !strings.Contains(res.Readings[0].Text, "expect_output") {
		t.Fatalf("result = %+v, want Bad on the unmatched expect_output", res)
	}
}

func TestLazyDockerForTheMemoryGuard(t *testing.T) {
	t.Parallel()

	api := &fakeDocker{containers: map[string]docker.Container{
		"web-app": {ID: "aaaa", Name: "web-app"}, "db": {ID: "bbbb", Name: "db"},
	}}
	d := lazyOver(api, nil)
	names, err := d.ContainerNames(t.Context())
	if err != nil || !maps.Equal(names, map[string]string{"aaaa": "web-app", "bbbb": "db"}) {
		t.Fatalf("ContainerNames() = %v, %v", names, err)
	}
	if api.lists != 0 {
		t.Fatalf("ContainerNames() made %d inspecting lists, want the plain list only", api.lists)
	}
	if err := d.Stop(t.Context(), "web-app"); err != nil || !slices.Equal(api.stopped, []string{"web-app"}) {
		t.Fatalf("Stop() = %v, stopped %v", err, api.stopped)
	}

	api.err = errors.New("engine error")
	if _, err := d.ContainerNames(t.Context()); !errors.Is(err, api.err) {
		t.Fatalf("failed list: err = %v", err)
	}
	if err := d.Stop(t.Context(), "web-app"); !errors.Is(err, api.err) {
		t.Fatalf("failed stop: err = %v", err)
	}

	broken := lazyOver(nil, errors.New("bad DOCKER_HOST"))
	if _, err := broken.ContainerNames(t.Context()); !errors.Is(err, errDockerUnavailable) {
		t.Fatalf("no client: err = %v, want errDockerUnavailable", err)
	}
	if err := broken.Stop(t.Context(), "web-app"); !errors.Is(err, errDockerUnavailable) {
		t.Fatalf("no client: err = %v, want errDockerUnavailable", err)
	}
}

// TestLazyDockerNamesContainersWhateverTheirRestartPolicy pins that the guard's
// id->name map holds every container, so a one-off (restart policy "no") is
// as guardable as one under always or unless-stopped.
func TestLazyDockerNamesContainersWhateverTheirRestartPolicy(t *testing.T) {
	t.Parallel()

	api := &fakeDocker{containers: map[string]docker.Container{
		"nightly-import": {ID: "aaaa", Name: "nightly-import", Running: true, RestartPolicy: "no"},
		"web-app":        {ID: "bbbb", Name: "web-app", Running: true, RestartPolicy: "always"},
	}}
	names, err := lazyOver(api, nil).ContainerNames(t.Context())
	want := map[string]string{"aaaa": "nightly-import", "bbbb": "web-app"}
	if err != nil || !maps.Equal(names, want) {
		t.Fatalf("ContainerNames() = %v, %v; want %v", names, err, want)
	}
}

func TestLazyDockerAuditsMemoryLimits(t *testing.T) {
	t.Parallel()

	api := &fakeDocker{containers: map[string]docker.Container{
		"web-app": {Name: "web-app", Running: true, RestartPolicy: "unless-stopped"},
		"db":      {Name: "db", Running: true, RestartPolicy: "always", MemoryLimit: 4 << 30},
		"backup":  {Name: "backup", Running: false, RestartPolicy: "no"},
		"worker":  {Name: "worker", Running: false, Status: "restarting", RestartPolicy: "always"},
	}}
	d := lazyOver(api, nil)

	list, err := d.AuditContainers(t.Context())
	slices.SortFunc(list, func(a, b memory.Container) int { return strings.Compare(a.Name, b.Name) })
	want := []memory.Container{
		{Name: "backup", RestartPolicy: "no"},
		{Name: "db", Running: true, HasLimit: true, RestartPolicy: "always"},
		{Name: "web-app", Running: true, RestartPolicy: "unless-stopped"},
		{Name: "worker", Restarting: true, RestartPolicy: "always"},
	}
	if err != nil || !slices.Equal(list, want) {
		t.Fatalf("AuditContainers() = %+v, %v; want %+v", list, err, want)
	}

	api.err = errors.New("engine error")
	if _, err := d.AuditContainers(t.Context()); !errors.Is(err, api.err) {
		t.Fatalf("failed list: err = %v", err)
	}
	broken := lazyOver(nil, errors.New("bad DOCKER_HOST"))
	if _, err := broken.AuditContainers(t.Context()); !errors.Is(err, errDockerUnavailable) {
		t.Fatalf("no client: err = %v, want errDockerUnavailable", err)
	}
}

// TestCommandValueDetailMasksSecrets: a command check built from config with a
// value block shows *** where its captured detail holds a daemon secret.
func TestCommandValueDetailMasksSecrets(t *testing.T) {
	t.Setenv("BOT_SMTP_PASS", "fake-smtp-password-1")

	entry := failingCommand(hcfg.Fix{}, hcfg.ReportAlert)
	entry.Fix = nil
	entry.Value = &hcfg.Value{Capture: `pass=(\S+)`}
	hs := &healthSetup{Config: &hcfg.Config{Command: []hcfg.Command{entry}}}
	probe := &fakeProbe{
		codes: map[string]int{"queue-ok": 1},
		out:   map[string]string{"queue-ok": "pass=fake-smtp-password-1"},
	}

	set := buildCommandChecks(
		hs.Config.Command,
		probe,
		lazyOver(&fakeDocker{}, nil),
		false,
		zap.NewNop(),
		newMasker(hs),
	)

	res := set.Checks[0].Run(t.Context())
	if len(res.Readings) == 0 || strings.Contains(res.Readings[0].Text, "fake-smtp-password-1") ||
		!strings.Contains(res.Readings[0].Text, "***") {
		t.Fatalf("result = %+v, want the secret masked", res)
	}
}

// TestHTTPValueDetailMasksURLSecrets proves the gathered URL secrets reach the
// detail masker: a server echoing the request's token and basic-auth password
// must not leak them into the reading text.
func TestHTTPValueDetailMasksURLSecrets(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pass, _ := r.BasicAuth()
		body := map[string]string{"echo": r.URL.Query().Get("token") + "/" + pass}
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	t.Cleanup(srv.Close)

	rawURL := strings.Replace(srv.URL, "http://", "http://fake-user-1:fake-pass-1@", 1) + "/x?token=fake-token-1"
	e := hcfg.HTTP{
		Name:    "web-app",
		URL:     rawURL,
		Timeout: hcfg.Duration(5 * time.Second),
		Status:  [2]int{200, 399},
		Value:   &hcfg.Value{Path: ".echo", Format: "got {}"},
	}

	masker := detail.NewMasker(secretValues(func(string) string { return "" }, &hcfg.Config{HTTP: []hcfg.HTTP{e}}))
	chk, err := httpcheck.New(e, httpcheck.Options{
		LookupEnv: func(string) (string, bool) { return "", false },
		Masker:    masker,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	res := chk.Run(t.Context())
	if len(res.Readings) != 1 {
		t.Fatalf("readings = %+v (err %v)", res.Readings, res.Err)
	}

	text := res.Readings[0].Text
	leaked := strings.Contains(text, "fake-token-1") || strings.Contains(text, "fake-pass-1")
	if leaked || !strings.Contains(text, "***") {
		t.Fatalf("text = %q, want secrets masked as ***", text)
	}
}
