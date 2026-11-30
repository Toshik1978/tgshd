package detail

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
)

// Config is the detail-owned form of a health-config value block. Exactly
// one of Path and Capture is set; an empty NonNumeric means ignore.
type Config struct {
	Path       string
	Capture    string
	Format     string
	Decimals   *int
	Above      *float64
	Below      *float64
	NonNumeric NonNumericPolicy
}

// Outcome is the result of evaluating a Spec against one probe answer.
type Outcome struct {
	// Detail is the rendered, masked, sanitised text; empty when nothing was
	// extracted. A good reading shows it.
	Detail string
	// Action is what the check should do, the non_numeric policy applied.
	Action Action
	// Reason explains any Action but Good, without the check's prefix:
	// "<detail> (<limit>)" for a breach, `value "<raw>" is not a number` or
	// "value not found" otherwise. The raw value in it is masked and
	// sanitised. It is empty for Good.
	Reason string

	// found reports that a value was extracted.
	found bool
	// numeric reports that the extracted value parsed as a finite number.
	numeric bool
	// verdict compares the value with the limits.
	verdict verdict
	// limitText names the breached limit, for example "above 75".
	limitText string
}

// Spec is a compiled value block: it extracts, renders and masks one value.
type Spec struct {
	path     Path
	re       *regexp.Regexp
	format   Format
	decimals *int
	above    *float64
	below    *float64
	masker   *Masker
	// nonNumeric is the non_numeric policy, never empty.
	nonNumeric NonNumericPolicy
}

// maxDecimals is the most decimals a value may be rounded to.
const maxDecimals = 6

// New checks and compiles c; it owns every rule of a value block, and its
// errors name the health-config key (value.path, value.decimals, …). A nil
// masker masks nothing but output is still sanitised.
func New(c Config, m *Masker) (*Spec, error) {
	s := &Spec{decimals: c.Decimals, above: c.Above, below: c.Below, masker: m, nonNumeric: c.NonNumeric}

	if (c.Path == "") == (c.Capture == "") {
		return nil, errors.New("value needs exactly one of path or capture")
	}

	groups, err := s.compileSource(c)
	if err != nil {
		return nil, err
	}

	f, err := ParseFormat(c.Format, groups)
	if err != nil {
		return nil, fmt.Errorf("value.format: %w", err)
	}

	s.format = f

	if err := c.checkLimits(); err != nil {
		return nil, err
	}

	if s.nonNumeric == "" {
		s.nonNumeric = NonNumericIgnore
	}

	return s, nil
}

// checkLimits checks decimals, the limits and non_numeric: decimals within
// 0-6, finite limits with below under above, and a known non_numeric policy
// only when a limit is set.
func (c Config) checkLimits() error {
	if c.Decimals != nil && (*c.Decimals < 0 || *c.Decimals > maxDecimals) {
		return fmt.Errorf("value.decimals %d must be within 0-%d", *c.Decimals, maxDecimals)
	}

	if err := checkFinite("value.above", c.Above); err != nil {
		return err
	}

	if err := checkFinite("value.below", c.Below); err != nil {
		return err
	}

	if c.Above != nil && c.Below != nil && *c.Below >= *c.Above {
		return fmt.Errorf("value.below %v must be less than value.above %v", *c.Below, *c.Above)
	}

	return c.checkNonNumeric()
}

// checkFinite rejects a NaN or infinite limit; an absent one passes.
func checkFinite(key string, v *float64) error {
	if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0)) {
		return fmt.Errorf("%s %v must be a finite number", key, *v)
	}

	return nil
}

// checkNonNumeric accepts an empty policy, or a known one when a limit is set.
func (c Config) checkNonNumeric() error {
	switch c.NonNumeric {
	case "":
		return nil
	case NonNumericIgnore, NonNumericProblem, NonNumericUnreadable:
		if c.Above == nil && c.Below == nil {
			return errors.New("value.non_numeric is only valid with value.above or value.below")
		}

		return nil
	}

	return fmt.Errorf("value.non_numeric %q must be one of ignore, problem, unreadable", c.NonNumeric)
}

// Evaluate extracts the value from input, renders it and judges it against
// the limits. With no limits the verdict is verdictNoLimits; with limits a missing
// or non-numeric value is verdictNonNumeric. Comparisons use the unrounded value. The
// Action and Reason apply the non_numeric policy to the verdict.
func (s *Spec) Evaluate(input []byte) Outcome {
	value, groups, ok := s.extract(input)
	if !ok {
		return s.decide(Outcome{verdict: s.missingVerdict()}, "")
	}

	out := Outcome{found: true}
	raw := s.masker.Sanitize(value)

	num, numeric := number(value)
	if numeric {
		out.numeric = true

		if s.decimals != nil && s.masker.Mask(value) == value {
			value = round(value, *s.decimals)
		}
	}

	out.Detail = s.masker.Sanitize(s.format.Render(value, groups))
	out.verdict, out.limitText = s.judge(num, numeric)

	return s.decide(out, raw)
}

// decide sets the Action and Reason of out from its verdict; raw is the
// masked, sanitised value text.
func (s *Spec) decide(out Outcome, raw string) Outcome {
	switch out.verdict {
	case verdictAbove, verdictBelow:
		out.Action, out.Reason = Bad, fmt.Sprintf("%s (%s)", out.Detail, out.limitText)
	case verdictNonNumeric:
		out.Action, out.Reason = s.nonNumeric.action(), "value not found"
		if out.found {
			out.Reason = fmt.Sprintf("value %q is not a number", raw)
		}
	case verdictNoLimits, verdictInRange:
		out.Action = Good
	}

	return out
}

// hasLimits reports whether any limit is configured.
func (s *Spec) hasLimits() bool {
	return s.above != nil || s.below != nil
}

// missingVerdict is the verdict when no value could be extracted.
func (s *Spec) missingVerdict() verdict {
	if s.hasLimits() {
		return verdictNonNumeric
	}

	return verdictNoLimits
}

// judge compares a value with the limits; equal to a limit is good.
func (s *Spec) judge(v float64, numeric bool) (verdict, string) {
	switch {
	case !s.hasLimits():
		return verdictNoLimits, ""
	case !numeric:
		return verdictNonNumeric, ""
	case s.above != nil && v > *s.above:
		return verdictAbove, "above " + strconv.FormatFloat(*s.above, 'f', -1, 64)
	case s.below != nil && v < *s.below:
		return verdictBelow, "below " + strconv.FormatFloat(*s.below, 'f', -1, 64)
	}

	return verdictInRange, ""
}

// extract returns the value and, for a capture, all its groups.
func (s *Spec) extract(input []byte) (string, []string, bool) {
	if s.re == nil {
		v, ok := s.path.Lookup(input)

		return v, nil, ok
	}

	m := s.re.FindSubmatch(input)
	if m == nil {
		return "", nil, false
	}

	groups := make([]string, 0, len(m)-1)
	for _, g := range m[1:] {
		groups = append(groups, string(g))
	}

	return groups[0], groups, true
}

// compileSource parses the path or compiles the capture and returns the
// number of capture groups a format may use.
func (s *Spec) compileSource(c Config) (int, error) {
	if c.Path != "" {
		p, err := ParsePath(c.Path)
		if err != nil {
			return 0, fmt.Errorf("value.path: %w", err)
		}

		s.path = p

		return 0, nil
	}

	re, err := regexp.Compile(c.Capture)
	if err != nil {
		return 0, fmt.Errorf("value.capture is not a valid regular expression: %w", err)
	}

	if re.NumSubexp() < 1 {
		return 0, errors.New("value.capture needs at least one capture group")
	}

	s.re = re

	return min(re.NumSubexp(), maxGroupIndex), nil
}
