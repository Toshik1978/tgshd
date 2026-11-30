package detail

import "testing"

func TestParsePathErrors(t *testing.T) {
	t.Parallel()

	bad := []string{
		"", "state", "..a", ".a.", `["x`, `["x"`, "[1", "[-1]", "[]",
		"[x]", `.a["x"`, ".a[1", "[1.5]", "[+1]", "[ 1]", "[99999999999999999999]", ".a]", `.a[1]x`,
	}
	for _, in := range bad {
		if _, err := ParsePath(in); err == nil {
			t.Errorf("ParsePath(%q): want error", in)
		}
	}
}

func TestParsePathValid(t *testing.T) {
	t.Parallel()

	for _, in := range []string{".", ".a", ".a.b", `["a.b"]`, ".a[0]", `.a["b c"][2].d`, "._x-1", `["a\"b"]`, "[0]", ".[0]", `.["a"]`} {
		if _, err := ParsePath(in); err != nil {
			t.Errorf("ParsePath(%q): %v", in, err)
		}
	}
}

func TestLookup(t *testing.T) {
	t.Parallel()

	doc := `{"state":"78.4321","attributes":{"unit":"C","temperature":21.50,"ok":true,"gone":null,"list":[{"v":1},{"v":"two"}]},"a.b":"dotted","a":{"b":"nested"}}`
	tests := []struct {
		name, path, body, want string
		found                  bool
	}{
		{"state string", ".state", doc, "78.4321", true},
		{"attribute number literal", ".attributes.temperature", doc, "21.50", true},
		{"attribute string", ".attributes.unit", doc, "C", true},
		{"bool", ".attributes.ok", doc, "true", true},
		{"false", ".x", `{"x":false}`, "false", true},
		{"null", ".attributes.gone", doc, "", false},
		{"object", ".attributes", doc, "", false},
		{"array", ".attributes.list", doc, "", false},
		{"missing", ".nope", doc, "", false},
		{"missing deep", ".nope.deeper", doc, "", false},
		{"nested array", ".attributes.list[0].v", doc, "1", true},
		{"nested array string", ".attributes.list[1].v", doc, "two", true},
		{"index out of range", ".attributes.list[2].v", doc, "", false},
		{"index on object", ".state[0]", doc, "", false},
		{"name on array", ".attributes.list.v", doc, "", false},
		{"quoted dotted name", `["a.b"]`, doc, "dotted", true},
		{"dotted path is nested", ".a.b", doc, "nested", true},
		{"root string", ".", `"hello"`, "hello", true},
		{"root number", ".", `42`, "42", true},
		{"root object", ".", doc, "", false},
		{"top-level array index", "[1]", `[10,20]`, "20", true},
		{"leading zero index", "[01]", `[10,20]`, "20", true},
		{"big number literal", ".n", `{"n":12345678901234567890}`, "12345678901234567890", true},
		{"exponent literal", ".n", `{"n":1e3}`, "1e3", true},
		{"invalid json", ".a", `{"a":`, "", false},
		{"empty body", ".", ``, "", false},
		{"trailing garbage", ".", `1 2`, "", false},
		{"trailing close brace", ".a", `{"a":1}}`, "", false},
		{"trailing word", ".", `1 x`, "", false},
		{"trailing word after object", ".a", `{"a":"v"} x`, "", false},
		{"trailing whitespace ok", ".a", "{\"a\":1}\n", "1", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p, err := ParsePath(tc.path)
			if err != nil {
				t.Fatalf("ParsePath(%q): %v", tc.path, err)
			}
			got, found := p.Lookup([]byte(tc.body))
			if got != tc.want || found != tc.found {
				t.Errorf("Lookup = (%q, %v), want (%q, %v)", got, found, tc.want, tc.found)
			}
		})
	}
}
