package health

import (
	"testing"
	"time"
)

const (
	iv  = time.Minute
	key = "disks/TEST0000000001/wear"
)

func start() time.Time { return time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC) }

func rd(v Verdict, text string) []Reading {
	return []Reading{{Key: key, Verdict: v, Text: text, Mode: ModeSMS}}
}

func kinds(alerts []Alert) []AlertKind {
	out := make([]AlertKind, 0, len(alerts))
	for _, e := range alerts {
		out = append(out, e.Kind)
	}
	return out
}

func TestThresholdCountsReadingTime(t *testing.T) {
	t0 := start()
	e := NewEngine()
	th := 3 * time.Minute
	steps := []struct {
		at   time.Duration
		v    Verdict
		want []AlertKind
	}{
		{0, Bad, nil},
		{iv, Bad, nil},
		{2 * iv, Bad, nil},
		{3 * iv, Bad, []AlertKind{AlertProblem}},
		{4 * iv, Bad, nil},
		{5 * iv, Good, []AlertKind{AlertResolved}},
		{6 * iv, Good, nil},
	}
	for i, s := range steps {
		got := kinds(e.Apply(t0.Add(s.at), "disks", Timing{Interval: iv, Threshold: th}, rd(s.v, "x")))
		if len(got) != len(s.want) || (len(got) == 1 && got[0] != s.want[0]) {
			t.Fatalf("step %d: got %v want %v", i, got, s.want)
		}
	}
	if len(e.Conditions()) != 0 {
		t.Fatalf("healthy condition should not be retained: %v", e.Conditions())
	}
}

func TestThresholdZeroFiresOnFirstBad(t *testing.T) {
	t0 := start()
	e := NewEngine()
	alerts := e.Apply(t0, "c", Timing{Interval: iv}, rd(Bad, "boom"))
	if len(alerts) != 1 || alerts[0].Kind != AlertProblem {
		t.Fatalf("got %v", alerts)
	}
	ev := alerts[0]
	if ev.Check != "c" || ev.Key != key || ev.Text != "boom" || ev.Mode != ModeSMS || !ev.StreakStart.Equal(t0) {
		t.Fatalf("bad event fields: %+v", ev)
	}
}

func TestGapIsCapped(t *testing.T) {
	t0 := start()
	e := NewEngine()
	th := 10 * time.Minute
	e.Apply(t0, "c", Timing{Interval: iv, Threshold: th}, rd(Bad, "x"))
	// an hour-long gap only counts 1.5 intervals
	if alerts := e.Apply(t0.Add(time.Hour), "c", Timing{Interval: iv, Threshold: th}, rd(Bad, "x")); len(alerts) != 0 {
		t.Fatalf("unexpected %v", alerts)
	}
	c, _ := e.Condition(key)
	if c.BadFor != 90*time.Second {
		t.Fatalf("BadFor = %v", c.BadFor)
	}
	if !c.StreakStart.Equal(t0) {
		t.Fatalf("streak start moved: %v", c.StreakStart)
	}
}

func TestUnknownChangesNothing(t *testing.T) {
	t0 := start()
	e := NewEngine()
	th := 2 * time.Minute
	e.Apply(t0, "c", Timing{Interval: iv, Threshold: th}, rd(Bad, "x"))
	if alerts := e.Apply(t0.Add(iv), "c", Timing{Interval: iv, Threshold: th}, rd(Unknown, "err")); len(alerts) != 0 {
		t.Fatalf("unexpected %v", alerts)
	}
	c, _ := e.Condition(key)
	if !c.LastReadingAt.Equal(t0) || c.BadFor != 0 {
		t.Fatalf("unknown altered state: %+v", c)
	}
	// next judged reading is capped relative to t0: 1.5 min < 2 min
	if alerts := e.Apply(t0.Add(5*iv), "c", Timing{Interval: iv, Threshold: th}, rd(Bad, "x")); len(alerts) != 0 {
		t.Fatalf("unexpected %v", alerts)
	}
	if alerts := e.Apply(t0.Add(6*iv), "c", Timing{Interval: iv, Threshold: th}, rd(Bad, "x")); len(alerts) != 1 {
		t.Fatalf("expected problem, got %v", alerts)
	}
}

func TestUnknownOnHealthyCreatesNothing(t *testing.T) {
	t0 := start()
	e := NewEngine()
	e.Apply(t0, "c", Timing{Interval: iv}, rd(Unknown, "err"))
	if len(e.Conditions()) != 0 {
		t.Fatal("unknown created a condition")
	}
}

func TestGoodResetsStreakWithoutMessage(t *testing.T) {
	t0 := start()
	e := NewEngine()
	e.Apply(t0, "c", Timing{Interval: iv, Threshold: time.Hour}, rd(Bad, "x"))
	if alerts := e.Apply(t0.Add(iv), "c", Timing{Interval: iv, Threshold: time.Hour}, rd(Good, "")); len(alerts) != 0 {
		t.Fatalf("unexpected %v", alerts)
	}
	if len(e.Conditions()) != 0 {
		t.Fatal("streak not reset")
	}
}

func TestReadingSinceSetsStreakStart(t *testing.T) {
	t0 := start()
	e := NewEngine()
	since := t0.Add(-15 * time.Minute)
	r := []Reading{{Key: key, Verdict: Bad, Text: "hot", Since: since}}
	alerts := e.Apply(t0, "c", Timing{Interval: iv}, r)
	if len(alerts) != 1 || !alerts[0].StreakStart.Equal(since) {
		t.Fatalf("got %+v, want streak start %v", alerts, since)
	}
	// A later Since never moves an existing streak, and a future one is ignored.
	r[0].Since = t0.Add(time.Hour)
	e.Apply(t0.Add(iv), "c", Timing{Interval: iv}, r)
	if got := e.Conditions()[0].StreakStart; !got.Equal(since) {
		t.Fatalf("streak start moved to %v", got)
	}
	e2 := NewEngine()
	if got := e2.Apply(t0, "c", Timing{Interval: iv}, r); !got[0].StreakStart.Equal(t0) {
		t.Fatalf("future Since honoured: %+v", got)
	}
}

func TestResolvedCarriesStreakStart(t *testing.T) {
	t0 := start()
	e := NewEngine()
	e.Apply(t0, "c", Timing{Interval: iv}, rd(Bad, "boom"))
	alerts := e.Apply(t0.Add(iv), "c", Timing{Interval: iv}, rd(Good, ""))
	if len(alerts) != 1 || alerts[0].Kind != AlertResolved || !alerts[0].StreakStart.Equal(t0) ||
		alerts[0].Text != "boom" {
		t.Fatalf("got %+v", alerts)
	}
}

func TestEventReadings(t *testing.T) {
	t0 := start()
	e := NewEngine()
	rs := []Reading{
		{Key: "a", Verdict: Bad, Text: "one", Kind: Event, Mode: ModeTelegram},
		{Key: "a", Verdict: Bad, Text: "two", Kind: Event},
		{Key: "a", Verdict: Good, Text: "three", Kind: Event},
		{Key: "a", Text: "four", Kind: Event},
	}
	alerts := e.Apply(t0, "c", Timing{Interval: iv}, rs)
	if len(alerts) != 4 || alerts[0].Kind != AlertEvent || alerts[1].Text != "two" || alerts[3].Text != "four" ||
		alerts[0].Mode != ModeTelegram {
		t.Fatalf("got %+v", alerts)
	}
	if len(e.Conditions()) != 0 {
		t.Fatal("event readings kept state")
	}
}

func TestClear(t *testing.T) {
	t0 := start()
	e := NewEngine()
	e.Apply(t0, "c", Timing{Interval: iv}, rd(Bad, "x"))
	if !e.Clear(key) || e.Clear(key) {
		t.Fatal("Clear should report presence once")
	}
	if alerts := e.Apply(t0.Add(iv), "c", Timing{Interval: iv}, rd(Good, "")); len(alerts) != 0 {
		t.Fatalf("resolved after clear: %v", alerts)
	}
}

func TestRestoreRoundTrip(t *testing.T) {
	t0 := start()
	e := NewEngine()
	e.Apply(t0, "c", Timing{Interval: iv}, rd(Bad, "x"))
	e.Apply(t0, "c", Timing{Interval: iv, Threshold: time.Hour}, []Reading{{Key: "b", Verdict: Bad, Text: "y"}})
	saved := e.Conditions()
	if len(saved) != 2 || saved[0].Key != "b" {
		t.Fatalf("not sorted/complete: %+v", saved)
	}
	f := NewEngine()
	f.Restore(saved)
	if open := f.OpenConditions(); len(open) != 1 || open[0].Key != key {
		t.Fatalf("open = %+v", open)
	}
	alerts := f.Apply(t0.Add(iv), "c", Timing{Interval: iv}, rd(Good, ""))
	if len(alerts) != 1 || alerts[0].Kind != AlertResolved {
		t.Fatalf("restored open not resolved: %v", alerts)
	}
}

func TestNegativeElapsedAddsNothing(t *testing.T) {
	t0 := start()
	e := NewEngine()
	e.Apply(t0, "c", Timing{Interval: iv, Threshold: time.Hour}, rd(Bad, "x"))
	e.Apply(t0.Add(-time.Hour), "c", Timing{Interval: iv, Threshold: time.Hour}, rd(Bad, "x"))
	if c, _ := e.Condition(key); c.BadFor != 0 {
		t.Fatalf("BadFor = %v", c.BadFor)
	}
}

func TestRestoredOpenDoesNotRepeatProblem(t *testing.T) {
	t0 := start()
	e := NewEngine()
	e.Apply(t0, "c", Timing{Interval: iv}, rd(Bad, "x"))
	f := NewEngine()
	f.Restore(e.Conditions())

	if alerts := f.Apply(t0.Add(iv), "c", Timing{Interval: iv}, rd(Bad, "x")); len(alerts) != 0 {
		t.Fatalf("duplicate after restore: %v", alerts)
	}
}

func TestUnknownKeepsOpen(t *testing.T) {
	t0 := start()
	e := NewEngine()
	e.Apply(t0, "c", Timing{Interval: iv}, rd(Bad, "x"))

	if alerts := e.Apply(t0.Add(iv), "c", Timing{Interval: iv}, rd(Unknown, "err")); len(alerts) != 0 {
		t.Fatalf("unexpected %v", alerts)
	}

	if c, _ := e.Condition(key); !c.Open {
		t.Fatal("unknown closed the condition")
	}
}

func TestMergeAddsOnlyAbsentKeys(t *testing.T) {
	t0 := start()
	e := NewEngine()
	e.Apply(t0, "c", Timing{Interval: iv}, rd(Bad, "memory"))

	e.Merge([]Condition{
		{Key: key, Check: "c", LastText: "stored", Open: true},
		{Key: "other/x", Check: "o", LastText: "stored other", Open: true},
	})

	if c, _ := e.Condition(key); c.LastText != "memory" {
		t.Fatalf("merge replaced the in-memory condition: %+v", c)
	}
	if c, ok := e.Condition("other/x"); !ok || c.LastText != "stored other" {
		t.Fatalf("merge did not add the absent key: %+v %v", c, ok)
	}
}

func TestZeroVerdictIsUnknown(t *testing.T) {
	t0 := start()
	e := NewEngine()
	e.Apply(t0, "c", Timing{Interval: iv}, rd(Bad, "x"))

	if alerts := e.Apply(t0.Add(iv), "c", Timing{Interval: iv}, []Reading{{Key: key}}); len(alerts) != 0 {
		t.Fatalf("zero-verdict reading resolved: %v", alerts)
	}
}

func TestReopen(t *testing.T) {
	t0 := start()
	th := 2 * time.Minute

	open := func() *Engine {
		e := NewEngine()
		for i := range 3 {
			e.Apply(t0.Add(time.Duration(i)*iv), "c", Timing{Interval: iv, Threshold: th}, rd(Bad, "x"))
		}
		return e
	}

	t.Run("open condition is reopened and keeps its streak", func(t *testing.T) {
		e := open()
		before, _ := e.Condition(key)
		if !before.Open {
			t.Fatal("setup: condition not open")
		}
		if !e.Reopen(key) {
			t.Fatal("Reopen reported false for an open condition")
		}
		c, ok := e.Condition(key)
		if !ok || c.Open || !c.OpenedAt.IsZero() {
			t.Fatalf("not reopened: %+v", c)
		}
		if !c.StreakStart.Equal(before.StreakStart) || c.BadFor != before.BadFor {
			t.Fatalf("streak or BadFor changed: %+v vs %+v", c, before)
		}
	})

	t.Run("next bad reading raises the problem at once", func(t *testing.T) {
		e := open()
		e.Reopen(key)
		got := e.Apply(t0.Add(3*iv), "c", Timing{Interval: iv, Threshold: th}, rd(Bad, "x"))
		if len(got) != 1 || got[0].Kind != AlertProblem {
			t.Fatalf("got %v", got)
		}
	})

	t.Run("good reading resolves silently", func(t *testing.T) {
		e := open()
		e.Reopen(key)
		if got := e.Apply(t0.Add(3*iv), "c", Timing{Interval: iv, Threshold: th}, rd(Good, "ok")); len(got) != 0 {
			t.Fatalf("unexpected alerts %v", got)
		}
		if _, ok := e.Condition(key); ok {
			t.Fatal("condition still tracked")
		}
	})

	t.Run("unopened or untracked is a no-op", func(t *testing.T) {
		e := NewEngine()
		if e.Reopen(key) {
			t.Fatal("untracked key reported true")
		}
		e.Apply(t0, "c", Timing{Interval: iv, Threshold: th}, rd(Bad, "x"))
		before, _ := e.Condition(key)
		if e.Reopen(key) {
			t.Fatal("not-open condition reported true")
		}
		if after, _ := e.Condition(key); after != before {
			t.Fatalf("changed: %+v vs %+v", after, before)
		}
	})
}

func TestResolveAfter(t *testing.T) {
	const ra = 5 * time.Minute
	type step struct {
		at   time.Duration
		v    Verdict
		text string
		want []AlertKind
		// wantText is checked on the single alert, when set.
		wantText string
		// goodSince is the expected GoodSince offset; -1 means zero.
		goodSince time.Duration
	}
	none := time.Duration(-1)
	tests := []struct {
		name  string
		ra    time.Duration
		th    time.Duration
		steps []step
		left  int // conditions left tracked at the end
	}{
		{"zero resolves at once", 0, 0, []step{
			{0, Bad, "p", []AlertKind{AlertProblem}, "p", none},
			{iv, Good, "ok", []AlertKind{AlertResolved}, "ok", none},
		}, 0},
		{"good waits then resolves with completing text", ra, 0, []step{
			{0, Bad, "p", []AlertKind{AlertProblem}, "p", none},
			{iv, Good, "g1", nil, "", iv},
			{3 * iv, Good, "g2", nil, "", iv},
			{iv + ra, Good, "g3", []AlertKind{AlertResolved}, "g3", none},
		}, 0},
		{"completing reading without text uses last text", ra, 0, []step{
			{0, Bad, "p", []AlertKind{AlertProblem}, "p", none},
			{iv, Good, "g1", nil, "", iv},
			{2 * iv, Good, "", nil, "", iv},
			{iv + ra, Good, "", []AlertKind{AlertResolved}, "g1", none},
		}, 0},
		{"just short of delay does not resolve", ra, 0, []step{
			{0, Bad, "p", []AlertKind{AlertProblem}, "p", none},
			{iv, Good, "g", nil, "", iv},
			{iv + ra - time.Second, Good, "g", nil, "", iv},
		}, 1},
		{"bad while waiting clears GoodSince, no alert", ra, 0, []step{
			{0, Bad, "p", []AlertKind{AlertProblem}, "p", none},
			{iv, Good, "g", nil, "", iv},
			{2 * iv, Bad, "p2", nil, "", none},
			{3 * iv, Good, "g", nil, "", 3 * iv},
			{3*iv + ra, Good, "g", []AlertKind{AlertResolved}, "g", none},
		}, 0},
		{"toggling yields one problem and no resolved", ra, 0, []step{
			{0, Bad, "p", []AlertKind{AlertProblem}, "p", none},
			{iv, Good, "g", nil, "", iv},
			{2 * iv, Bad, "p", nil, "", none},
			{3 * iv, Good, "g", nil, "", 3 * iv},
			{4 * iv, Bad, "p", nil, "", none},
			{5 * iv, Good, "g", nil, "", 5 * iv},
			{6 * iv, Bad, "p", nil, "", none},
		}, 1},
		{"non-open streak then good is deleted", ra, time.Hour, []step{
			{0, Bad, "p", nil, "", none},
			{iv, Good, "g", nil, "", none},
		}, 0},
		{"unknown while waiting neither breaks nor resets the wait", ra, 0, []step{
			{0, Bad, "p", []AlertKind{AlertProblem}, "p", none},
			{iv, Good, "g1", nil, "", iv},
			{2 * iv, Unknown, "err", nil, "", iv},
			{iv + ra, Good, "g2", []AlertKind{AlertResolved}, "g2", none},
		}, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := NewEngine()
			timing := Timing{Interval: iv, Threshold: tc.th, ResolveAfter: tc.ra}
			for i, s := range tc.steps {
				checkResolveStep(t, e, i, timing, s.at, s.v, s.text, s.want, s.wantText, s.goodSince)
			}
			if n := len(e.Conditions()); n != tc.left {
				t.Fatalf("tracked %d want %d", n, tc.left)
			}
		})
	}
}

func checkResolveStep(
	t *testing.T, e *Engine, i int, timing Timing, at time.Duration, v Verdict, text string,
	want []AlertKind, wantText string, goodSince time.Duration,
) {
	t.Helper()
	t0 := start()
	got := e.Apply(t0.Add(at), "c", timing, rd(v, text))
	ks := kinds(got)
	if len(ks) != len(want) || (len(ks) == 1 && ks[0] != want[0]) {
		t.Fatalf("step %d: got %v want %v", i, ks, want)
	}
	if len(got) == 1 && got[0].Text != wantText {
		t.Fatalf("step %d: text %q want %q", i, got[0].Text, wantText)
	}
	c, ok := e.Condition(key)
	if !ok {
		return
	}
	wantSince := time.Time{}
	if goodSince >= 0 {
		wantSince = t0.Add(goodSince)
	}
	if !c.GoodSince.Equal(wantSince) {
		t.Fatalf("step %d: GoodSince %v want %v", i, c.GoodSince, wantSince)
	}
}
