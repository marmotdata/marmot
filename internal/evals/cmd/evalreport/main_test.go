package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/evals/report"
)

func TestTheCommandReadsWhatALaunchWrote(t *testing.T) {
	root := t.TempDir()
	for name, passed := range map[string]bool{"before": false, "after": true} {
		d, err := report.Create(filepath.Join(root, name), report.Secret{})
		require.NoError(t, err)
		var results []report.Result
		for run := range 10 {
			results = append(results, report.Result{Case: "c1", Group: "figures", Run: run + 1, Passed: passed})
		}
		require.NoError(t, d.Save(report.Meta{Suite: "chat", Model: "m", Finished: true}, results))
	}

	var out strings.Builder
	require.NoError(t, run([]string{"summary", filepath.Join(root, "after")}, &out))
	require.Contains(t, out.String(), "| m     | 1     | 10   | 100.0%")

	out.Reset()
	require.NoError(t, run([]string{"summary", "-counts", root}, &out))
	require.Contains(t, out.String(), "10 of 20")
	require.NotContains(t, out.String(), "c1")

	out.Reset()
	require.NoError(t, run([]string{"compare", "-aim", "figures", "-a", filepath.Join(root, "before"), "-b", filepath.Join(root, "after")}, &out))
	require.Contains(t, out.String(), "Verdict: goes in")

	require.ErrorContains(t, run([]string{"compare", "-a", root}, &out), "evalreport compare -a")
	require.ErrorContains(t, run(nil, &out), "evalreport summary")
	require.Error(t, run([]string{"summary", filepath.Join(root, "nowhere")}, &out))
}
