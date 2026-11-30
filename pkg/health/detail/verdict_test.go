package detail

import "testing"

// TestEvaluateAction covers every verdict under every non_numeric policy: the
// policy only changes the action of a missing or non-numeric value, and the
// reason never carries a check prefix.
func TestEvaluateAction(t *testing.T) {
	t.Parallel()

	f := func(v float64) *float64 { return &v }

	verdicts := []struct {
		name        string
		cfg         Config
		input       string
		verdict     verdict
		nonNumeric  bool
		fixedAction Action
		reason      string
	}{
		{
			name: "no limits", cfg: Config{Path: ".v"}, input: `{"v": 80}`,
			verdict: verdictNoLimits, fixedAction: Good,
		},
		{
			name: "no limits missing", cfg: Config{Path: ".v"}, input: `{}`,
			verdict: verdictNoLimits, fixedAction: Good,
		},
		{
			name: "no limits text", cfg: Config{Path: ".v"}, input: `{"v": "ok"}`,
			verdict: verdictNoLimits, fixedAction: Good,
		},
		{
			name: "in range", cfg: Config{Path: ".v", Above: f(75)}, input: `{"v": 40}`,
			verdict: verdictInRange, fixedAction: Good,
		},
		{
			name: "above", cfg: Config{Path: ".v", Format: "{} C", Above: f(75)}, input: `{"v": 80}`,
			verdict: verdictAbove, fixedAction: Bad, reason: "80 C (above 75)",
		},
		{
			name: "below", cfg: Config{Path: ".v", Below: f(0.5)}, input: `{"v": 0.25}`,
			verdict: verdictBelow, fixedAction: Bad, reason: "0.25 (below 0.5)",
		},
		{
			name: "non numeric", cfg: Config{Path: ".v", Above: f(75)}, input: `{"v": "n/a"}`,
			verdict: verdictNonNumeric, nonNumeric: true, reason: `value "n/a" is not a number`,
		},
		{
			name: "missing", cfg: Config{Path: ".v", Above: f(75)}, input: `{}`,
			verdict: verdictNonNumeric, nonNumeric: true, reason: "value not found",
		},
		{
			name: "capture miss", cfg: Config{Capture: `t=(\d+)`, Below: f(5)}, input: "nothing",
			verdict: verdictNonNumeric, nonNumeric: true, reason: "value not found",
		},
	}

	policies := []struct {
		policy NonNumericPolicy
		action Action
	}{
		{"", Ignore},
		{NonNumericIgnore, Ignore},
		{NonNumericProblem, Bad},
		{NonNumericUnreadable, Unreadable},
	}

	for _, v := range verdicts {
		for _, p := range policies {
			if v.cfg.Above == nil && v.cfg.Below == nil && p.policy != "" {
				continue // non_numeric needs a limit
			}

			t.Run(v.name+"/"+string(p.policy), func(t *testing.T) {
				t.Parallel()

				cfg := v.cfg
				cfg.NonNumeric = p.policy

				s, err := New(cfg, nil)
				if err != nil {
					t.Fatalf("New: %v", err)
				}

				want := v.fixedAction
				if v.nonNumeric {
					want = p.action
				}

				got := s.Evaluate([]byte(v.input))
				if got.verdict != v.verdict || got.Action != want || got.Reason != v.reason {
					t.Errorf("Evaluate = %v/%v/%q, want %v/%v/%q",
						got.verdict, got.Action, got.Reason, v.verdict, want, v.reason)
				}
			})
		}
	}
}

// TestEvaluateReasonMasked: the raw value in a non-numeric reason is masked
// and sanitised like the detail.
func TestEvaluateReasonMasked(t *testing.T) {
	t.Parallel()

	secret := "s3cr3t-token"

	s, err := New(Config{
		Path: ".v", Format: "got {}", Above: new(1.0), NonNumeric: NonNumericProblem,
	}, NewMasker([]string{secret}))
	if err != nil {
		t.Fatal(err)
	}

	got := s.Evaluate([]byte(`{"v": "bad\n` + secret + `"}`))
	if want := `value "bad ***" is not a number`; got.Action != Bad || got.Reason != want {
		t.Errorf("Evaluate = %v/%q, want bad/%q", got.Action, got.Reason, want)
	}
}

func TestZeroOutcomeIsGood(t *testing.T) {
	t.Parallel()

	if got := (Outcome{}).Action; got != Good {
		t.Errorf("zero Outcome.Action = %v, want good", got)
	}
}

func TestVerdictString(t *testing.T) {
	t.Parallel()

	tests := map[verdict]string{
		verdictNoLimits:   "no limits",
		verdictInRange:    "in range",
		verdictAbove:      "above",
		verdictBelow:      "below",
		verdictNonNumeric: "non-numeric",
		verdict(9):        "verdict(9)",
	}

	for v, want := range tests {
		if got := v.String(); got != want {
			t.Errorf("Verdict(%d).String() = %q, want %q", int(v), got, want)
		}
	}
}

func TestActionString(t *testing.T) {
	t.Parallel()

	tests := map[Action]string{
		Good:       "good",
		Bad:        "bad",
		Ignore:     "ignore",
		Unreadable: "unreadable",
		Action(9):  "Action(9)",
	}

	for a, want := range tests {
		if got := a.String(); got != want {
			t.Errorf("Action(%d).String() = %q, want %q", int(a), got, want)
		}
	}
}
