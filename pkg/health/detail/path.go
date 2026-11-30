package detail

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// step is one path element: a member name, or an array index when isIndex.
type step struct {
	name    string
	index   int
	isIndex bool
}

// Path addresses one scalar inside a JSON document. The zero value is the
// whole document, like ".".
type Path struct {
	steps []step
}

// ParsePath parses the jq-like subset: "." (the whole document), ".name",
// `["any name"]`, "[N]" with a non-negative N, chained (`.a.b[0]["c d"]`).
func ParsePath(s string) (Path, error) {
	if s == "" {
		return Path{}, errors.New("empty path")
	}

	if s[0] != '.' && s[0] != '[' {
		return Path{}, fmt.Errorf("path %q must start with %q", s, ".")
	}

	var steps []step

	for i := 0; i < len(s); {
		st, next, err := parseStep(s, i)
		if err != nil {
			return Path{}, fmt.Errorf("path %q: %w", s, err)
		}

		if st != nil {
			steps = append(steps, *st)
		}

		i = next
	}

	return Path{steps: steps}, nil
}

// parseStep parses one element at s[i]. A bare "." or the dot before a
// bracket yields no step.
func parseStep(s string, i int) (*step, int, error) {
	switch s[i] {
	case '[':
		st, next, err := parseBracket(s, i+1)
		if err != nil {
			return nil, 0, err
		}

		return &st, next, nil
	case '.':
		return parseDotName(s, i+1)
	default:
		return nil, 0, fmt.Errorf("unexpected %q at offset %d", s[i], i)
	}
}

// parseDotName parses the name after a dot at s[i]. A dot at the end of a
// longer path is an empty name; a lone "." or a dot before a bracket yields
// no step.
func parseDotName(s string, i int) (*step, int, error) {
	if i == len(s) && i > 1 {
		return nil, 0, fmt.Errorf("empty name at offset %d", i)
	}

	if i == len(s) || s[i] == '[' {
		return nil, i, nil
	}

	j := i
	for j < len(s) && s[j] != '.' && s[j] != '[' && s[j] != ']' {
		j++
	}

	if j == i {
		return nil, 0, fmt.Errorf("empty name at offset %d", i)
	}

	return &step{name: s[i:j]}, j, nil
}

// parseBracket parses the inside of a bracket starting at s[i] (just past
// the "[") and returns the step and the offset after the closing "]".
func parseBracket(s string, i int) (step, int, error) {
	if i >= len(s) {
		return step{}, 0, errors.New("unterminated bracket")
	}

	if s[i] == '"' {
		return parseQuoted(s, i)
	}

	end := strings.IndexByte(s[i:], ']')
	if end < 0 {
		return step{}, 0, errors.New("unterminated bracket")
	}

	// ParseUint takes decimal digits only (no sign, no space); a leading zero
	// is accepted, as jq does.
	digits := s[i : i+end]

	n, err := strconv.ParseUint(digits, 10, 31)
	if err != nil {
		return step{}, 0, fmt.Errorf("index %q must be a non-negative integer", digits)
	}

	return step{index: int(n), isIndex: true}, i + end + 1, nil
}

// parseQuoted parses a JSON string literal starting at s[i] (the opening
// quote) followed by the closing "]".
func parseQuoted(s string, i int) (step, int, error) {
	j := i + 1
	for j < len(s) && s[j] != '"' {
		if s[j] == '\\' {
			j++
		}

		j++
	}

	if j >= len(s) || j+1 >= len(s) || s[j+1] != ']' {
		return step{}, 0, errors.New("unterminated bracket")
	}

	var name string
	if err := json.Unmarshal([]byte(s[i:j+1]), &name); err != nil {
		return step{}, 0, fmt.Errorf("bad quoted name: %w", err)
	}

	return step{name: name}, j + 2, nil
}

// Lookup decodes body as JSON and returns the scalar the path addresses: a
// string as is, a number by its literal text, a boolean as "true" or "false".
// Null, objects, arrays, a missing member or index, and invalid JSON are not
// found.
func (p Path) Lookup(body []byte) (string, bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()

	var doc any
	if err := dec.Decode(&doc); err != nil {
		return "", false
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", false // anything but the end of input after the document
	}

	cur := doc

	for _, st := range p.steps {
		next, ok := st.apply(cur)
		if !ok {
			return "", false
		}

		cur = next
	}

	return scalarText(cur)
}

// apply descends one level into v.
func (st step) apply(v any) (any, bool) {
	if st.isIndex {
		arr, ok := v.([]any)
		if !ok || st.index >= len(arr) {
			return nil, false
		}

		return arr[st.index], true
	}

	obj, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}

	m, ok := obj[st.name]

	return m, ok
}

// scalarText renders a decoded scalar; everything else is not found.
func scalarText(v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return v, true
	case json.Number:
		return v.String(), true
	case bool:
		return strconv.FormatBool(v), true
	default:
		return "", false
	}
}
