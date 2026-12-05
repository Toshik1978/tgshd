// Package recovery tracks checker errors that went out and have not recovered
// yet, so a later "CHECKER OK" can follow the report. It is pure: it decides
// from the observations it is given and performs no I/O. The runner owns one
// Tracker and persists its Encode form in kv.
package recovery
