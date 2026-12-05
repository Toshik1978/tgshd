package recovery

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"
)

// MaxTextBytes caps Entry.Text, in UTF-8 bytes.
const MaxTextBytes = 256

// MaxAge is how long an open checker error may stay open before Prune drops it.
const MaxAge = 30 * 24 * time.Hour

// Scope says who owns an open checker error and so what recovers it.
type Scope string

const (
	// ScopeCheck is an error raised for a configured check; it recovers after
	// clean completed runs of that check.
	ScopeCheck Scope = "check"
	// ScopeStep is an error of one of the runner's own steps; it recovers on
	// the first tick that performs the step without failing.
	ScopeStep Scope = "step"
)

// Entry is one open checker error (kv health.checker.open).
type Entry struct {
	Scope Scope `json:"scope"`
	// Owner is the configured check name (ScopeCheck); empty for ScopeStep.
	Owner string `json:"owner,omitempty"`
	// Check is the label used in messages.
	Check string `json:"check"`
	// Since is when the error first went out.
	Since time.Time `json:"since"`
	// Text is the first reported text, capped at MaxTextBytes.
	Text string `json:"text"`
	// Telegram and Emailed record the channels the error went out on.
	Telegram bool `json:"telegram,omitempty"`
	Emailed  bool `json:"emailed,omitempty"`
	// Clean counts consecutive clean completed runs (ScopeCheck).
	Clean int `json:"clean,omitempty"`
	// CleanSince is the time of the first of those runs.
	CleanSince time.Time `json:"clean_since,omitzero"`
}

// Tracker is the set of open checker errors by key. The zero value is ready
// to use. It is not safe for concurrent use: the runner tick is its only
// caller.
type Tracker struct {
	open map[string]Entry
}

// Open records that a report for key went out. A key already open keeps its
// Since, Text and owner, gains the channels of e and loses its clean-run
// progress; a new key is stored as e with Text capped and no progress.
func (t *Tracker) Open(key string, e Entry) {
	if t.open == nil {
		t.open = make(map[string]Entry)
	}
	if cur, ok := t.open[key]; ok {
		cur.Telegram = cur.Telegram || e.Telegram
		cur.Emailed = cur.Emailed || e.Emailed
		cur.Clean, cur.CleanSince = 0, time.Time{}
		t.open[key] = cur

		return
	}
	e.Text = capText(e.Text)
	e.Clean, e.CleanSince = 0, time.Time{}
	t.open[key] = e
}

// Get returns the open entry for key.
func (t *Tracker) Get(key string) (Entry, bool) {
	e, ok := t.open[key]

	return e, ok
}

// Len is the number of open errors.
func (t *Tracker) Len() int {
	return len(t.open)
}

// Recovery is an open checker error that has just recovered and been removed.
type Recovery struct {
	Key   string
	Entry Entry
}

// cleanRunsNeeded is how many consecutive clean completed runs a check-scope
// error needs before it can recover.
const cleanRunsNeeded = 2

// Run records one completed run of the check owner. present holds the keys
// the run reported. An open check-scope key of owner that is present loses its
// clean-run progress; an absent one counts a clean run, and recovers (and is
// removed) once it has two and the first of them is resolveAfter or more
// back. Recoveries come back ordered by key. Other owners and step-scope
// entries are untouched.
func (t *Tracker) Run(owner string, present map[string]bool, now time.Time, resolveAfter time.Duration) []Recovery {
	var recovered []Recovery
	for key := range t.open {
		e := t.open[key]
		if e.Scope != ScopeCheck || e.Owner != owner {
			continue
		}
		if present[key] {
			e.Clean, e.CleanSince = 0, time.Time{}
			t.open[key] = e

			continue
		}
		e.Clean++
		if e.CleanSince.IsZero() {
			e.CleanSince = now
		}
		if e.Clean >= cleanRunsNeeded && now.Sub(e.CleanSince) >= resolveAfter {
			delete(t.open, key)
			recovered = append(recovered, Recovery{Key: key, Entry: e})

			continue
		}
		t.open[key] = e
	}
	slices.SortFunc(recovered, func(a, b Recovery) int {
		switch {
		case a.Key < b.Key:
			return -1
		case a.Key > b.Key:
			return 1
		}

		return 0
	})

	return recovered
}

// Step records that the runner performed the step behind key without failing.
// An open step-scope key recovers at once and is removed.
func (t *Tracker) Step(key string) (Recovery, bool) {
	e, ok := t.open[key]
	if !ok || e.Scope != ScopeStep {
		return Recovery{}, false
	}
	delete(t.open, key)

	return Recovery{Key: key, Entry: e}, true
}

// Prune drops check-scope entries whose owner is no longer configured and any
// entry whose Since is more than maxAge before now. It returns the dropped
// keys in order. Step entries are never dropped by owner.
func (t *Tracker) Prune(configured func(owner string) bool, now time.Time, maxAge time.Duration) []string {
	var dropped []string
	for key := range t.open {
		e := t.open[key]
		if (e.Scope == ScopeCheck && !configured(e.Owner)) || now.Sub(e.Since) > maxAge {
			delete(t.open, key)
			dropped = append(dropped, key)
		}
	}
	slices.Sort(dropped)

	return dropped
}

// Restore merges stored entries into memory. Memory wins per key, except that
// the channels of both are ORed and the older Since (with its Text) is kept, so
// a recovery names the error first reported; keys only in stored are added with
// Text capped.
func (t *Tracker) Restore(stored map[string]Entry) {
	if t.open == nil {
		t.open = make(map[string]Entry, len(stored))
	}
	for key := range stored {
		s := stored[key]
		cur, ok := t.open[key]
		if !ok {
			s.Text = capText(s.Text)
			t.open[key] = s

			continue
		}
		if !s.Since.IsZero() && s.Since.Before(cur.Since) {
			cur.Since, cur.Text = s.Since, capText(s.Text)
		}
		cur.Telegram = cur.Telegram || s.Telegram
		cur.Emailed = cur.Emailed || s.Emailed
		t.open[key] = cur
	}
}

// Encode renders the open set as the kv value.
func (t *Tracker) Encode() (string, error) {
	m := t.open
	if m == nil {
		m = map[string]Entry{}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("encode open checker errors: %w", err)
	}

	return string(b), nil
}

// Decode parses a kv value produced by Encode; empty means none.
func Decode(s string) (map[string]Entry, error) {
	m := map[string]Entry{}
	if s == "" {
		return m, nil
	}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, fmt.Errorf("decode open checker errors: %w", err)
	}
	if m == nil {
		m = map[string]Entry{}
	}

	return m, nil
}

// capText cuts s to at most MaxTextBytes without splitting a rune.
func capText(s string) string {
	if len(s) <= MaxTextBytes {
		return s
	}
	n := MaxTextBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}

	return s[:n]
}
