package detail

import (
	"math"
	"testing"
)

func TestParseFormat_Render(t *testing.T) {
	tests := []struct {
		name   string
		format string
		groups int
		value  string
		caps   []string
		want   string
	}{
		{"empty is value", "", 0, "42", nil, "42"},
		{"value", "{}", 0, "42", nil, "42"},
		{"value with text", "{} °C", 0, "42", nil, "42 °C"},
		{"value twice", "{} and {}", 0, "7", nil, "7 and 7"},
		{"group", "{1}", 1, "ignored", []string{"abc"}, "abc"},
		{"groups reordered", "{2}-{1}", 2, "v", []string{"a", "b"}, "b-a"},
		{"value and group", "{} ({1})", 1, "full", []string{"part"}, "full (part)"},
		{"literal braces", "{{{}}}", 0, "5", nil, "{5}"},
		{"literal only around placeholder", "{{x}} {}", 0, "5", nil, "{x} 5"},
		{"group missing renders empty", "[{2}]", 2, "v", []string{"a"}, "[]"},
		{"value substituted verbatim", "{}", 0, "{1}", nil, "{1}"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, err := ParseFormat(tc.format, tc.groups)
			if err != nil {
				t.Fatalf("ParseFormat(%q, %d): %v", tc.format, tc.groups, err)
			}

			if got := f.Render(tc.value, tc.caps); got != tc.want {
				t.Errorf("Render = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseFormat_Errors(t *testing.T) {
	tests := []struct {
		name   string
		format string
		groups int
	}{
		{"no placeholder", "just text", 0},
		{"only literal braces", "{{}}", 0},
		{"unknown name", "{x}", 0},
		{"zero index", "{0}", 3},
		{"two digits", "{10}", 9},
		{"index above groups", "{2}", 1},
		{"group on path source", "{1}", 0},
		{"unclosed", "{} {", 0},
		{"unclosed name", "{1", 1},
		{"stray close", "} {}", 0},
		{"spaced", "{ }", 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseFormat(tc.format, tc.groups); err == nil {
				t.Errorf("ParseFormat(%q, %d) succeeded, want error", tc.format, tc.groups)
			}
		})
	}
}

func TestNumber(t *testing.T) {
	tests := []struct {
		in   string
		want float64
		ok   bool
	}{
		{"78.4321", 78.4321, true},
		{"  -3 ", -3, true},
		{"1e3", 1000, true},
		{"0", 0, true},
		{"", 0, false},
		{"unavailable", 0, false},
		{"NaN", 0, false},
		{"Inf", 0, false},
		{"-Infinity", 0, false},
		{"1e999", 0, false},
		{"78 °C", 0, false},
		{"1_1", 0, false},
		{"0x1p4", 0, false},
		{"0X10", 0, false},
		{"0b101", 0, false},
		{"+5", 5, true},
		{"-2.5e-3", -0.0025, true},
		{".5", 0.5, true},
		{"5.", 5, true},
		{"1E2", 100, true},
	}

	for _, tc := range tests {
		t.Run(tc.in, func(t *testing.T) {
			got, ok := number(tc.in)
			if ok != tc.ok || (ok && got != tc.want) || math.IsNaN(got) {
				t.Errorf("number(%q) = %v, %v; want %v, %v", tc.in, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestRound(t *testing.T) {
	tests := []struct {
		in       string
		decimals int
		want     string
	}{
		{"78.4321", 1, "78.4"},
		{"78.4321", 0, "78"},
		{"78", 2, "78.00"},
		{" 2.5 ", 1, "2.5"},
		{"unavailable", 1, "unavailable"},
		{"NaN", 1, "NaN"},
		{"", 2, ""},
		{"78 °C", 1, "78 °C"},
		{"-0.04", 1, "0.0"},
		{"-0", 0, "0"},
		{"-0.4", 0, "0"},
		{"-0.06", 1, "-0.1"},
	}

	for _, tc := range tests {
		t.Run(tc.in, func(t *testing.T) {
			if got := round(tc.in, tc.decimals); got != tc.want {
				t.Errorf("round(%q, %d) = %q, want %q", tc.in, tc.decimals, got, tc.want)
			}
		})
	}
}
