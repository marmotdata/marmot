package assistant

import "testing"

func TestTagsOfTheModelsOwnMakingAreLeftOut(t *testing.T) {
	for in, want := range map[string]string{
		"There are 250 booked.\n\n<chart type=\"bar\" x=\"state\" y=\"hires_count\"/>": "There are 250 booked.\n\n",
		"<result kind='sum'>£12.50</result>":                                           "£12.50",
		"Write <name of the table> or List<String>, and a < b > c.":                    "Write <name of the table> or List<String>, and a < b > c.",
		"Use `<chart type=\"bar\"/>` in the page.":                                     "Use `<chart type=\"bar\"/>` in the page.",
	} {
		if got := stripHTML(in); got != want {
			t.Errorf("stripHTML(%q) = %q, want %q", in, got, want)
		}
	}
}
