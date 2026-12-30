package pluginserve

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
)

// LocalAuditPattern matches the names of the files the local runner writes in its audit directory.
const LocalAuditPattern = "local-runner-*.jsonl"

// AuditFile is what Marmot's database knows of one of the local runner's audit files.
type AuditFile struct {
	File string
	// Replica is the Marmot that wrote it, whose disk it is on.
	Replica  string
	PrevFile string
	PrevHead string
	// Head and Lines are the file's last hash and length as its runner last reported them, empty when it never did.
	Head  string
	Lines int64
}

// AuditChain is what VerifyAuditChain found. The chain holds when there are no problems.
type AuditChain struct {
	Files    int
	Lines    int
	Problems []string
}

// auditFileState is one file on disk as VerifyAuditChain sees it.
type auditFileState struct {
	first AuditEntry
	lines int
	// wanted are the hashes other records say the file held, with the file that says so or nothing for the database. Those found are removed.
	wanted map[string]string
}

// CheckAuditFile checks one file against what the database knows of it: its own chain holds, and the last line recorded is there where it was. It returns how many lines the file has and the hash of its last, which can be further on than the record when a runner ended before saving it. The error says what is wrong with the file, and wraps fs.ErrNotExist when it is gone.
func CheckAuditFile(path string, known AuditFile) (lines int64, head string, err error) {
	recorded := known.Lines == 0
	n, err := walkAuditLog(path, func(n int, _ AuditEntry, hash string) {
		head = hash
		if int64(n) == known.Lines && hash == known.Head {
			recorded = true
		}
	})
	lines = int64(n)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return 0, "", err
	case err != nil:
		return lines, head, err
	case lines < known.Lines:
		return lines, head, fmt.Errorf("it was cut short: it has %d lines, and %d were recorded", lines, known.Lines)
	case !recorded:
		return lines, head, errors.New("it was changed: the last line recorded is not in it")
	}
	return lines, head, nil
}

// VerifyAuditChain checks every file the local runner wrote in dir and that each one follows from the file before it. known is the database's list, in the order the files were started: with it a file that is gone, changed or cut short is reported as far as the last hash the database holds. Without it only what the files say of each other is checked.
//
// Lines written after the last hash the database holds, which is usually none, can be cut from the end of the newest file unseen; Marmot's receipts show those.
func VerifyAuditChain(dir string, known []AuditFile) (*AuditChain, error) {
	paths, err := filepath.Glob(filepath.Join(escapeGlob(dir), LocalAuditPattern))
	if err != nil {
		return nil, fmt.Errorf("listing audit files: %w", err)
	}
	slices.Sort(paths)
	chain := &AuditChain{}
	problem := func(format string, args ...any) {
		chain.Problems = append(chain.Problems, fmt.Sprintf(format, args...))
	}

	files := map[string]*auditFileState{}
	order := make([]string, 0, len(paths))
	for _, path := range paths {
		name := filepath.Base(path)
		st := &auditFileState{wanted: map[string]string{}}
		if _, err := walkAuditLog(path, func(n int, e AuditEntry, _ string) {
			if n == 1 {
				st.first = e
			}
		}); err != nil {
			problem("%s: %v", name, err)
		}
		files[name] = st
		order = append(order, name)
	}
	if len(order) == 0 && len(known) == 0 {
		return nil, fmt.Errorf("no local runner audit files in %s", dir)
	}

	missing := func(name string, k *AuditFile, what string) {
		where := ""
		if k != nil && k.Replica != "" {
			where = fmt.Sprintf(" (written by %s; if that is another machine, check it there)", k.Replica)
		}
		problem("%s: %s, and it is not in %s%s", name, what, dir, where)
	}
	byName := make(map[string]*AuditFile, len(known))
	reported := map[string]bool{}
	for i := range known {
		k := &known[i]
		byName[k.File] = k
		st, ok := files[k.File]
		switch {
		case ok && k.Head != "":
			st.wanted[k.Head] = ""
		case !ok && k.Head != "":
			missing(k.File, k, fmt.Sprintf("the database lists it with %d lines", k.Lines))
			reported[k.File] = true
		}
	}

	for _, name := range order {
		first := files[name].first
		if first.Event != AuditChainStart {
			if first.Event != "" {
				problem("%s: it does not start by naming the file before it", name)
			}
			continue
		}
		if k := byName[name]; k != nil && (first.PrevFile != k.PrevFile || first.PrevHead != k.PrevHead) {
			problem("%s: it names %s as the file before it, and the database says %s", name, describePrev(first.PrevFile, first.PrevHead), describePrev(k.PrevFile, k.PrevHead))
			// What this file claims of another is worth nothing now, so the other is not blamed for it.
			continue
		} else if k == nil && len(known) > 0 {
			problem("%s: the database does not list it", name)
		}
		if first.PrevFile == "" || first.PrevHead == "" {
			continue
		}
		if prev, ok := files[first.PrevFile]; ok {
			if _, asked := prev.wanted[first.PrevHead]; !asked {
				prev.wanted[first.PrevHead] = name
			}
		} else if !reported[first.PrevFile] {
			missing(first.PrevFile, byName[first.PrevFile], fmt.Sprintf("%s follows from it", name))
			reported[first.PrevFile] = true
		}
	}

	for i, name := range order {
		st := files[name]
		// A second read finds the wanted hashes without holding every hash of a long log in memory. A broken file was reported above, and its count is of the lines before the break.
		st.lines, err = walkAuditLog(paths[i], func(_ int, _ AuditEntry, hash string) {
			delete(st.wanted, hash)
		})
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s went away while it was being checked", name)
		}
		chain.Files++
		chain.Lines += st.lines
		if err != nil {
			continue
		}
		for _, by := range st.wanted {
			k := byName[name]
			switch {
			case k != nil && int64(st.lines) < k.Lines:
				problem("%s: it was cut short: it has %d lines, and the database recorded %d", name, st.lines, k.Lines)
			case by == "":
				problem("%s: the last line the database recorded is not in it, so it was changed or cut short", name)
			default:
				problem("%s: it does not hold the line that %s follows from, so one of the two was changed or cut short", name, by)
			}
			break
		}
	}
	return chain, nil
}

func describePrev(file, head string) string {
	if file == "" {
		return "no file"
	}
	if len(head) > 12 {
		head = head[:12]
	}
	return fmt.Sprintf("%s at %q", file, head)
}

// escapeGlob keeps a directory whose name holds glob characters from being read as a pattern.
func escapeGlob(dir string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(dir)
}
