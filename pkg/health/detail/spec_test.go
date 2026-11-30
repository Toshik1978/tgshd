package detail

import (
	"math"
	"strings"
	"testing"
)

func TestSpecEvaluate(t *testing.T) {
	t.Parallel()

	secret := "s3cr3t-token"
	masker := NewMasker([]string{secret})

	tests := []struct {
		name  string
		cfg   Config
		m     *Masker
		input string
		want  Outcome
	}{
		{
			name:  "path number with format",
			cfg:   Config{Path: ".temp", Format: "temp {} C"},
			input: `{"temp": 21.5}`,
			want: Outcome{
				Detail:  "temp 21.5 C",
				found:   true,
				numeric: true,
				verdict: verdictNoLimits,
			},
		},
		{
			name:  "path decimals round numeric",
			cfg:   Config{Path: ".v", Decimals: new(1)},
			input: `{"v": 3.14159}`,
			want:  Outcome{Detail: "3.1", found: true, numeric: true, verdict: verdictNoLimits},
		},
		{
			name:  "decimals leave text alone",
			cfg:   Config{Path: ".v", Decimals: new(1)},
			input: `{"v": "ok"}`,
			want:  Outcome{Detail: "ok", found: true, verdict: verdictNoLimits},
		},
		{
			name:  "missing path",
			cfg:   Config{Path: ".nope"},
			input: `{"v": 1}`,
			want:  Outcome{verdict: verdictNoLimits},
		},
		{
			name:  "non scalar",
			cfg:   Config{Path: ".v"},
			input: `{"v": {"a": 1}}`,
			want:  Outcome{verdict: verdictNoLimits},
		},
		{
			name:  "capture first group and groups in format",
			cfg:   Config{Capture: `(\d+)/(\d+) used`, Format: "{1} of {2}"},
			input: "disk 7/20 used",
			want:  Outcome{Detail: "7 of 20", found: true, numeric: true, verdict: verdictNoLimits},
		},
		{
			name:  "capture without format is the value",
			cfg:   Config{Capture: `load: ([\d.]+)`, Decimals: new(0)},
			input: "load: 2.6\n",
			want:  Outcome{Detail: "3", found: true, numeric: true, verdict: verdictNoLimits},
		},
		{
			name:  "capture no match",
			cfg:   Config{Capture: `x=(\d+)`},
			input: "nothing",
			want:  Outcome{verdict: verdictNoLimits},
		},
		{
			name:  "secret masked",
			cfg:   Config{Path: ".msg", Format: "got {}"},
			m:     masker,
			input: `{"msg": "token ` + secret + ` leaked"}`,
			want: Outcome{
				Detail:  "got token *** leaked",
				found:   true,
				verdict: verdictNoLimits,
			},
		},
		{
			name:  "secret in a capture group placeholder masked",
			cfg:   Config{Capture: `(\d+) user=(\S+)`, Format: "{1} for {2}"},
			m:     masker,
			input: "7 user=" + secret,
			want:  Outcome{Detail: "7 for ***", found: true, numeric: true, verdict: verdictNoLimits},
		},
		{
			name:  "nil masker still sanitises and caps",
			cfg:   Config{Path: ".msg"},
			input: `{"msg": "a\nb ` + strings.Repeat("x", 200) + `"}`,
			want: Outcome{
				Detail:  "a b " + strings.Repeat("x", 95) + "…",
				found:   true,
				verdict: verdictNoLimits,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s, err := New(tt.cfg, tt.m)
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			if got := s.Evaluate([]byte(tt.input)); got != tt.want {
				t.Errorf("Evaluate = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestNewErrors(t *testing.T) {
	t.Parallel()

	f := func(v float64) *float64 { return &v }

	tests := []struct {
		name string
		cfg  Config
		// key is the config key the error must name.
		key string
	}{
		{"neither path nor capture", Config{}, "exactly one of path or capture"},
		{"both path and capture", Config{Path: ".a", Capture: "(a)"}, "exactly one of path or capture"},
		{"bad path", Config{Path: "a"}, "value.path"},
		{"bad regexp", Config{Capture: "(["}, "value.capture"},
		{"capture without group", Config{Capture: "abc"}, "value.capture"},
		{"format group exceeds", Config{Capture: "(a)", Format: "{2}"}, "value.format"},
		{"format group with path", Config{Path: ".a", Format: "{1}"}, "value.format"},
		{"negative decimals", Config{Path: ".a", Decimals: new(-1)}, "value.decimals"},
		{"decimals above six", Config{Path: ".a", Decimals: new(7)}, "value.decimals"},
		{"above nan", Config{Path: ".a", Above: f(math.NaN())}, "value.above"},
		{"below inf", Config{Path: ".a", Below: f(math.Inf(-1))}, "value.below"},
		{"below not under above", Config{Path: ".a", Above: f(5), Below: f(5)}, "value.below"},
		{"bad non_numeric", Config{Path: ".a", Above: f(1), NonNumeric: "bogus"}, "value.non_numeric"},
		{"non_numeric without a limit", Config{Path: ".a", NonNumeric: NonNumericProblem}, "value.non_numeric"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := New(tt.cfg, nil)
			if err == nil || !strings.Contains(err.Error(), tt.key) {
				t.Errorf("New error = %v, want one naming %q", err, tt.key)
			}
		})
	}
}

func TestNewAcceptsTheBounds(t *testing.T) {
	t.Parallel()

	f := func(v float64) *float64 { return &v }

	for name, c := range map[string]Config{
		"decimals six":             {Path: ".a", Decimals: new(6)},
		"decimals zero":            {Path: ".a", Decimals: new(0)},
		"below under above":        {Path: ".a", Above: f(5), Below: f(4.9)},
		"non_numeric unset":        {Path: ".a"},
		"non_numeric with a limit": {Path: ".a", Below: f(1), NonNumeric: NonNumericUnreadable},
	} {
		if _, err := New(c, nil); err != nil {
			t.Errorf("%s: New: %v", name, err)
		}
	}
}

func TestSpecEvaluateLimits(t *testing.T) {
	t.Parallel()

	secret := "s3cr3t-token"
	masker := NewMasker([]string{secret})

	f := func(v float64) *float64 { return &v }

	tests := []struct {
		name  string
		cfg   Config
		m     *Masker
		input string
		want  Outcome
	}{
		{
			name:  "equal to above limit is good",
			cfg:   Config{Path: ".v", Above: f(75)},
			input: `{"v": 75}`,
			want:  Outcome{Detail: "75", found: true, numeric: true, verdict: verdictInRange},
		},
		{
			name:  "equal to below limit is good",
			cfg:   Config{Path: ".v", Below: f(10)},
			input: `{"v": 10}`,
			want:  Outcome{Detail: "10", found: true, numeric: true, verdict: verdictInRange},
		},
		{
			name:  "above breach",
			cfg:   Config{Path: ".v", Above: f(75)},
			input: `{"v": 80}`,
			want: Outcome{
				Detail: "80", found: true, numeric: true, verdict: verdictAbove, limitText: "above 75",
				Action: Bad, Reason: "80 (above 75)",
			},
		},
		{
			name:  "below breach with fractional limit",
			cfg:   Config{Path: ".v", Below: f(0.5)},
			input: `{"v": 0.25}`,
			want: Outcome{
				Detail: "0.25", found: true, numeric: true, verdict: verdictBelow, limitText: "below 0.5",
				Action: Bad, Reason: "0.25 (below 0.5)",
			},
		},
		{
			name:  "both limits in range",
			cfg:   Config{Path: ".v", Above: f(75), Below: f(10)},
			input: `{"v": 40}`,
			want:  Outcome{Detail: "40", found: true, numeric: true, verdict: verdictInRange},
		},
		{
			name:  "both limits below breach",
			cfg:   Config{Path: ".v", Above: f(75), Below: f(10)},
			input: `{"v": 3}`,
			want: Outcome{
				Detail: "3", found: true, numeric: true, verdict: verdictBelow, limitText: "below 10",
				Action: Bad, Reason: "3 (below 10)",
			},
		},
		{
			name:  "both limits above breach",
			cfg:   Config{Path: ".v", Above: f(75), Below: f(10)},
			input: `{"v": 99}`,
			want: Outcome{
				Detail: "99", found: true, numeric: true, verdict: verdictAbove, limitText: "above 75",
				Action: Bad, Reason: "99 (above 75)",
			},
		},
		{
			name:  "non numeric text",
			cfg:   Config{Path: ".v", Above: f(75)},
			input: `{"v": "ok"}`,
			want: Outcome{
				Detail: "ok", found: true, verdict: verdictNonNumeric,
				Action: Ignore, Reason: `value "ok" is not a number`,
			},
		},
		{
			name:  "missing path is non numeric",
			cfg:   Config{Path: ".nope", Above: f(75)},
			input: `{"v": 1}`,
			want:  Outcome{verdict: verdictNonNumeric, Action: Ignore, Reason: "value not found"},
		},
		{
			name:  "pattern miss is non numeric",
			cfg:   Config{Capture: `x=(\d+)`, Below: f(5)},
			input: "nothing",
			want:  Outcome{verdict: verdictNonNumeric, Action: Ignore, Reason: "value not found"},
		},
		{
			name:  "decimals affect display not comparison",
			cfg:   Config{Path: ".v", Decimals: new(0), Above: f(75)},
			input: `{"v": 75.04}`,
			want: Outcome{
				Detail: "75", found: true, numeric: true, verdict: verdictAbove, limitText: "above 75",
				Action: Bad, Reason: "75 (above 75)",
			},
		},
		{
			name:  "secret masked in raw",
			cfg:   Config{Path: ".v", Above: f(1)},
			m:     masker,
			input: `{"v": "bad ` + secret + `"}`,
			want: Outcome{
				Detail: "bad ***", found: true, verdict: verdictNonNumeric,
				Action: Ignore, Reason: `value "bad ***" is not a number`,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s, err := New(tt.cfg, tt.m)
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			if got := s.Evaluate([]byte(tt.input)); got != tt.want {
				t.Errorf("Evaluate = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestSpecMasksSecretSplitByWhitespace: the reviewer's probe through a
// whole Spec: a secret with spaces that the output splits with a newline and
// a tab never reaches the detail or the reason in clear.
func TestSpecMasksSecretSplitByWhitespace(t *testing.T) {
	t.Parallel()

	m := NewMasker([]string{"abcd efgh ijkl"})

	s, err := New(Config{Capture: `(?s)pw=(.+)`, Above: new(1.0), NonNumeric: NonNumericProblem}, m)
	if err != nil {
		t.Fatal(err)
	}

	got := s.Evaluate([]byte("pw=abcd\nefgh\tijkl"))
	if got.Detail != "***" || got.Reason != `value "***" is not a number` {
		t.Errorf("Evaluate = %q / %q, want the secret masked", got.Detail, got.Reason)
	}
}

func TestSpecDecimalsDoNotDefeatMasking(t *testing.T) {
	t.Parallel()

	phone := "+79991234567"
	for name, m := range map[string]*Masker{"masker": NewMasker([]string{phone}), "nil masker": nil} {
		s, err := New(Config{Capture: `phone=(\S+)`, Decimals: new(1)}, m)
		if err != nil {
			t.Fatal(err)
		}

		got := s.Evaluate([]byte("phone=" + phone)).Detail
		want := "***"

		if m == nil {
			want = "79991234567.0"
		}

		if got != want {
			t.Errorf("%s: Detail = %q, want %q", name, got, want)
		}
	}
}
