package detail

import "fmt"

// verdict is how an extracted value compares with the configured limits.
// It stays inside the package: checks act on Outcome.Action.
type verdict int

// The verdicts.
const (
	// verdictNoLimits means no limit is configured: the value judges nothing.
	verdictNoLimits verdict = iota
	// verdictInRange means the value is within the limits (equal to one
	// included).
	verdictInRange
	// verdictAbove means the value is greater than the above limit.
	verdictAbove
	// verdictBelow means the value is less than the below limit.
	verdictBelow
	// verdictNonNumeric means a limit is set but the value is missing or not
	// a number.
	verdictNonNumeric
)

// String names the verdict, for example "above".
func (v verdict) String() string {
	switch v {
	case verdictNoLimits:
		return "no limits"
	case verdictInRange:
		return "in range"
	case verdictAbove:
		return "above"
	case verdictBelow:
		return "below"
	case verdictNonNumeric:
		return "non-numeric"
	}

	return fmt.Sprintf("verdict(%d)", int(v))
}

// NonNumericPolicy selects what a missing or non-numeric value means when a
// limit is set (value.non_numeric). The empty policy means ignore.
type NonNumericPolicy string

// The non_numeric policies.
const (
	// NonNumericIgnore judges nothing: the condition is left as it is.
	NonNumericIgnore NonNumericPolicy = "ignore"
	// NonNumericProblem makes the condition Bad.
	NonNumericProblem NonNumericPolicy = "problem"
	// NonNumericUnreadable reports the value as unreadable.
	NonNumericUnreadable NonNumericPolicy = "unreadable"
)

// action is what a missing or non-numeric value asks of the check under p;
// the empty policy is ignore.
func (p NonNumericPolicy) action() Action {
	switch p {
	case NonNumericProblem:
		return Bad
	case NonNumericUnreadable:
		return Unreadable
	case "", NonNumericIgnore:
	}

	return Ignore
}

// Action is what the value asks the check to do with its condition. Each
// check maps it onto its own readings and keeps its own precedence (a failed
// exit or status stands whatever the value says).
type Action int

// The actions.
const (
	// Good means the value raises nothing: no limits, or within them. A good
	// reading may show Outcome.Detail.
	Good Action = iota
	// Bad means the value fails: a limit breach, or a missing or non-numeric
	// value under non_numeric: problem.
	Bad
	// Ignore means a missing or non-numeric value under non_numeric: ignore:
	// the value judges nothing and the condition is left untouched.
	Ignore
	// Unreadable means a missing or non-numeric value under non_numeric:
	// unreadable: the run cannot be judged.
	Unreadable
)

// String names the action, for example "bad".
func (a Action) String() string {
	switch a {
	case Good:
		return "good"
	case Bad:
		return "bad"
	case Ignore:
		return "ignore"
	case Unreadable:
		return "unreadable"
	}

	return fmt.Sprintf("Action(%d)", int(a))
}
