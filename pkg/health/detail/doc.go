// Package detail extracts, renders and masks the value a health check shows
// next to its verdict.
//
// It is pure: no I/O, no clock, and nothing beyond the standard library. In
// particular it does not import pkg/health/config; config imports it and
// validates a value block at load time with New, which owns every value rule.
//
// A JSON value is addressed by a small jq-like path: "." is the whole
// document, ".name" and ["any name"] select an object member, and [N] a
// non-negative array index, chained as in ".items[0].value".
//
// detail also owns the value's verdict policy: Spec.Evaluate compares the
// value with its limits, applies the non_numeric policy and returns the
// Action a check should take with the reason text, which the http and command
// checks only prefix and map onto their own readings.
package detail
