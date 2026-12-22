// Command gen writes internal/core/assistant/operations.json from the OpenAPI spec in docs/: the operations the assistant may call, described as the API serves them. make swagger runs it after the spec changes.
package main

import (
	"fmt"
	"os"

	"github.com/marmotdata/marmot/internal/core/assistant"
)

func main() {
	if err := run("docs/swagger.json", "internal/core/assistant/operations.json"); err != nil {
		fmt.Fprintln(os.Stderr, "assistant index:", err)
		os.Exit(1)
	}
}

func run(specPath, outPath string) error {
	spec, err := os.ReadFile(specPath)
	if err != nil {
		return fmt.Errorf("reading the spec: %w", err)
	}
	index, err := assistant.BuildIndex(spec)
	if err != nil {
		return err
	}
	if err := os.WriteFile(outPath, index, 0o644); err != nil { //nolint:gosec // G306: a source file in the repository, read by everyone
		return fmt.Errorf("writing %s: %w", outPath, err)
	}
	return nil
}
