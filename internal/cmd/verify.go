package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/marmotdata/marmot/internal/core/actions"
	marmot "github.com/marmotdata/marmot/sdk/go"
)

var verifyCmd = &cobra.Command{
	Use:   "verify",
	Short: "Check that the record of every change has not been altered",
	Long: `Checks that every entry of the change log follows from the one before it and that every change stands where its last entry left it. It exits with 1 when something is wrong.

A log that was rebuilt or cut short holds together too. To find that, keep what each check found with --head-file, somewhere other than Marmot's database: the next check compares with it.

"marmot ingest verify-audit-log" checks what the runners wrote down themselves.`,
	Example: `  marmot verify
  marmot verify --head-file ~/marmot-head.json
  marmot verify --file changes.jsonl`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		headFile, _ := cmd.Flags().GetString("head-file")
		export, _ := cmd.Flags().GetString("file")
		noted, err := readHead(headFile)
		if err != nil {
			return err
		}
		var found *marmot.ActionLogVerification
		if export != "" {
			found, err = verifyExport(export, noted)
		} else {
			var c *marmot.Client
			if c, err = newClient(); err == nil {
				found, err = c.Actions.VerifyLog(cmd.Context(), noted)
			}
		}
		if err != nil {
			return err
		}
		p := getPrinter()
		if p.IsRaw() {
			if err := p.PrintJSON(found); err != nil {
				return err
			}
		}
		if !found.Valid {
			if found.BrokenAt > 0 {
				return fmt.Errorf("the change log was altered at entry %d: %s", found.BrokenAt, found.Problem)
			}
			return fmt.Errorf("the change log was altered: %s", found.Problem)
		}
		if headFile != "" && found.Entries > 0 {
			if err := writeHead(headFile, found); err != nil {
				return err
			}
		}
		if !p.IsRaw() {
			p.PrintMessage("The change log is intact.\nEntries: %d\nHead: %s", found.Entries, found.Head)
		}
		return nil
	},
}

// readHead reads what an earlier check found, nil when there was none.
func readHead(path string) (*marmot.ActionLogVerification, error) {
	if path == "" {
		return nil, nil //nolint:nilnil // nothing to compare with is an answer
	}
	data, err := os.ReadFile(path) //nolint:gosec // the person names the file
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil //nolint:nilnil // as above
	}
	if err != nil {
		return nil, fmt.Errorf("reading the head file: %w", err)
	}
	var head marmot.ActionLogVerification
	if err := json.Unmarshal(data, &head); err != nil || head.Entries < 1 || head.Head == "" {
		return nil, fmt.Errorf("%s does not hold what an earlier check found, so nothing was compared", path)
	}
	return &head, nil
}

// writeHead replaces the file in one step, so that a check cut short never leaves half a head to compare with.
func writeHead(path string, found *marmot.ActionLogVerification) error {
	data, err := json.Marshal(map[string]any{"entries": found.Entries, "head": found.Head})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".marmot-head-*")
	if err != nil {
		return fmt.Errorf("writing the head file: %w", err)
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // gone once it was renamed
	_, err = tmp.Write(append(data, '\n'))
	if err = errors.Join(err, tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("writing the head file: %w", err)
	}
	return nil
}

func verifyExport(path string, noted *marmot.ActionLogVerification) (*marmot.ActionLogVerification, error) {
	f, err := os.Open(path) //nolint:gosec // the person names the file
	if err != nil {
		return nil, fmt.Errorf("reading the export: %w", err)
	}
	defer f.Close() //nolint:errcheck // it is only read
	var head actions.LogHead
	if noted != nil {
		head = actions.LogHead{Entries: noted.Entries, Head: noted.Head}
	}
	v, err := actions.VerifyExport(f, head)
	if err != nil {
		return nil, err
	}
	out := &marmot.ActionLogVerification{Valid: v.Valid, Entries: v.Entries, Head: v.Head, Problem: v.Problem}
	if v.BrokenAt != nil {
		out.BrokenAt = *v.BrokenAt
	}
	return out, nil
}

func init() {
	verifyCmd.Flags().String("head-file", "", "compare with what the last check wrote here, then write what this one found")
	verifyCmd.Flags().String("file", "", "check an export of the log, with no server")
	rootCmd.AddCommand(verifyCmd)
}
