// Command mkdb applies SQL files to a DuckDB database file, creating it when it does not exist. The duckdb plugin test uses it to build its fixture from checked-in SQL with the same driver version the plugin pins, so the suite needs no duckdb binary and the file format always matches.
package main

import (
	"database/sql"
	"fmt"
	"os"

	_ "github.com/duckdb/duckdb-go/v2"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: mkdb <database file> <sql file>...")
		os.Exit(2)
	}
	db, err := sql.Open("duckdb", os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer db.Close()
	for _, f := range os.Args[2:] {
		script, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if _, err := db.Exec(string(script)); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", f, err)
			os.Exit(1)
		}
	}
}
