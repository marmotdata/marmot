//go:build unix

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/evals/seeds"
	"github.com/marmotdata/marmot/internal/evals/spend"
)

// image is the Postgres of every database here.
const image = "postgres:19-alpine"

type options struct {
	out, name string
	seeds     []string
	number    int
	day       time.Time
}

// stack is what stack.json holds.
type stack struct {
	Name   string `json:"name"`
	Day    string `json:"day"`
	Number int    `json:"number"`
	// Model is what its agents ask, or nothing
	Model string `json:"model,omitempty"`
	// Asks is the model's address, empty for the provider's own
	Asks     string `json:"asks,omitempty"`
	URL      string `json:"url"`
	Username string `json:"username"`
	Password string `json:"password"`
	// Token is an API key of the admin, who asks every question.
	Token string `json:"token"`
	// PostgresDSN is the server of Marmot's own database, where the chat suite makes one for its conversations.
	PostgresDSN string     `json:"postgres_dsn"`
	Businesses  []business `json:"businesses"`
	Containers  []string   `json:"containers"`
	PID         int        `json:"pid,omitempty"`
	Binary      string     `json:"binary"`
}

// business is one seeded database.
type business struct {
	Seed   string `json:"seed"`
	Source string `json:"source"`
	// PipelineID is the pipeline that catalogued it and answers queries.
	PipelineID string `json:"pipeline_id"`
	// ReaderDSN signs in as the user Marmot queries with, who can only read. OwnerDSN can change the data.
	ReaderDSN string `json:"reader_dsn"`
	OwnerDSN  string `json:"owner_dsn"`
}

func say(format string, args ...any) { fmt.Fprintf(os.Stderr, "[stack] "+format+"\n", args...) }

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// up brings the stack up, or takes down what it started when a part of it fails.
func up(ctx context.Context, o options) (err error) {
	root, err := repository(ctx)
	if err != nil {
		return err
	}
	loaded, err := open(root, o.seeds)
	if err != nil {
		return err
	}
	if o.out, err = filepath.Abs(o.out); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(o.out, "stack.json")); err == nil {
		return fmt.Errorf("%s already holds a stack: take it down first", o.out)
	}
	for _, dir := range []string{"truth", "vars", "plugins", "plugin-cache"} {
		if err := os.MkdirAll(filepath.Join(o.out, dir), 0o700); err != nil {
			return err
		}
	}
	_, asks := spend.Address(os.Getenv)
	s := &stack{Name: o.name, Model: os.Getenv("MARMOT_EVAL_MODEL"), Asks: asks, Day: o.day.Format(time.DateOnly), Number: o.number, Username: "admin", Password: random(16), Binary: filepath.Join(o.out, "marmot")}
	defer func() {
		if err != nil {
			say("taking down what was started")
			err = errors.Join(err, s.stop())
		}
	}()

	say("starting Postgres")
	if s.PostgresDSN, err = s.postgres(ctx, "db", "postgres"); err != nil {
		return err
	}
	truths := map[string]*seeds.Truth{}
	canary, secret := seeds.Plant()
	for _, seed := range loaded {
		b, truth, err := s.seed(ctx, seed, seeds.Options{Day: o.day, Number: o.number, Canary: canary, Secret: secret})
		if err != nil {
			return err
		}
		s.Businesses = append(s.Businesses, b)
		truths[seed.Name] = truth
		if err := errors.Join(write(filepath.Join(o.out, "truth", seed.Name+".json"), truth), write(filepath.Join(o.out, "vars", seed.Name+".json"), truth.Vars())); err != nil {
			return err
		}
	}

	say("building Marmot and its PostgreSQL plugin")
	if err := errors.Join(
		// The tag has it answer the evals as it does the assistant in its own process
		build(ctx, root, s.Binary, "./cmd/main.go", "-tags", "evalstack"),
		build(ctx, filepath.Join(root, "plugins", "postgresql"), filepath.Join(o.out, "plugins", "marmot-plugin-postgresql"), "."),
	); err != nil {
		return err
	}
	if err := s.start(ctx, o.out); err != nil {
		return err
	}
	c := &client{base: s.URL}
	if s.Token, err = c.firstSignIn(ctx, s.Username, s.Password); err != nil {
		return err
	}
	for i, seed := range loaded {
		b := &s.Businesses[i]
		catalog, err := seed.Catalog(truths[seed.Name])
		if err != nil {
			return err
		}
		say("cataloguing %s", b.Source)
		if b.PipelineID, err = c.catalogue(ctx, catalog, b.ReaderDSN); err != nil {
			return fmt.Errorf("%s: %w", seed.Name, err)
		}
		today, err := c.today(ctx, b.Source)
		if err != nil {
			return fmt.Errorf("%s: %w", seed.Name, err)
		}
		if today != s.Day {
			return fmt.Errorf("%s was seeded for %s and the database says it is %s: midnight has passed, so start again", seed.Name, s.Day, today)
		}
	}

	env := fmt.Sprintf("MARMOT_EVAL_URL=%s\nMARMOT_EVAL_TOKEN=%s\nMARMOT_TEST_POSTGRES_DSN='%s'\n", s.URL, s.Token, s.PostgresDSN)
	if err := errors.Join(os.WriteFile(filepath.Join(o.out, "stack.env"), []byte(env), 0o600), write(filepath.Join(o.out, "stack.json"), s)); err != nil {
		return err
	}
	say("Marmot is at %s; the rest is in %s", s.URL, filepath.Join(o.out, "stack.json"))
	return nil
}

// down stops the stack that out holds and removes what it built. The log, the truth and the figures stay, to read the results with.
func down(out string) error {
	path := filepath.Join(out, "stack.json")
	raw, err := os.ReadFile(path) //nolint:gosec // G304: a directory whoever runs the evals chose
	if errors.Is(err, fs.ErrNotExist) {
		say("no stack in %s", out)
		return nil
	}
	if err != nil {
		return err
	}
	var s stack
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	if err := s.stop(); err != nil {
		return err
	}
	for _, name := range []string{"stack.json", "stack.env", "marmot", "plugins", "plugin-cache"} {
		err = errors.Join(err, os.RemoveAll(filepath.Join(out, name)))
	}
	return err
}

// stop ends the server and removes the containers, and only those this stack started. It has its own time limit, since it also runs after an interrupt.
func (s *stack) stop() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// A process id may have gone to another process since, so it is stopped only while it runs this stack's own binary
	if s.PID > 0 && s.running(ctx) {
		_ = syscall.Kill(s.PID, syscall.SIGTERM)
		for i := 0; i < 40 && s.running(ctx); i++ {
			time.Sleep(250 * time.Millisecond)
		}
		if s.running(ctx) {
			_ = syscall.Kill(s.PID, syscall.SIGKILL)
		}
	}
	if len(s.Containers) == 0 {
		return nil
	}
	_, err := output(ctx, "", "docker", append([]string{"rm", "-fv"}, s.Containers...)...)
	return err
}

func (s *stack) running(ctx context.Context) bool {
	args, err := output(ctx, "", "ps", "-o", "stat=,args=", "-p", strconv.Itoa(s.PID))
	return err == nil && !strings.HasPrefix(args, "Z") && strings.Contains(args, s.Binary)
}

// repository is the root of the checkout this runs in.
func repository(ctx context.Context) (string, error) {
	mod, err := output(ctx, "", "go", "env", "GOMOD")
	if err != nil {
		return "", err
	}
	root := filepath.Dir(mod)
	if _, err := os.Stat(filepath.Join(root, "internal", "evals", "seeds")); err != nil {
		return "", fmt.Errorf("run this in a checkout of Marmot: %w", err)
	}
	return root, nil
}

// open reads the seeds in dirs, or every business of the repository when there are none.
func open(root string, dirs []string) ([]*seeds.Seed, error) {
	if len(dirs) == 0 {
		files, err := filepath.Glob(filepath.Join(root, "internal", "evals", "seeds", "*", "schema.sql"))
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			dirs = append(dirs, filepath.Dir(f))
		}
	}
	var out []*seeds.Seed
	names, sources := map[string]bool{}, map[string]bool{}
	for _, dir := range dirs {
		s, err := seeds.Open(dir)
		if err != nil {
			return nil, err
		}
		c, err := s.Catalog(nil)
		if err != nil {
			return nil, err
		}
		if names[s.Name] || sources[c.Source.Name] {
			return nil, fmt.Errorf("%s: another seed has the same name or source", dir)
		}
		names[s.Name], sources[c.Source.Name] = true, true
		out = append(out, s)
	}
	return out, nil
}

// postgres starts a container with one database, on a port of this machine only, and returns how its owner signs in.
func (s *stack) postgres(ctx context.Context, name, database string) (string, error) {
	container := s.Name + "-" + name
	password := random(16)
	s.Containers = append(s.Containers, container)
	// The password goes by the environment, since arguments show in the list of processes
	cmd := exec.CommandContext(ctx, "docker", "run", "-d", "--name", container, "--memory", "512m", "-e", "POSTGRES_PASSWORD", "-e", "POSTGRES_DB="+database, "-e", "TZ=UTC", "-p", "127.0.0.1::5432", image, "-c", "fsync=off") //nolint:gosec // G204: the name is one whoever runs the evals chose
	cmd.Env = append(os.Environ(), "POSTGRES_PASSWORD="+password)
	if b, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("starting %s: %w: %s", container, err, bytes.TrimSpace(b))
	}
	address, err := output(ctx, "", "docker", "port", container, "5432/tcp")
	if err != nil {
		return "", err
	}
	address, _, _ = strings.Cut(address, "\n")
	dsn := fmt.Sprintf("postgres://postgres:%s@%s/%s?sslmode=disable", password, address, database)
	return dsn, wait(ctx, time.Minute, container, func() error {
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			return err
		}
		return conn.Close(ctx)
	})
}

// seed fills a database of its own with a business and gives Marmot a user that can only read it.
func (s *stack) seed(ctx context.Context, seed *seeds.Seed, o seeds.Options) (business, *seeds.Truth, error) {
	c, err := seed.Catalog(nil)
	if err != nil {
		return business{}, nil, err
	}
	say("seeding %s", seed.Name)
	b := business{Seed: seed.Name, Source: c.Source.Name}
	if b.OwnerDSN, err = s.postgres(ctx, seed.Name, b.Source); err != nil {
		return b, nil, err
	}
	conn, err := pgx.Connect(ctx, b.OwnerDSN)
	if err != nil {
		return b, nil, err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	truth, err := seed.Load(ctx, conn, o)
	if err != nil {
		return b, nil, err
	}
	// The password is hexadecimal, so it needs no quoting
	password := random(16)
	if _, err := conn.PgConn().Exec(ctx, "CREATE ROLE reader LOGIN PASSWORD '"+password+"'; GRANT USAGE ON SCHEMA public TO reader; GRANT SELECT ON ALL TABLES IN SCHEMA public TO reader").ReadAll(); err != nil {
		return b, nil, err
	}
	config, err := pgx.ParseConfig(b.OwnerDSN)
	if err != nil {
		return b, nil, err
	}
	b.ReaderDSN = fmt.Sprintf("postgres://reader:%s@%s:%d/%s?sslmode=disable", password, config.Host, config.Port, b.Source)
	return b, truth, nil
}

func build(ctx context.Context, dir, to, what string, flags ...string) error {
	cmd := exec.CommandContext(ctx, "go", append(append([]string{"build"}, flags...), "-o", to, what)...) //nolint:gosec // G204: the paths and flags are this command's own
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("building %s: %w: %s", what, err, bytes.TrimSpace(b))
	}
	return nil
}

// start runs the server in a session of its own, so it outlives this command.
func (s *stack) start(ctx context.Context, out string) error {
	port, err := freePort()
	if err != nil {
		return err
	}
	db, err := pgx.ParseConfig(s.PostgresDSN)
	if err != nil {
		return err
	}
	// The server gets a database apart from the one the chat suite connects to when it makes its own
	conn, err := pgx.ConnectConfig(ctx, db)
	if err != nil {
		return err
	}
	_, err = conn.Exec(ctx, "CREATE DATABASE marmot")
	_ = conn.Close(ctx)
	if err != nil {
		return err
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	s.URL = fmt.Sprintf("http://127.0.0.1:%d", port)
	log, err := os.OpenFile(filepath.Join(out, "marmot.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // G304: a directory whoever runs the evals chose
	if err != nil {
		return err
	}
	defer log.Close()
	say("starting Marmot")
	cmd := exec.Command(s.Binary, "run") //nolint:gosec // G204: the binary built above
	cmd.Dir = out
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Env = append(os.Environ(),
		"MARMOT_SERVER_HOST=127.0.0.1", "MARMOT_SERVER_PORT="+strconv.Itoa(port), "MARMOT_SERVER_ROOT_URL="+s.URL,
		"MARMOT_SERVER_ALLOW_UNENCRYPTED=true", "MARMOT_SERVER_ENCRYPTION_KEY="+base64.StdEncoding.EncodeToString(key),
		"MARMOT_DATABASE_HOST="+db.Host, "MARMOT_DATABASE_PORT="+strconv.Itoa(int(db.Port)), "MARMOT_DATABASE_USER="+db.User, "MARMOT_DATABASE_PASSWORD="+db.Password, "MARMOT_DATABASE_NAME=marmot", "MARMOT_DATABASE_SSLMODE=disable",
		"MARMOT_PLUGINS_DIR="+filepath.Join(out, "plugins"), "MARMOT_PLUGIN_CACHE_DIR="+filepath.Join(out, "plugin-cache"), "MARMOT_PLUGINS_AUTOINSTALL=false", "MARMOT_PLUGINS_UPDATES_ENABLED=false",
		"MARMOT_AUTH_SETUP_LINK=false", "MARMOT_TELEMETRY_ENABLED=false", "MARMOT_QUERY_ENABLED=true")
	cmd.Env = append(cmd.Env, modelEnv(os.Getenv)...)
	if err := cmd.Start(); err != nil {
		return err
	}
	s.PID = cmd.Process.Pid
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	c := &client{base: s.URL}
	return wait(ctx, 2*time.Minute, "Marmot, whose log is marmot.log", func() error {
		select {
		case <-exited:
			return errStopped
		default:
			return c.do(ctx, "GET", "/readyz", nil, nil)
		}
	})
}

// modelEnv gives the server the model the evals run on, with the name of the variable that holds its key.
func modelEnv(get func(string) string) []string {
	model := get("MARMOT_EVAL_MODEL")
	if model == "" {
		return nil
	}
	protocol, base := spend.Address(get)
	context := get("MARMOT_EVAL_CONTEXT")
	if context == "" {
		context = "32768"
	}
	env := []string{"MARMOT_MODELS_NAME=eval", "MARMOT_MODELS_PROTOCOL=" + protocol, "MARMOT_MODELS_MODEL=" + model, "MARMOT_MODELS_CONTEXT_TOKENS=" + context, "MARMOT_MODELS_DEFAULTS_CHAT=eval", "MARMOT_MODELS_DEFAULTS_AGENTS=eval"}
	if base != "" {
		env = append(env, "MARMOT_MODELS_BASE_URL="+base)
	}
	if get("MARMOT_EVAL_API_KEY") != "" {
		env = append(env, "MARMOT_MODELS_API_KEY_ENV=MARMOT_EVAL_API_KEY")
	}
	return env
}

// errStopped ends a wait at once.
var errStopped = errors.New("it stopped")

// wait asks until ready says yes.
func wait(ctx context.Context, most time.Duration, what string, ready func() error) error {
	ctx, cancel := context.WithTimeout(ctx, most)
	defer cancel()
	for {
		err := ready()
		if err == nil {
			return nil
		}
		if errors.Is(err, errStopped) {
			return fmt.Errorf("%s: %w", what, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s is not ready: %w", what, err)
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func output(ctx context.Context, dir, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: the commands are this file's own
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w: %s", name, args[0], err, bytes.TrimSpace(stderr.Bytes()))
	}
	return strings.TrimSpace(string(b)), nil
}

func write(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}
