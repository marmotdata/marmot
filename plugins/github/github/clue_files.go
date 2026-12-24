package github

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

const (
	// maxClueFiles is how many files of one repository are read for clues.
	maxClueFiles = 10
	// maxClueFileBytes is the largest file read for clues. The files on the list are written by hand and small; a larger one is left out whole.
	maxClueFileBytes = 128 << 10
	// maxClueDepth is how many folders deep a file may lie, which still reaches the packages of a monorepo.
	maxClueDepth = 5
)

// clueReader is one kind of file read for clues.
type clueReader struct {
	name string
	// file matches the base name, in lower case.
	file *regexp.Regexp
	// most is how many files of the kind are read from one repository.
	most int
	read func(text string, add func(kind, value string))
	// readServices is read for a file whose clues belong to services.
	readServices func(text string, add func(kind, value, service string))
}

// clueReaders is the whole list of files whose content is read, those that say most first. No pattern matches .env, .env.local or a key file, and a file that matches none is never fetched.
var clueReaders = []clueReader{
	{"compose", regexp.MustCompile(`^(?:docker-)?compose(?:[._-][a-z0-9_-]+)?\.ya?ml$`), 4, nil, readCompose},
	{"dbt profiles", regexp.MustCompile(`^profiles\.ya?ml$`), 2, readDbtProfiles, nil},
	{"dbt project", regexp.MustCompile(`^dbt_project\.ya?ml$`), 3, readDbtProject, nil},
	{"terraform", regexp.MustCompile(`^[a-z0-9_.-]+\.tf$`), 6, readTerraform, nil},
	{"env example", regexp.MustCompile(`^(?:\.env\.(?:example|sample|template|dist)|(?:example|sample)\.env|env\.(?:example|sample|template))$`), 3, readEnvExample, nil},
	{"chart", regexp.MustCompile(`^chart\.yaml$`), 3, readChart, nil},
	{"npm", regexp.MustCompile(`^package\.json$`), 1, readPackageJSON, nil},
	{"python", regexp.MustCompile(`^(?:requirements\.txt|pyproject\.toml)$`), 1, readPython, nil},
	{"go", regexp.MustCompile(`^go\.mod$`), 1, readGoMod, nil},
	{"java", regexp.MustCompile(`^(?:pom\.xml|build\.gradle(?:\.kts)?)$`), 1, readJava, nil},
	{"ruby", regexp.MustCompile(`^gemfile$`), 1, readGemfile, nil},
	{"php", regexp.MustCompile(`^composer\.json$`), 1, readComposer, nil},
	{"rust", regexp.MustCompile(`^cargo\.toml$`), 1, readCargo, nil},
	{"dotnet", regexp.MustCompile(`^[a-z0-9_.-]+\.csproj$`), 1, readCsproj, nil},
}

// clueFileNames are files whose name alone is a clue, so none of them is read for it.
var clueFileNames = map[string]bool{
	"dbt_project.yml": true, "airflow.cfg": true, "airflow_settings.yaml": true, "great_expectations.yml": true, "dagster.yaml": true,
	"prefect.yaml": true, "superset_config.py": true, "meltano.yml": true, "serverless.yml": true, "asyncapi.yaml": true, "openapi.yaml": true,
	"openapi.json": true, "Chart.yaml": true, "metabase.db.mv.db": true,
}

// otherPeoples are folders that hold copies of other projects, tests or examples, whose files say nothing about what the owner runs.
var otherPeoples = regexp.MustCompile(`(?i)(?:^|/)(?:node_modules|vendor|third[_-]?party|site-packages|dbt_packages|dbt_modules|\.venv|venv|\.terraform|dist|build|target|tests?|__tests__|testdata|e2e|integration[_-]tests?|fixtures?|__fixtures__|mocks?|examples?|samples?|demos?|tutorials?|templates?)/`)

// notReal marks a file that sets up a test or shows an example, such as docker-compose.test.yml.
var notReal = regexp.MustCompile(`(?i)[._-](?:tests?|testing|ci|e2e|integration|example|sample)\.ya?ml$`)

// secretFile is a file whose name says that it holds secrets, which is not read whatever kind it is.
var secretFile = regexp.MustCompile(`(?i)secret|credential|passw|private`)

// dataFile is a Terraform file whose name says that it holds data stores or providers, so it is read before the rest.
var dataFile = regexp.MustCompile(`provider|version|main|database|(?:^|[_.-])db|rds|aurora|postgres|mysql|redshift|snowflake|bigquery|databricks|dynamo|s3|storage|bucket|gcs|kafka|msk|kinesis|pubsub|sqs|sns|glue|athena|data|warehouse|lake|elastic|opensearch|redis|cache`)

// pickedFile is a file to read, with the reader for it.
type pickedFile struct {
	treeEntry
	reader *clueReader
}

// seenIn is how a clue names the file: by its path, unless that holds anything another person could use to say something, then by its name alone.
func seenIn(p string) string {
	if slices.ContainsFunc(strings.Split(p, "/"), func(folder string) bool { return len(folder) > 40 }) {
		return path.Base(p)
	}
	if c := (clue{Kind: clueFile, Value: "x", SeenIn: p}); c.allowed() {
		return p
	}
	return path.Base(p)
}

// pickFiles chooses from a repository's file names what is read, and says which names are clues by themselves. Each kind of file has its turn before any has a second, the files nearest the root first, so a folder full of Terraform leaves room for the rest.
func pickFiles(entries []treeEntry) (picked []pickedFile, names []clue) {
	found := make([][]treeEntry, len(clueReaders))
	for _, e := range entries {
		// A symbolic link has another mode: what it points at is not read through it.
		if e.Type != "blob" || (e.Mode != "100644" && e.Mode != "100755") || strings.Count(e.Path, "/") > maxClueDepth || otherPeoples.MatchString(e.Path) {
			continue
		}
		base := path.Base(e.Path)
		if clueFileNames[base] && len(names) < maxClueFiles {
			names = append(names, clue{Kind: clueFile, Value: base, SeenIn: seenIn(e.Path)})
		}
		if e.Size <= 0 || e.Size > maxClueFileBytes || !objectID.MatchString(e.SHA) || notReal.MatchString(base) || secretFile.MatchString(base) {
			continue
		}
		for i := range clueReaders {
			if clueReaders[i].file.MatchString(strings.ToLower(base)) {
				found[i] = append(found[i], e)
				break
			}
		}
	}
	for i, files := range found {
		slices.SortFunc(files, func(a, b treeEntry) int {
			if clueReaders[i].name == "terraform" {
				if x, y := dataFile.MatchString(strings.ToLower(path.Base(a.Path))), dataFile.MatchString(strings.ToLower(path.Base(b.Path))); x != y {
					if x {
						return -1
					}
					return 1
				}
			}
			if d := strings.Count(a.Path, "/") - strings.Count(b.Path, "/"); d != 0 {
				return d
			}
			return strings.Compare(a.Path, b.Path)
		})
	}
	for turn := 0; len(picked) < maxClueFiles; turn++ {
		more := false
		for i := range clueReaders {
			if turn < clueReaders[i].most && turn < len(found[i]) && len(picked) < maxClueFiles {
				picked = append(picked, pickedFile{found[i][turn], &clueReaders[i]})
				more = true
			}
		}
		if !more {
			break
		}
	}
	return picked, names
}

// objectID is a git object's name, in SHA-1 or SHA-256.
var objectID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
