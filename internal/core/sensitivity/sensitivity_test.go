package sensitivity

import "testing"

func TestTheZeroOriginIsUntraced(t *testing.T) {
	if (Origin{}).Kind != Untraced {
		t.Fatal("a piece nobody labelled must be untraced")
	}
}

func TestAClassNobodyKnowsIsNeverClean(t *testing.T) {
	for in, want := range map[Class]Class{Clean: Clean, UntracedText: UntracedText, Unknown: Unknown, Sensitive: Sensitive, "": Unknown, "CLEAN": Unknown, "safe": Unknown} {
		if got := in.Known(); got != want {
			t.Errorf("Class(%q).Known() = %q, want %q", in, got, want)
		}
	}
}

func TestWhatAContextHoldsOnlyGetsWorse(t *testing.T) {
	clean, untraced, unknown, sensitive := Held{Class: Clean}, Held{Class: UntracedText, Why: "untraced"}, Held{Class: Unknown, Why: "unrecorded"}, Held{Class: Sensitive, Why: "sensitive"}
	for _, tc := range []struct{ a, b, want Held }{
		{clean, clean, clean},
		{clean, unknown, unknown},
		{clean, untraced, untraced},
		{untraced, unknown, unknown},
		{unknown, untraced, unknown},
		{untraced, sensitive, sensitive},
		{sensitive, untraced, sensitive},
		{clean, sensitive, sensitive},
		{unknown, clean, unknown},
		{unknown, sensitive, sensitive},
		{sensitive, clean, sensitive},
		{sensitive, unknown, sensitive},
		{clean, Held{}, Held{Class: Unknown}},
		{Held{}, clean, Held{Class: Unknown}},
		{unknown, Held{Class: Unknown, Why: "later"}, unknown},
	} {
		if got := tc.a.With(tc.b); got != tc.want {
			t.Errorf("%+v with %+v = %+v, want %+v", tc.a, tc.b, got, tc.want)
		}
	}
}
