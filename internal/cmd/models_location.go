package cmd

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	marmot "github.com/marmotdata/marmot/sdk/go"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

var modelLocations = []string{"local", "private", "external"}

// canAskLocation reports whether there is a person to ask. Tests replace it.
var canAskLocation = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

// applyLocation settles where the model runs when --location was not given: it asks on a terminal, and otherwise leaves it undeclared and says what the address suggests. was is the model as it is stored, or nil for a new one. A model that keeps its address keeps its location, unless its new name suggests another.
func applyLocation(cmd *cobra.Command, c *marmot.Client, in *marmot.ModelConnectionInput, was *marmot.ModelConnection) error {
	if cmd.Flags().Changed("location") || (was != nil && in.BaseURL == was.BaseURL && in.Model == was.Model) {
		return nil
	}
	s, err := c.Models.SuggestLocation(cmd.Context(), in.BaseURL, in.Model)
	if err != nil {
		// Saving goes on, because a location that is not declared counts as external
		fmt.Fprintf(os.Stderr, "Marmot could not suggest where the model runs: %v\n", err)
		s = &marmot.ModelLocationSuggestion{}
	}
	if was != nil && in.BaseURL == was.BaseURL && s.LocationSuggested == was.LocationSuggested {
		return nil
	}
	in.Location = ""
	if canAskLocation() {
		in.Location, err = askLocation(cmd.InOrStdin(), os.Stderr, s)
		return err
	}
	fmt.Fprintln(os.Stderr, "Nobody has said where this model runs, so it counts as external and may not receive sensitive data by default. Set it with --location.")
	if s.LocationSuggested != "" {
		fmt.Fprintf(os.Stderr, "Marmot suggests %s, because %s.\n", s.LocationSuggested, s.LocationReason)
	}
	return nil
}

func askLocation(in io.Reader, out io.Writer, s *marmot.ModelLocationSuggestion) (string, error) {
	fmt.Fprint(out, `Where does this model run?
  local     on hardware you control. A local address can pass requests on to a hosted model, which is not local.
  private   at a provider under your own contract, such as your own Bedrock account
  external  anywhere else
`)
	if s.LocationSuggested != "" {
		fmt.Fprintf(out, "Marmot suggests %s, because %s.\n", s.LocationSuggested, s.LocationReason)
	}
	suggested := cmp.Or(s.LocationSuggested, "external")
	lines := bufio.NewReader(in)
	for {
		fmt.Fprintf(out, "local, private or external [%s]: ", suggested)
		line, err := lines.ReadString('\n')
		answer := strings.ToLower(strings.TrimSpace(line))
		switch {
		case slices.Contains(modelLocations, answer):
			return answer, nil
		case err != nil:
			return "", withExitCode(ExitCancelled, errors.New("nobody said where the model runs, so nothing was saved; use --location"))
		case answer == "":
			return suggested, nil
		}
	}
}

// modelLocation is where a model runs, for a table.
func modelLocation(m *marmot.ModelConnection) string {
	return cmp.Or(m.Location, "not declared")
}
