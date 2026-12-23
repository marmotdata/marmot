package agent

import "testing"

func TestAnAddressIsCutToTheNameInIt(t *testing.T) {
	for in, want := range map[string]string{
		"jane@corp.example":                           "jane",
		"o'brien@corp.example":                        "o'brien",
		"Jane (jane@corp.example)":                    "Jane (jane)",
		"<jane.doe@mail.corp.example>, bob@b.example": "<jane.doe>, bob",
		"mailto:jane@corp.example: the owner":         "mailto:jane: the owner",
		"https://shop.example/u?mail=jane@b.example":  "https://shop.example/u?mail=jane",
		"jörg@bücher.example":                         "jörg",
		"Jane Doe":                                    "Jane Doe",
		"@data-team":                                  "@data-team",
		"orders@v2":                                   "orders@v2",
		"git@github.com:org/repo":                     "git@github.com:org/repo",
		"":                                            "",
	} {
		if got := NoAddress(in); got != want {
			t.Errorf("NoAddress(%q) = %q, want %q", in, got, want)
		}
		if got := HoldsAddress(map[string]any{"a": []any{in}}); got != (in != want) {
			t.Errorf("HoldsAddress of %q = %v", in, got)
		}
	}
	if !HoldsAddress(map[string]any{"About jane@corp.example": 1}) {
		t.Error("an address in the name of a field was missed")
	}
	if !HoldsAddress(func() {}) {
		t.Error("what cannot be read counts as holding none")
	}
}
