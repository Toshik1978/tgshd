package detail

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// minSecretRunes is the shortest secret worth masking; shorter values
	// would garble ordinary text.
	minSecretRunes = 6
	// maxDetailRunes is the longest detail, ellipsis included.
	maxDetailRunes = 100
	// maskText replaces every secret occurrence.
	maskText = "***"
	// ellipsis ends a detail that was cut.
	ellipsis = "…"
)

// Masker hides known secret values in text. A nil *Masker masks nothing.
type Masker struct {
	// raw holds the secrets as given, each of at least six runes.
	raw []string
	// folded holds their normalised forms that still have six runes.
	folded []string
}

// NewMasker keeps each value of at least six runes as given, and its
// normalised form (see normalise) when that still has six runes, each list
// deduplicated. A value padded to six runes with whitespace or invisible
// characters is thus masked where it appears as given, but its short core is
// never masked in ordinary text. The order does not matter: every occurrence
// of every secret is masked, overlaps included.
func NewMasker(values []string) *Masker {
	m := &Masker{}

	for _, v := range values {
		if utf8.RuneCountInString(v) < minSecretRunes {
			continue
		}

		m.raw = appendNew(m.raw, v)

		if f := normalise(v); utf8.RuneCountInString(f) >= minSecretRunes {
			m.folded = appendNew(m.folded, f)
		}
	}

	return m
}

// appendNew appends v unless list already holds it.
func appendNew(list []string, v string) []string {
	if slices.Contains(list, v) {
		return list
	}

	return append(list, v)
}

// Mask replaces every run of text covered by a secret, as given or
// normalised, with a single "***". Every occurrence of every secret is found,
// overlapping ones included, and each maximal run of covered bytes becomes
// one mask, so no fragment of a secret that partially overlaps another is
// left behind.
func (m *Masker) Mask(s string) string {
	if m == nil {
		return s
	}

	covered, found := cover(s, m.raw, m.folded)
	if !found {
		return s
	}

	return emit(s, covered)
}

// Sanitize makes s safe to show in an alert in one coverage pass:
//  1. fold s into its normalised text (see normalise), keeping for each
//     normalised byte the span of original bytes it came from;
//  2. mark the secrets as given in the original text, so a secret that
//     holds newlines or padding is caught before folding changes it, and
//     project those marks onto the normalised bytes: a byte is covered when
//     any original byte it came from is;
//  3. add the occurrences of the normalised secret forms of six or more
//     runes in the normalised text, so a secret split by a newline, a
//     Unicode space or an invisible character is caught too;
//  4. write the normalised text once, each maximal covered run as one
//     "***", then cut it to at most 100 runes, ending with "…" when cut.
//
// One pass means two overlapping secrets, one matched as given and the other
// only after folding, leave no fragment behind; masking before the cut means
// a secret straddling the limit cannot leak a prefix.
func (m *Masker) Sanitize(s string) string {
	folded, spans := fold(s)

	if m != nil {
		original, rawFound := cover(s, m.raw)
		covered, found := cover(folded, m.folded)

		if rawFound {
			project(folded, covered, spans, original)
		}

		if rawFound || found {
			folded = emit(folded, covered)
		}
	}

	if utf8.RuneCountInString(folded) <= maxDetailRunes {
		return folded
	}

	runes := []rune(folded)

	return string(runes[:maxDetailRunes-utf8.RuneCountInString(ellipsis)]) + ellipsis
}

// project marks each normalised byte whose original span holds a byte
// covered in the original text. A collapsed space is only a separator: it
// joins the mask only when the bytes on both sides of it are covered too, so
// a match that swallows the edge of a whitespace run never glues "***" to
// the next or previous word. folded is the normalised text; every ' ' in it
// is a collapsed space and never at either end.
func project(folded string, covered []bool, spans []span, original []bool) {
	before := prefixCount(original)
	hit := func(j int) bool { return before[spans[j].end] > before[spans[j].start] }

	for j := range spans {
		if folded[j] != ' ' && hit(j) {
			covered[j] = true
		}
	}

	for j := range spans {
		if folded[j] == ' ' && hit(j) && covered[j-1] && covered[j+1] {
			covered[j] = true
		}
	}
}

// prefixCount returns, for each offset i, how many marks precede it.
func prefixCount(marks []bool) []int {
	before := make([]int, len(marks)+1)
	for i, c := range marks {
		before[i+1] = before[i]
		if c {
			before[i+1]++
		}
	}

	return before
}

// emit writes s with each maximal run of covered bytes replaced by one
// "***".
func emit(s string, covered []bool) string {
	var b strings.Builder

	for i := 0; i < len(s); {
		if !covered[i] {
			b.WriteByte(s[i])
			i++

			continue
		}

		end := i + 1
		for end < len(s) && covered[end] {
			end++
		}

		b.WriteString(maskText)

		i = end
	}

	return b.String()
}

// brailleBlank looks like a space but is not one, nor default-ignorable.
const brailleBlank = '⠀'

// span is a range of original bytes, [start, end).
type span struct {
	start, end int
}

// normalise drops every default-ignorable character (Unicode category Cf,
// Other_Default_Ignorable_Code_Point, Variation_Selector: zero-width space,
// soft hyphen, combining grapheme joiner, variation selectors, Hangul
// fillers, …) and the braille blank U+2800, folds every control character
// and Unicode space (NBSP, EM SPACE, U+2028, U+3000, …) into a space,
// collapses runs of spaces to one and trims the ends. An invalid byte
// becomes U+FFFD.
func normalise(s string) string {
	folded, _ := fold(s)

	return folded
}

// fold normalises s and returns, for each byte of the result, the span of
// bytes of s it came from. A kept rune maps to its own bytes (an invalid
// byte, written as U+FFFD, to that one byte); a collapsed space maps to the
// whole run of spaces, control and ignorable characters it replaces.
func fold(s string) (string, []span) {
	var f folder

	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])

		switch {
		case ignorable(r):
			f.ignore(i, w)
		case unicode.IsSpace(r) || unicode.IsControl(r):
			f.space(i, w)
		default:
			f.keep(r, i, w)
		}

		i += w
	}

	return f.b.String(), f.spans
}

// folder builds the normalised text and its byte spans for fold.
type folder struct {
	b     strings.Builder
	spans []span
	// gap is the original span of the pending space; empty when none.
	gap span
}

// ignore drops the character at s[i:i+w]; inside a pending space it joins
// that space's span.
func (f *folder) ignore(i, w int) {
	if f.gap.end > f.gap.start {
		f.gap.end = i + w
	}
}

// space folds the space at s[i:i+w] into the pending space; a leading one
// is trimmed.
func (f *folder) space(i, w int) {
	if f.b.Len() == 0 {
		return
	}

	if f.gap.end == f.gap.start {
		f.gap.start = i
	}

	f.gap.end = i + w
}

// keep writes the pending space, if any, then r, which came from s[i:i+w].
func (f *folder) keep(r rune, i, w int) {
	if f.gap.end > f.gap.start {
		f.b.WriteByte(' ')
		f.spans = append(f.spans, f.gap)
		f.gap = span{}
	}

	n := f.b.Len()
	f.b.WriteRune(r)

	for range f.b.Len() - n {
		f.spans = append(f.spans, span{start: i, end: i + w})
	}
}

// ignorable reports whether r is dropped by normalise.
func ignorable(r rune) bool {
	return r == brailleBlank ||
		unicode.In(r, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// cover marks every byte of s inside any occurrence of any secret in the
// lists, overlaps included, and reports whether there was one.
func cover(s string, lists ...[]string) ([]bool, bool) {
	covered := make([]bool, len(s))
	found := false

	for _, list := range lists {
		for _, secret := range list {
			for from := 0; from < len(s); {
				i := strings.Index(s[from:], secret)
				if i < 0 {
					break
				}

				start := from + i
				for j := start; j < start+len(secret); j++ {
					covered[j] = true
				}

				found = true
				from = start + 1
			}
		}
	}

	return covered, found
}
