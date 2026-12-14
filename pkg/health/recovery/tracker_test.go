package recovery

import (
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func t0() time.Time { return time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC) }

func TestOpenNewEntry(t *testing.T) {
	var tr Tracker
	tr.Open(
		"k",
		Entry{
			Scope:      ScopeCheck,
			Owner:      "o",
			Check:      "c",
			Since:      t0(),
			Text:       "boom",
			Telegram:   true,
			Clean:      3,
			CleanSince: t0(),
		},
	)

	got, ok := tr.Get("k")
	if !ok || tr.Len() != 1 {
		t.Fatalf("Get ok=%v Len=%d", ok, tr.Len())
	}
	want := Entry{Scope: ScopeCheck, Owner: "o", Check: "c", Since: t0(), Text: "boom", Telegram: true}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if _, ok := tr.Get("missing"); ok {
		t.Error("Get of a missing key reported ok")
	}
}

func TestOpenMerge(t *testing.T) {
	var tr Tracker
	tr.Open("k", Entry{Scope: ScopeCheck, Owner: "o", Check: "c", Since: t0(), Text: "first", Telegram: true})
	tr.Run("o", nil, t0(), 0)
	tr.Open(
		"k",
		Entry{Scope: ScopeCheck, Owner: "o", Check: "c", Since: t0().Add(time.Hour), Text: "second", Emailed: true},
	)

	got, _ := tr.Get("k")
	if !got.Since.Equal(t0()) || got.Text != "first" {
		t.Errorf("Since/Text not kept: %+v", got)
	}
	if !got.Telegram || !got.Emailed {
		t.Errorf("channels not ORed: %+v", got)
	}
	if got.Clean != 0 || !got.CleanSince.IsZero() {
		t.Errorf("clean progress not reset: %+v", got)
	}
}

func TestOpenCapsText(t *testing.T) {
	tests := []struct {
		name string
		in   string
	}{
		{"short", "abc"},
		{"ascii long", strings.Repeat("a", 1000)},
		{"multibyte boundary", strings.Repeat("я", 300)},
		{"mixed", "x" + strings.Repeat("я", 300)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var tr Tracker
			tr.Open("k", Entry{Since: t0(), Text: tt.in})
			got, _ := tr.Get("k")
			if len(got.Text) > MaxTextBytes || !utf8.ValidString(got.Text) || !strings.HasPrefix(tt.in, got.Text) {
				t.Errorf("bad cap: len=%d valid=%v", len(got.Text), utf8.ValidString(got.Text))
			}
			if len(tt.in) <= MaxTextBytes && got.Text != tt.in {
				t.Error("short text changed")
			}
			if len(tt.in) > MaxTextBytes && len(got.Text) < MaxTextBytes-3 {
				t.Errorf("cut too much: %d", len(got.Text))
			}
		})
	}
}

func TestEncodeDecode(t *testing.T) {
	var tr Tracker
	if s, err := tr.Encode(); err != nil {
		t.Fatal(err)
	} else if m, err := Decode(s); err != nil || len(m) != 0 {
		t.Errorf("empty round trip: %v %v", m, err)
	}

	tr.Open("a", Entry{Scope: ScopeCheck, Owner: "o", Check: "c", Since: t0(), Text: "x", Telegram: true})
	tr.Open("b", Entry{Scope: ScopeStep, Check: "health", Since: t0(), Text: "y", Emailed: true})
	tr.Run("o", nil, t0(), time.Hour)
	s, err := tr.Encode()
	if err != nil {
		t.Fatal(err)
	}
	m, err := Decode(s)
	if err != nil || len(m) != 2 {
		t.Fatalf("Decode: %v %v", m, err)
	}
	for k, e := range m {
		if want, _ := tr.Get(k); e != want {
			t.Errorf("%s: got %+v want %+v", k, e, want)
		}
	}
	if strings.Contains(s, `"clean_since":"0001`) || strings.Contains(s, `"telegram":false`) {
		t.Errorf("zero values not omitted: %s", s)
	}

	if m, err := Decode(""); err != nil || len(m) != 0 {
		t.Errorf("Decode empty: %v %v", m, err)
	}
	if _, err := Decode("{nope"); err == nil {
		t.Error("Decode garbage: want error")
	}
}

func TestRestore(t *testing.T) {
	var tr Tracker
	tr.Open("both", Entry{Scope: ScopeCheck, Owner: "o", Since: t0().Add(-time.Hour), Text: "mem", Telegram: true})
	tr.Restore(map[string]Entry{
		"both": {
			Scope:      ScopeCheck,
			Owner:      "o",
			Since:      t0(),
			Text:       "stored",
			Emailed:    true,
			Clean:      1,
			CleanSince: t0(),
		},
		"stored": {Scope: ScopeStep, Since: t0(), Text: "s"},
	})

	if tr.Len() != 2 {
		t.Fatalf("Len = %d", tr.Len())
	}
	both, _ := tr.Get("both")
	if !both.Since.Equal(t0().Add(-time.Hour)) || both.Text != "mem" || both.Clean != 0 {
		t.Errorf("memory did not win: %+v", both)
	}
	if !both.Telegram || !both.Emailed {
		t.Errorf("channels not ORed: %+v", both)
	}
	if s, ok := tr.Get("stored"); !ok || s.Text != "s" {
		t.Errorf("stored-only entry missing: %+v", s)
	}
}

// A late Load merges an older stored entry into a newer in-memory one: the
// recovery names the error first reported.
func TestRestoreKeepsTheOlderSinceAndText(t *testing.T) {
	var tr Tracker
	tr.Open("k", Entry{Scope: ScopeCheck, Owner: "o", Since: t0().Add(time.Hour), Text: "later"})
	tr.Restore(map[string]Entry{"k": {Scope: ScopeCheck, Owner: "o", Since: t0(), Text: "first"}})

	got, _ := tr.Get("k")
	if !got.Since.Equal(t0()) || got.Text != "first" {
		t.Errorf("got since %v text %q, want the stored first report", got.Since, got.Text)
	}
}

func openCheck(tr *Tracker, key, owner string) {
	tr.Open(key, Entry{Scope: ScopeCheck, Owner: owner, Check: owner, Since: t0(), Text: "x", Telegram: true})
}

func recoveredKeys(rs []Recovery) []string {
	keys := make([]string, 0, len(rs))
	for i := range rs {
		keys = append(keys, rs[i].Key)
	}

	return keys
}

func TestRun(t *testing.T) {
	type run struct {
		after   time.Duration // run time, after t0
		present []string
		want    []string // recovered keys
	}
	tests := []struct {
		name         string
		resolveAfter time.Duration
		runs         []run
		open         int // open keys left after the runs
	}{
		{
			name: "flapping key never recovers",
			runs: []run{
				{0, nil, nil},
				{time.Minute, []string{"a", "b"}, nil},
				{2 * time.Minute, nil, nil},
				{3 * time.Minute, []string{"a", "b"}, nil},
				{4 * time.Minute, nil, nil},
			},
			open: 2,
		},
		{
			name: "two clean runs recover",
			runs: []run{
				{0, nil, nil},
				{time.Minute, nil, []string{"a", "b"}},
			},
			open: 0,
		},
		{
			name: "two keys one present",
			runs: []run{
				{0, []string{"b"}, nil},
				{time.Minute, []string{"b"}, []string{"a"}},
				{2 * time.Minute, []string{"b"}, nil},
				{3 * time.Minute, nil, nil},
				{4 * time.Minute, nil, []string{"b"}},
			},
			open: 0,
		},
		{
			name:         "resolve_after longer than two runs",
			resolveAfter: 10 * time.Minute,
			runs: []run{
				{0, nil, nil},
				{time.Minute, nil, nil},
				{2 * time.Minute, nil, nil},
				{9 * time.Minute, nil, nil},
				{10 * time.Minute, nil, []string{"a", "b"}},
			},
			open: 0,
		},
		{
			name:         "reappearing key restarts the window",
			resolveAfter: 5 * time.Minute,
			runs: []run{
				{0, nil, nil},
				{4 * time.Minute, []string{"a", "b"}, nil},
				{5 * time.Minute, nil, nil},
				{9 * time.Minute, nil, nil},
				{10 * time.Minute, nil, []string{"a", "b"}},
			},
			open: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var tr Tracker
			openCheck(&tr, "a", "o")
			openCheck(&tr, "b", "o")
			for i, r := range tt.runs {
				present := map[string]bool{}
				for _, k := range r.present {
					present[k] = true
				}
				got := recoveredKeys(tr.Run("o", present, t0().Add(r.after), tt.resolveAfter))
				if !slices.Equal(got, r.want) {
					t.Fatalf("run %d: recovered %v, want %v", i, got, r.want)
				}
			}
			if tr.Len() != tt.open {
				t.Errorf("Len = %d, want %d", tr.Len(), tt.open)
			}
		})
	}
}

func TestRunRecoveryCarriesEntry(t *testing.T) {
	var tr Tracker
	openCheck(&tr, "a", "o")
	tr.Run("o", nil, t0(), 0)
	got := tr.Run("o", nil, t0().Add(time.Minute), 0)
	if len(got) != 1 || got[0].Key != "a" || got[0].Entry.Owner != "o" || got[0].Entry.Text != "x" ||
		!got[0].Entry.Telegram {
		t.Fatalf("recovery = %+v", got)
	}
	if _, ok := tr.Get("a"); ok {
		t.Error("recovered key still open")
	}
}

func TestRunOwnerMismatchAndScope(t *testing.T) {
	var tr Tracker
	openCheck(&tr, "a", "o")
	tr.Open("s", Entry{Scope: ScopeStep, Check: "health", Since: t0(), Text: "y"})
	for i := range 3 {
		if got := tr.Run("other", nil, t0().Add(time.Duration(i)*time.Minute), 0); len(got) != 0 {
			t.Fatalf("recovered %v for another owner", got)
		}
	}
	for i := range 3 {
		got := tr.Run("o", nil, t0().Add(time.Duration(i)*time.Minute), 0)
		if k := recoveredKeys(got); slices.Contains(k, "s") {
			t.Fatalf("step key recovered by Run: %v", k)
		}
	}
	if e, ok := tr.Get("s"); !ok || e.Clean != 0 {
		t.Errorf("step entry touched: %+v %v", e, ok)
	}
	if _, ok := tr.Get("a"); ok {
		t.Error("check key should have recovered for its own owner")
	}
}

func TestRunOnEmptyTracker(t *testing.T) {
	var tr Tracker
	if got := tr.Run("o", nil, t0(), 0); len(got) != 0 {
		t.Errorf("got %v", got)
	}
}

func TestStep(t *testing.T) {
	var tr Tracker
	tr.Open("s", Entry{Scope: ScopeStep, Check: "health", Since: t0(), Text: "y", Emailed: true})
	openCheck(&tr, "a", "o")

	if _, ok := tr.Step("unknown"); ok {
		t.Error("unknown key recovered")
	}
	if _, ok := tr.Step("a"); ok {
		t.Error("check-scope key recovered by Step")
	}
	got, ok := tr.Step("s")
	if !ok || got.Key != "s" || got.Entry.Check != "health" || !got.Entry.Emailed {
		t.Fatalf("Step = %+v %v", got, ok)
	}
	if _, ok := tr.Get("s"); ok {
		t.Error("step key still open")
	}
	if _, ok := tr.Step("s"); ok {
		t.Error("step key recovered twice")
	}
	if _, ok := tr.Get("a"); !ok {
		t.Error("check key removed by Step")
	}
}

func TestPrune(t *testing.T) {
	now := t0().Add(40 * 24 * time.Hour)
	var tr Tracker
	tr.Open("keep", Entry{Scope: ScopeCheck, Owner: "a", Since: now.Add(-time.Hour), Text: "x"})
	tr.Open("gone-owner", Entry{Scope: ScopeCheck, Owner: "b", Since: now.Add(-time.Hour), Text: "x"})
	tr.Open("old-check", Entry{Scope: ScopeCheck, Owner: "a", Since: now.Add(-MaxAge - time.Second), Text: "x"})
	tr.Open("old-step", Entry{Scope: ScopeStep, Since: now.Add(-MaxAge - time.Second), Text: "x"})
	tr.Open("edge", Entry{Scope: ScopeCheck, Owner: "a", Since: now.Add(-MaxAge), Text: "x"})
	tr.Open("step", Entry{Scope: ScopeStep, Since: now.Add(-time.Hour), Text: "x"})

	got := tr.Prune(func(o string) bool { return o == "a" }, now, MaxAge)

	want := []string{"gone-owner", "old-check", "old-step"}
	if !slices.Equal(got, want) {
		t.Fatalf("dropped = %v, want %v", got, want)
	}
	for _, k := range []string{"keep", "edge", "step"} {
		if _, ok := tr.Get(k); !ok {
			t.Errorf("%s was dropped", k)
		}
	}
	if tr.Len() != 3 {
		t.Errorf("Len = %d, want 3", tr.Len())
	}
}

func TestPruneEmpty(t *testing.T) {
	var tr Tracker
	if got := tr.Prune(func(string) bool { return true }, t0(), MaxAge); len(got) != 0 {
		t.Errorf("dropped = %v", got)
	}
}

func TestMaxAge(t *testing.T) {
	if MaxAge != 30*24*time.Hour {
		t.Errorf("MaxAge = %v", MaxAge)
	}
}

func TestRestoreCapsStoredText(t *testing.T) {
	var tr Tracker
	tr.Restore(map[string]Entry{"k": {Scope: ScopeStep, Since: t0(), Text: strings.Repeat("é", 200)}})
	e, _ := tr.Get("k")
	if len(e.Text) > MaxTextBytes || !utf8.ValidString(e.Text) {
		t.Errorf("stored text not capped: %d bytes", len(e.Text))
	}
}
