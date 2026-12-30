package localrunner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/plugin"
)

// maxReportLine bounds one line of what the child writes.
const maxReportLine = 256 << 10

// child is a running local runner.
type child interface {
	// Kill ends it and everything it started at once.
	Kill()
	// Stop asks it to take nothing new and end once what it is doing is done, which it is given as long as a tool may take for. Once ctx ends it has only shutdownDrain left. Whatever is left of it is killed.
	Stop(ctx context.Context)
	// Done is closed once it and everything it started are gone.
	Done() <-chan struct{}
}

// starter starts a child on f and passes on what it reports, in order, until Done is closed.
type starter func(f *frame, onReport func(report)) (child, error)

// Command is how the server starts itself as the local runner.
func Command() (*exec.Cmd, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("finding Marmot's own binary: %w", err)
	}
	if runtime.GOOS == "linux" {
		// The very binary that is running, even once an upgrade has replaced it on disk.
		self = "/proc/self/exe"
	}
	return exec.Command(self, "ingest", CommandName), nil //nolint:gosec // G204: this very binary, with fixed arguments
}

// CommandName is the hidden command, under ingest, that the child runs as.
const CommandName = "local-runner"

type process struct {
	cmd *exec.Cmd
	// pipe is the write end of the child's standard input. It is held open, unused, for as long as this process lives: the child exits when it closes, which is how it ends with the server on every system.
	pipe *os.File
	done chan struct{}
	// sockets is where its plugins make theirs, removed once they are gone.
	sockets *plugin.SocketDir

	mu     sync.Mutex
	reaped bool
}

// startProcess starts the child in a process group of its own, so killing the group also ends every plugin it started, and gives it f over its standard input. What it writes to its log is relayed without its pipelines' credentials and the tokens minted for it.
func startProcess(command func() (*exec.Cmd, error), minted *mintedTokens) starter {
	return func(f *frame, onReport func(report)) (child, error) {
		cmd, err := command()
		if err != nil {
			return nil, err
		}
		var files []*os.File
		closeAll := func() {
			for _, file := range files {
				_ = file.Close()
			}
		}
		pipe := func() (r, w *os.File) {
			if err != nil {
				return nil, nil
			}
			if r, w, err = os.Pipe(); err == nil {
				files = append(files, r, w)
			}
			return r, w
		}
		inR, inW := pipe()
		outR, outW := pipe()
		errR, errW := pipe()
		if err != nil {
			closeAll()
			return nil, fmt.Errorf("opening pipes to the local runner: %w", err)
		}
		// Files rather than writers, so waiting for the child does not wait for whoever else holds its output.
		cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
		if cmd.Env == nil {
			cmd.Env = os.Environ()
		}
		cmd.Env = withoutCrashDumps(plugin.EnvForPlugins(cmd.Env))
		sockets, err := plugin.NewSocketDir()
		if err != nil {
			closeAll()
			return nil, shownError{err}
		}
		if sockets != nil {
			cmd.Env = append(cmd.Env, plugin.SocketDirEnv+"="+sockets.Path)
		}
		ownGroup(cmd)
		if err := cmd.Start(); err != nil {
			closeAll()
			sockets.Remove()
			return nil, fmt.Errorf("starting the local runner: %w", err)
		}
		_, _, _ = inR.Close(), outW.Close(), errW.Close()

		p := &process{cmd: cmd, pipe: inW, sockets: sockets, done: make(chan struct{})}
		var readers sync.WaitGroup
		readers.Add(2)
		// A child that nobody listens to would wait for ever, so it ends and is started again
		go func() {
			defer readers.Done()
			defer fault.Caught(nil, "Reading what the local runner reports failed", p.Kill)
			readReports(outR, onReport)
		}()
		go func() {
			defer readers.Done()
			defer fault.Caught(nil, "Reading the local runner's log failed", p.Kill)
			credentials := f.redactor()
			relayLogs(errR, func(s string) string { return credentials(minted.clean(s)) })
		}()
		go func() {
			defer fault.Caught(nil, "Could not tell the local runner what to serve", p.Kill)
			if err := writeFrame(inW, f); err != nil {
				log.Error().Err(err).Msg("Could not tell the local runner what to serve")
				p.Kill()
			}
		}()
		// Unguarded: it only waits for the child and closes its files
		go p.wait(&readers, outR, errR)
		return p, nil
	}
}

// withoutCrashDumps drops GOTRACEBACK, which can have a plugin that panics write out the memory of every goroutine or a core file. The child passes its environment on to its plugins.
func withoutCrashDumps(env []string) []string {
	return slices.DeleteFunc(env, func(kv string) bool { return strings.HasPrefix(strings.ToUpper(kv), "GOTRACEBACK=") })
}

// wait reaps the child, ends whatever it left behind and closes Done once its output is read.
func (p *process) wait(readers *sync.WaitGroup, outputs ...*os.File) {
	_ = p.cmd.Wait()
	p.mu.Lock()
	// A child that was killed could not stop its plugins, and they are still in its group.
	killGroup(p.cmd.Process.Pid)
	p.reaped = true
	p.mu.Unlock()
	p.sockets.Remove()
	_ = p.pipe.Close()

	read := make(chan struct{})
	go func() { readers.Wait(); close(read) }()
	select {
	case <-read:
	case <-time.After(2 * time.Second):
	}
	for _, f := range outputs {
		_ = f.Close()
	}
	<-read
	close(p.done)
}

func (p *process) Kill() {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Once it is reaped its pid may belong to something else.
	if !p.reaped {
		killGroup(p.cmd.Process.Pid)
		_ = p.cmd.Process.Kill()
	}
}

func (p *process) Stop(ctx context.Context) {
	p.ask()
	if p.endsWithin(ctx, restartDrain) {
		return
	}
	if ctx.Err() != nil && p.endsWithin(context.Background(), shutdownDrain) {
		return
	}
	// Asked again it cuts off what is still running, which leaves it time to end its plugins and write down what became of them.
	p.ask()
	if !p.endsWithin(context.Background(), killAfter) {
		p.Kill()
		<-p.done
	}
}

func (p *process) ask() {
	if err := askToStop(p.cmd.Process); err != nil && !errors.Is(err, os.ErrProcessDone) {
		p.Kill()
	}
}

// endsWithin reports whether the child ends within d and before ctx does.
func (p *process) endsWithin(ctx context.Context, d time.Duration) bool {
	limit := time.NewTimer(d)
	defer limit.Stop()
	select {
	case <-p.done:
		return true
	case <-ctx.Done():
	case <-limit.C:
	}
	return false
}

func (p *process) Done() <-chan struct{} { return p.done }

// eachLine calls f with each line of r until it ends. A line over maxReportLine is dropped and the ones after it still read, so one of them never silences the rest.
func eachLine(r io.Reader, f func(line []byte)) {
	in := bufio.NewReaderSize(r, 4096)
	var line []byte
	tooLong := false
	for {
		part, err := in.ReadSlice('\n')
		if !tooLong {
			line = append(line, part...)
			tooLong = len(line) > maxReportLine
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		switch text := bytes.TrimRight(line, "\r\n"); {
		case tooLong:
			log.Warn().Str("component", "local-runner").Msg("The local runner wrote a line too long to read; left it out")
		case len(text) > 0:
			func() {
				defer fault.Caught(fault.About{"component": "local-runner"}, "Reading what the local runner wrote failed")
				f(text)
			}()
		}
		line, tooLong = line[:0], false
		if err != nil {
			return
		}
	}
}

func readReports(r io.Reader, onReport func(report)) {
	eachLine(r, func(line []byte) {
		var rep report
		if err := json.Unmarshal(line, &rep); err != nil {
			log.Warn().Str("component", "local-runner").Msg("The local runner wrote something that is not a report")
			return
		}
		onReport(rep)
	})
}

// relayLogs writes the child's log lines to the server's own log, keeping their level and fields. Its plugins write there too, so credentials are taken out.
func relayLogs(r io.Reader, redact func(string) string) {
	eachLine(r, func(line []byte) {
		var fields map[string]any
		if err := json.Unmarshal(line, &fields); err != nil || fields == nil {
			log.Info().Str("component", "local-runner").Msg(redact(string(line)))
			return
		}
		name, _ := fields[zerolog.LevelFieldName].(string)
		level, err := zerolog.ParseLevel(name)
		if err != nil || level == zerolog.NoLevel || level >= zerolog.FatalLevel {
			level = zerolog.ErrorLevel
		}
		message, _ := fields[zerolog.MessageFieldName].(string)
		for _, own := range []string{zerolog.LevelFieldName, zerolog.MessageFieldName, zerolog.TimestampFieldName, "component"} {
			delete(fields, own)
		}
		for k, v := range fields {
			switch v := v.(type) {
			case string:
				fields[k] = redact(v)
			case []any, map[string]any:
				if data, err := json.Marshal(v); err == nil {
					fields[k] = redact(string(data))
				}
			}
		}
		log.WithLevel(level).Str("component", "local-runner").Fields(fields).Msg(redact(message))
	})
}
