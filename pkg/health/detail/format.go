package detail

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// maxGroupIndex is the highest capture group a format can reference.
const maxGroupIndex = 9

// part is one piece of a format: literal text, the value (group 0) or a
// capture group (1..9).
type part struct {
	text  string
	group int
	value bool
}

// Format is a parsed detail template. The zero Format renders nothing.
type Format struct {
	parts []part
}

// ParseFormat parses a template where "{}" is the value, "{1}".."{9}" are
// capture groups, and "{{" and "}}" are literal braces. An empty template
// means "{}". It rejects a template without a placeholder, an unknown
// placeholder, and a group above groups (so any "{N}" when groups is 0).
func ParseFormat(s string, groups int) (Format, error) {
	if s == "" {
		s = "{}"
	}

	var (
		f   Format
		lit strings.Builder
	)

	for i := 0; i < len(s); i++ {
		c := s[i]
		if isEscape(s, i) {
			lit.WriteByte(c)

			i++

			continue
		}

		switch c {
		case '{':
			p, end, err := parseHole(s, i, groups)
			if err != nil {
				return Format{}, err
			}

			f.parts = append(addLiteral(f.parts, &lit), p)
			i = end
		case '}':
			return Format{}, fmt.Errorf("format %q: stray %q", s, "}")
		default:
			lit.WriteByte(c)
		}
	}

	f.parts = addLiteral(f.parts, &lit)

	if !hasPlaceholder(f.parts) {
		return Format{}, fmt.Errorf("format %q has no placeholder", s)
	}

	return f, nil
}

// isEscape reports whether s[i] starts a doubled brace.
func isEscape(s string, i int) bool {
	return (s[i] == '{' || s[i] == '}') && i+1 < len(s) && s[i+1] == s[i]
}

// hasPlaceholder reports whether any part is the value or a capture group.
func hasPlaceholder(parts []part) bool {
	return slices.ContainsFunc(parts, func(p part) bool { return p.value || p.group > 0 })
}

// addLiteral appends the pending literal text, if any, and clears it.
func addLiteral(parts []part, lit *strings.Builder) []part {
	if lit.Len() == 0 {
		return parts
	}

	parts = append(parts, part{text: lit.String()})
	lit.Reset()

	return parts
}

// parseHole parses the placeholder opening at s[i] and returns it with the
// index of its closing brace.
func parseHole(s string, i, groups int) (part, int, error) {
	end := strings.IndexByte(s[i:], '}')
	if end < 0 {
		return part{}, 0, fmt.Errorf("unclosed %q in format %q", "{", s)
	}

	p, err := parsePlaceholder(s[i+1:i+end], groups)
	if err != nil {
		return part{}, 0, fmt.Errorf("format %q: %w", s, err)
	}

	return p, i + end, nil
}

func parsePlaceholder(name string, groups int) (part, error) {
	if name == "" {
		return part{value: true}, nil
	}

	if len(name) != 1 || name[0] < '1' || name[0] > '0'+maxGroupIndex {
		return part{}, fmt.Errorf("unknown placeholder {%s}", name)
	}

	n := int(name[0] - '0')
	if n > groups {
		return part{}, fmt.Errorf("placeholder {%d} exceeds the %d capture group(s)", n, groups)
	}

	return part{group: n}, nil
}

// Render fills the template with value and the capture groups (groups[0] is
// group 1). A group that is absent renders as empty text.
func (f Format) Render(value string, groups []string) string {
	var b strings.Builder

	for _, p := range f.parts {
		switch {
		case p.value:
			b.WriteString(value)
		case p.group > 0:
			if p.group <= len(groups) {
				b.WriteString(groups[p.group-1])
			}
		default:
			b.WriteString(p.text)
		}
	}

	return b.String()
}

// number parses s as a finite decimal number after trimming surrounding
// space: an optional sign, digits with an optional fraction, and an optional
// exponent. Go literal forms that strconv.ParseFloat also takes (underscores,
// hex floats, "Inf", "NaN") are not numbers.
func number(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if !isDecimal(s) {
		return 0, false
	}

	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}

	return v, true
}

// isDecimal reports whether s uses only the characters of a decimal number;
// ParseFloat checks the grammar itself.
func isDecimal(s string) bool {
	return s != "" && strings.Trim(s, "0123456789+-.eE") == ""
}

// round formats a numeric s with the given number of decimals; any other
// text is returned unchanged. A value that rounds to zero is shown without a
// minus sign.
func round(s string, decimals int) string {
	v, ok := number(s)
	if !ok {
		return s
	}

	out := strconv.FormatFloat(v, 'f', decimals, 64)
	if strings.Trim(out, "-0.") == "" {
		out = strings.TrimPrefix(out, "-")
	}

	return out
}
