package gitlab

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Third round of attack tests by the independent tester. One that fails is a finding.

func TestAttack3IncludesInOddShapes(t *testing.T) {
	for name, ci := range map[string]string{
		"project by merge key, file beside it": ".lib: &lib\n  project: $CI_PROJECT_PATH\n  ref: $CI_COMMIT_REF_NAME\ninclude:\n  - <<: *lib\n    file: /k8s/api/deploy.yaml" + attackRule,
		"file by merge key, project beside it": ".lib: &lib\n  file: /k8s/api/deploy.yaml\ninclude:\n  - <<: *lib\n    project: acme/ops/deploy" + attackRule,
		"local by merge key":                   ".lib: &lib\n  local: k8s/api/deploy.yaml\ninclude:\n  - <<: *lib" + attackRule,
		"several merged":                       ".a: &a\n  local: k8s/api/deploy.yaml\n.b: &b\n  ref: x\ninclude:\n  - <<: [*b, *a]" + attackRule,
		"whole list by alias":                  ".l: &l\n  - local: k8s/api/deploy.yaml" + attackRule + "include: *l\n",
		"path by alias":                        ".p: &p k8s/api/deploy.yaml\ninclude:\n  - local: *p" + attackRule,
		"files as a list":                      "include:\n  - project: Acme/Ops/Deploy\n    file: [a.yml, /k8s/api/deploy.yaml]" + attackRule,
		"include twice":                        "include:\n  - local: k8s/api/deploy.yaml" + attackRule + "include:\n  - local: other.yml\n",
		"trigger by alias":                     ".t: &t\n  include: k8s/api/deploy.yaml\na:\n  trigger: *t\n",
		"flow style and quotes":                "\"include\": [{\"local\": \"k8s/api/deploy.yaml\", \"rules\": [{\"if\": \"$X\"}]}]\n",
		"wildcard with a fixed start":          "include:\n  - local: k8s/a*/deploy.yaml" + attackRule,
		"wildcard at the root":                 "include:\n  - local: '**.yaml'" + attackRule,
	} {
		t.Run(name, func(t *testing.T) {
			_, e := attack2CI(t, ci, nil)
			_, err := e.Plan(context.Background(), scaleUp())
			assert.ErrorIs(t, err, ErrCIPath)
		})
	}
}

// Which child pipelines from elsewhere the plan mentions. ci/a.yml is included under a rule, so lint has not resolved it.
func TestAttack3ForeignChildIsMentioned(t *testing.T) {
	for name, file := range map[string]string{
		"plain":                  "a:\n  trigger:\n    include:\n      - project: acme/lib\n        file: c.yml\n",
		"trigger by alias":       ".t: &t\n  include:\n    - project: acme/lib\n      file: c.yml\na:\n  trigger: *t\n",
		"variable in the name":   "a:\n  trigger:\n    include:\n      - project: $LIBRARY\n        file: c.yml\n",
		"at a URL":               "a:\n  trigger:\n    include:\n      - remote: https://ci.example.com/c.yml\n",
		"component of a project": "a:\n  trigger:\n    include:\n      - component: gitlab.example.com/acme/lib/c@1.0\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, e := attack2CI(t, "include:\n  - local: ci/a.yml"+attackRule, map[string]string{"ci/a.yml": file})
			plan := attackPlan(t, e, scaleUp())
			assert.Contains(t, strings.Join(plan.Warnings, "\n"), "child pipeline from")
		})
	}
}

func TestAttack3SelectorAfterAPlainCharacter(t *testing.T) {
	for _, text := range []string{"tag: 1\uFE0E.4\uFE0F.1\n", "a:\uFE0F b\n"} {
		_, ok := addsHidden("tag: 1.4.1\n", text)
		assert.True(t, ok, "%+q shows as plain text, and Marmot refuses it in a parameter", text)
	}
}

func TestAttack3ChangesBesideHiddenCharacters(t *testing.T) {
	for name, c := range map[string][2]string{
		"kept while the end changes": {"a\u200B: 1\n", "a\u200B: 2\n"},
		"line moved":                 {"x\na\u200B\n", "a\u200B\nx\n"},
		"other line changed":         {"a\u200B\nb\n", "a\u200B\nc\n"},
		"byte order mark kept":       {"\uFEFFa\n", "\uFEFFb\n"},
		"several kept":               {"\u200Ba\u200Bb\u200B\n1", "\u200Ba\u200Bb\u200B\n2"},
		"removed":                    {"a\u200B\n", "a\n"},
	} {
		_, ok := addsHidden(c[0], c[1])
		assert.False(t, ok, name)
	}
	for name, c := range map[string][2]string{
		"to another line":   {"a\u200B\nb\n", "a\nb\u200B\n"},
		"within a line":     {"ab\u200Bc\n", "a\u200Bbc\n"},
		"a second one":      {"a\u200B\n", "a\u200B\u200B\n"},
		"the line repeated": {"a\u200B\n", "a\u200B\na\u200B\n"},
	} {
		_, ok := addsHidden(c[0], c[1])
		assert.True(t, ok, name)
	}
}

func TestAttack3VisibleKeepsTheRest(t *testing.T) {
	assert.Equal(t, "Fix café 👩\u200D💻 ❤\uFE0F", visible("\u202EFix\u200B café 👩\u200D💻 ❤\uFE0F\U000E0041"))
	assert.Empty(t, visible("\u200B"))
	assert.Equal(t, "\uFFFD", visible("\uFFFD"))
}

// attackApply applies a unified diff the strict way: every context and removed line must be there, at the line the hunk names.
func attackApply(before, diff string) (string, error) {
	src := linesOf(before)
	diff = strings.ReplaceAll(diff, "\n\\ No newline", "\x00\\ No newline")
	var out []string
	at := 0
	for _, line := range strings.Split(strings.TrimSuffix(diff, "\n"), "\n") {
		line = strings.ReplaceAll(line, "\x00", "\n")
		switch {
		case strings.HasPrefix(line, "--- a/"), strings.HasPrefix(line, "+++ b/"):
		case strings.HasPrefix(line, "@@ "):
			var a, n, b, m int
			if _, err := fmt.Sscanf(line, "@@ -%d,%d +%d,%d @@", &a, &n, &b, &m); err != nil {
				return "", err
			}
			for ; at < a-1; at++ {
				out = append(out, src[at])
			}
			if m > 0 && len(out) != b-1 {
				return "", fmt.Errorf("the hunk says +%d and %d lines came before", b, len(out))
			}
		case line[0] == '+':
			out = append(out, line[1:])
		default:
			if at >= len(src) || src[at] != line[1:] {
				return "", fmt.Errorf("line %d is not %q", at+1, line[1:])
			}
			if at++; line[0] == ' ' {
				out = append(out, line[1:])
			}
		}
	}
	out = append(out, src[at:]...)
	text := strings.Join(out, "\n") + "\n"
	return strings.TrimSuffix(strings.TrimSuffix(text, "\n\\ No newline at end of file\n"), map[bool]string{true: "\n"}[len(out) == 0]), nil
}

func TestAttack3EveryDiffAppliesToGiveTheCommittedText(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: test data
	text := func(n int) string {
		var b strings.Builder
		for range r.IntN(n) {
			b.WriteString([]string{"a", "b", "", "c", "-x", "+y"}[r.IntN(6)] + "\n")
		}
		s := b.String()
		if r.IntN(3) == 0 {
			s = strings.TrimSuffix(s, "\n")
		}
		return s
	}
	for i := range 20000 {
		before, after := text(14), text(14)
		if i%2 == 0 {
			after = strings.Replace(before, "b\n", "z\n", 1)
		}
		if before == after {
			continue
		}
		diff := unifiedDiff("f", before, after)
		got, err := attackApply(before, diff)
		require.NoError(t, err, "%q -> %q\n%s", before, after, diff)
		require.Equal(t, after, got, "%q\n%s", before, diff)
	}
}

func TestAttack3PreconditionTellsBasesApart(t *testing.T) {
	f := newRepoFake(t)
	one, two := "r/"+strings.Repeat("x", 200)+"1", "r/"+strings.Repeat("x", 200)+"2"
	f.branches[one], f.branches[two] = f.branches["main"], f.branches["main"]
	e := f.engine(t, nil)
	a, b := attackPlan(t, e, with(scaleUp(), "base", one)), attackPlan(t, e, with(scaleUp(), "base", two))
	assert.NotEqual(t, a.Precondition, b.Precondition)
}

func TestAttack3ForeignHostsAreStillForeign(t *testing.T) {
	for link, same := range map[string]bool{
		"https://gitlab.example.com:443/": true, "https://GITLAB.example.com/": true, "https://gitlab.example.com:8443/": false,
		"https://gitlab.example.com.evil.com/": false, "https://gitlab.example.com:80/": false, "https://gitlab.example.com@evil.com/": false,
	} {
		u, err := parseInstanceURL("https://gitlab.example.com")
		require.NoError(t, err)
		next, err := parseInstanceURL(strings.TrimSuffix(link, "/"))
		if err != nil {
			continue
		}
		assert.Equal(t, same, plainHost(u) == plainHost(next), link)
	}
}

func TestAttack3FingerprintNeverNamesARevert(t *testing.T) {
	for _, fp := range []string{"revert-1-abcdef123456", "-revert-1"} {
		assert.False(t, strings.HasPrefix(branchName(with(scaleUp(), "fingerprint", fp)), "revert-"), fp)
		assert.NoError(t, checkRef("marmot/"+branchName(with(scaleUp(), "fingerprint", fp))))
	}
}
