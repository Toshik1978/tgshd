package detail

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMasker_Mask(t *testing.T) {
	tests := []struct {
		name    string
		secrets []string
		in      string
		want    string
	}{
		{"plain", []string{"hunter22secret"}, "token=hunter22secret!", "token=***!"},
		{"every occurrence", []string{"abcdef"}, "abcdef-abcdef", "***-***"},
		{"short ignored", []string{"abc", "12345", ""}, "abc 12345", "abc 12345"},
		{"exactly six runes kept", []string{"abcdef"}, "xabcdefx", "x***x"},
		{"six runes not bytes", []string{"пароль"}, "my пароль ok", "my *** ok"},
		{"five multibyte runes ignored", []string{"парол"}, "парол", "парол"},
		{"overlap longest first", []string{"abcdef", "abcdef-longer"}, "v=abcdef-longer", "v=***"},
		{"overlap reversed input order", []string{"abcdef-longer", "abcdef"}, "v=abcdef-longer", "v=***"},
		{"duplicates", []string{"abcdef", "abcdef"}, "abcdef", "***"},
		{"no secrets", nil, "plain", "plain"},
		{"partial overlap leaks no tail", []string{"abcdef", "defghi"}, "abcdefghi", "***"},
		{"partial overlap reversed order", []string{"defghi", "abcdef"}, "abcdefghi", "***"},
		{"adjacent secrets give one run", []string{"abcdef", "ghijkl"}, "abcdefghijkl", "***"},
		{"adjacent secrets keep surroundings", []string{"abcdef", "ghijkl"}, "x=abcdefghijkl;", "x=***;"},
		{"contained secret", []string{"user:hunter22@host", "hunter22"}, "dsn=user:hunter22@host!", "dsn=***!"},
		{"repeated overlapping occurrences", []string{"aaaaaa"}, "aaaaaaaaa-aaaaaa", "***-***"},
		{"multi-byte overlap", []string{"пароль1", "оль1абв"}, "до пароль1абв и", "до *** и"},
		{"multi-byte next to a run", []string{"пароль", "ольабв"}, "ёпарольабвю", "ё***ю"},
		{"separated secrets stay apart", []string{"abcdef", "ghijkl"}, "abcdef ghijkl", "*** ***"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NewMasker(tt.secrets).Mask(tt.in)
			if got != tt.want {
				t.Errorf("Mask(%q) = %q, want %q", tt.in, got, tt.want)
			}

			if !utf8.ValidString(got) {
				t.Errorf("Mask(%q) = %q is not valid UTF-8", tt.in, got)
			}
		})
	}
}

func TestMasker_NilMasksNothing(t *testing.T) {
	var m *Masker
	if got := m.Mask("abcdef"); got != "abcdef" {
		t.Errorf("nil Masker Mask = %q", got)
	}
}

func TestSanitize(t *testing.T) {
	long := strings.Repeat("a", 150)
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"multi-line", "line one\nline two\r\nline\tthree", "line one line two line three"},
		{"collapse and trim", "  a    b \n\n c  ", "a b c"},
		{"control chars", "a\x00b\x1bc", "a b c"},
		{"empty", "", ""},
		{"exactly 100", strings.Repeat("a", 100), strings.Repeat("a", 100)},
		{"cut", long, strings.Repeat("a", 99) + "…"},
		{"utf8 runes counted", strings.Repeat("ж", 150), strings.Repeat("ж", 99) + "…"},
		{"utf8 100 fits", strings.Repeat("ж", 100), strings.Repeat("ж", 100)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := (*Masker)(nil).Sanitize(tt.in)
			if got != tt.want {
				t.Errorf("Sanitize(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if utf8.RuneCountInString(got) > 100 {
				t.Errorf("result has %d runes", utf8.RuneCountInString(got))
			}
		})
	}
}

func TestMasker_SanitizeMasksBeforeCap(t *testing.T) {
	secret := "SuperSecretValue"
	// The secret starts at rune 90, so a cap applied first would leave a
	// readable prefix of it.
	in := strings.Repeat("x", 90) + secret + " tail"

	got := NewMasker([]string{secret}).Sanitize(in)
	if strings.Contains(got, "SuperS") {
		t.Errorf("secret prefix leaked: %q", got)
	}
	if want := strings.Repeat("x", 90) + "***" + " tail"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// Straddling the boundary after masking too: still no prefix.
	got = NewMasker([]string{secret}).Sanitize(strings.Repeat("x", 97) + secret)
	if strings.Contains(got, "Super") || utf8.RuneCountInString(got) > 100 {
		t.Errorf("bad boundary result %q", got)
	}
}

func TestMasker_SanitizeSecretWithNewline(t *testing.T) {
	// A multi-line secret is masked before newlines become spaces.
	got := NewMasker([]string{"line1\nline2"}).Sanitize("k=line1\nline2.")
	if got != "k=***." {
		t.Errorf("got %q", got)
	}
}

// TestMasker_SanitizeSecretWithWhitespace: a secret that contains spaces is
// still masked when the text splits it with newlines, tabs or runs of spaces,
// which normalising would otherwise fold back into the clear secret.
func TestMasker_SanitizeSecretWithWhitespace(t *testing.T) {
	tests := []struct {
		name   string
		secret string
		in     string
		want   string
	}{
		{"split by newline and tab", "abcd efgh ijkl", "pw=abcd\nefgh\tijkl", "pw=***"},
		{"split by double space", "abcd efgh ijkl", "pw=abcd  efgh ijkl", "pw=***"},
		{"as written", "abcd efgh ijkl", "pw=abcd efgh ijkl!", "pw=***!"},
		{"secret with a run of spaces", "abcd   efgh", "pw=abcd efgh", "pw=***"},
		{"secret with a control character", "abcd\x00efgh", "pw=abcd efgh", "pw=***"},
		{"secret with surrounding spaces", "  abcdefgh  ", "pw=abcdefgh;", "pw=***;"},
		{"secret with a newline, text with a space", "line1\nline2", "k=line1 line2.", "k=***."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NewMasker([]string{tt.secret}).Sanitize(tt.in)
			if got != tt.want {
				t.Errorf("Sanitize(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestMasker_NormalisedSecretTooShort: a secret that qualifies (6+ runes)
// as given is masked where it appears as given, before the text is folded,
// such as a short password read from a file with its newline. Its normalised
// form is masked only when it still has 6+ runes, so a padded secret never
// masks its short core in ordinary text.
func TestMasker_NormalisedSecretTooShort(t *testing.T) {
	tests := []struct {
		name   string
		secret string
		in     string
		want   string
	}{
		{"trailing CRLF", "abcd\r\n", "pw=abcd\r\n", "pw=***"},
		{"newlines inside", "ab\n\n\ncd", "pw=ab\n\n\ncd", "pw=***"},
		{"short core not masked in folded text", "ab\n\n\n\ncd", "x ab cd y", "x ab cd y"},
		{"short as given stays unmasked", "ab\ncd", "pw=ab\ncd", "pw=ab cd"},
		{"only whitespace masks nothing", "\n\n\n\n\n\n", "a b", "a b"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NewMasker([]string{tt.secret}).Sanitize(tt.in); got != tt.want {
				t.Errorf("Sanitize(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestMasker_UnicodeSpacesAndFormatCharacters: every Unicode space folds to
// a space and invisible format characters (Cf) are dropped, in the text and
// in the secrets, so a secret shown with look-alike spacing is still masked.
func TestMasker_UnicodeSpacesAndFormatCharacters(t *testing.T) {
	tests := []struct {
		name   string
		secret string
		in     string
		want   string
	}{
		{"NBSP", "abcd efgh ijkl", "pw=abcd\u00a0efgh ijkl", "pw=***"},
		{"EM SPACE", "abcd efgh ijkl", "pw=abcd\u2003efgh ijkl", "pw=***"},
		{"line separator", "abcd efgh ijkl", "pw=abcd\u2028efgh ijkl", "pw=***"},
		{"ideographic space", "abcd efgh ijkl", "pw=abcd\u3000efgh ijkl", "pw=***"},
		{"ZWSP", "abcdefgh", "pw=abcd\u200befgh", "pw=***"},
		{"soft hyphen", "abcdefgh", "pw=abcd\u00adefgh", "pw=***"},
		{"secret holds NBSP", "abcd\u00a0efgh", "pw=abcd efgh", "pw=***"},
		{"secret holds ZWSP", "abcd\u200befgh", "pw=abcdefgh", "pw=***"},
		{"text folds alone", "", "a\u00a0\u2003b\u200bc", "a bc"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NewMasker([]string{tt.secret}).Sanitize(tt.in); got != tt.want {
				t.Errorf("Sanitize(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestMasker_PaddedSecretCoreNotMasked: the review's over-masking probes: a
// secret that is 6+ runes only through padding leaves ordinary text intact.
func TestMasker_PaddedSecretCoreNotMasked(t *testing.T) {
	tests := []struct {
		name   string
		secret string
		in     string
		want   string
	}{
		{"newline padding", "a\n\n\n\n\n", "database at capacity 1", "database at capacity 1"},
		{"CRLF padding", "1\r\n\r\n\r", "812 jobs queued, 1.5 s", "812 jobs queued, 1.5 s"},
		{"ZWSP padding", "\u200b\u200b\u200b\u200b\u200bok", "status ok, all ok", "status ok, all ok"},
		{"space padding", "  ab  ", "tab table ab", "tab table ab"},
		{"padded secret as given is masked", "abcd\r\n", "pw=abcd\r\nnext", "pw=*** next"},
		{"padded secret folded is not", "abcd\r\n", "pw=abcd next", "pw=abcd next"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NewMasker([]string{tt.secret}).Sanitize(tt.in); got != tt.want {
				t.Errorf("Sanitize(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestMasker_DefaultIgnorableDropped: every Unicode default-ignorable
// character (and the braille blank) is dropped from the text and the
// secrets, so a secret split by one is still masked.
func TestMasker_DefaultIgnorableDropped(t *testing.T) {
	invisibles := map[string]rune{
		"combining grapheme joiner": 0x034F,
		"variation selector 16":     0xFE0F,
		"variation selector 17":     0xE0100,
		"Mongolian FVS1":            0x180B,
		"Khmer inherent vowel":      0x17B4,
		"Hangul choseong filler":    0x115F,
		"Hangul jungseong filler":   0x1160,
		"Hangul filler":             0x3164,
		"halfwidth Hangul filler":   0xFFA0,
		"braille blank":             0x2800,
		"ZWSP":                      0x200B,
		"word joiner":               0x2060,
	}

	for name, r := range invisibles {
		t.Run(name, func(t *testing.T) {
			m := NewMasker([]string{"abcdefgh"})
			if got := m.Sanitize("pw=abcd" + string(r) + "efgh"); got != "pw=***" {
				t.Errorf("split text: Sanitize = %q, want pw=***", got)
			}

			m = NewMasker([]string{"abcd" + string(r) + "efgh"})
			if got := m.Sanitize("pw=abcdefgh"); got != "pw=***" {
				t.Errorf("split secret: Sanitize = %q, want pw=***", got)
			}
		})
	}
}

func TestNormaliseKeepsVisibleText(t *testing.T) {
	in := "temp 21 °C, ok ✓ é ж"
	if got := normalise(in); got != in {
		t.Errorf("normalise(%q) = %q", in, got)
	}
}

// TestMasker_OverlapAcrossRawAndFolded: two overlapping secrets, one matched
// as written and the other only after folding, leave no fragment: raw and
// folded coverage are joined in one pass over the folded text.
func TestMasker_OverlapAcrossRawAndFolded(t *testing.T) {
	dsn := "postgres://gammu:s3cretpw@db.example/gammu"
	token := "123456789:AAHsecretTokenPart"
	tests := []struct {
		name    string
		secrets []string
		in      string
		want    string
	}{
		{"ZWSP in the folded-only tail", []string{"abcdef", "defghi"}, "abcdef\u200bghi", "***"},
		{"ZWSP in the folded-only head", []string{"abcdef", "defghi"}, "abc\u200bdefghi", "***"},
		{"CGJ split", []string{"abcdefgh", "efghijkl"}, "abcdefghi\u034fjkl", "***"},
		{
			"DSN with ZWSP",
			[]string{dsn, "s3cretpw"},
			"dsn=postgres://gammu:s3cretpw@db\u200b.example/gammu", "dsn=***",
		},
		{"token with ZWSP", []string{token, "AAHsecretTokenPart"}, "t=123\u200b456789:AAHsecretTokenPart", "t=***"},
		{"raw match keeps neighbours", []string{"abcd\r\n"}, "x abcd\r\n\r\ny", "x *** y"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NewMasker(tt.secrets).Sanitize(tt.in); got != tt.want {
				t.Errorf("Sanitize(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestFoldSpans: each folded byte maps back to the original bytes it came
// from; a collapsed space maps to its whole run, leading and trailing runs
// are trimmed, and an invalid byte (written as U+FFFD) maps to that byte.
func TestFoldSpans(t *testing.T) {
	got, spans := fold("\u200b a\r\n\u200b\tb\xff ")
	if want := "a b�"; got != want {
		t.Fatalf("fold = %q, want %q", got, want)
	}

	want := []span{{4, 5}, {5, 11}, {11, 12}, {12, 13}, {12, 13}, {12, 13}}
	if !slices.Equal(spans, want) {
		t.Errorf("spans = %v, want %v", spans, want)
	}
}

// TestSanitizeInvalidUTF8RawSecret: a raw secret is matched in the original
// bytes, so one next to an invalid byte is masked whole.
func TestSanitizeInvalidUTF8RawSecret(t *testing.T) {
	if got := NewMasker([]string{"abc\xffdef"}).Sanitize("k=abc\xffdef!"); got != "k=***!" {
		t.Errorf("Sanitize = %q, want k=***!", got)
	}
}

// TestSanitizeKeepsSeparatorAroundMask: a raw match that swallows part or
// all of a whitespace run at its edge does not glue "***" to the next or
// previous word; a run inside a secret is still masked with it.
func TestSanitizeKeepsSeparatorAroundMask(t *testing.T) {
	tests := []struct {
		name    string
		secrets []string
		in      string
		want    string
	}{
		{"trailing run partly swallowed", []string{"abcd\r\n"}, "x abcd\r\n\r\ny", "x *** y"},
		{"trailing run wholly swallowed", []string{"abcd\r\n"}, "pw=abcd\r\nnext", "pw=*** next"},
		{"leading run swallowed", []string{"\r\nabcdef"}, "x\r\nabcdef", "x ***"},
		{"leading run partly swallowed", []string{"\r\nabcd"}, "x\n\r\nabcd y", "x *** y"},
		{"run inside a secret", []string{"ab\n\n\ncd"}, "pw=ab\n\n\ncd", "pw=***"},
		{"run joining two secrets", []string{"abcd\r\n", "efghij"}, "abcd\r\n\r\nefghij", "***"},
		{"padded core untouched", []string{"a\n\n\n\n\n"}, "database at capacity 1", "database at capacity 1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NewMasker(tt.secrets).Sanitize(tt.in); got != tt.want {
				t.Errorf("Sanitize(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
