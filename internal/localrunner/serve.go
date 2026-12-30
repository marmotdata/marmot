package localrunner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/pluginfiles"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// ToolHost runs tools and triggers on plugin processes. The command that runs the child builds it, since only the serving process may.
type ToolHost interface {
	pluginserve.PluginTools
	pluginserve.TriggerWatcher
}

// Serve is the child: it reads what to serve from its standard input, serves it until it is asked to stop, lets what is running finish unless it is asked again, and reports to the server on its standard output. It ends at once, with every plugin it started, when its standard input closes, which is how it learns that the server is gone.
func Serve(newHost func() (host ToolHost, querier pluginserve.Querier, stop func())) error {
	// Before a plugin is started, which gets the same limit
	if err := noCoreDumps(); err != nil {
		return err
	}
	in, out := os.Stdin, os.Stdout
	// Plugins inherit these variables, and neither pipe is theirs: one ends this process when it closes and the other is read as reports.
	null, err := os.Open(os.DevNull)
	if err != nil {
		return err
	}
	os.Stdin, os.Stdout = null, os.Stderr

	ctx, cutOff, release := pluginserve.StopSignals(context.Background())
	defer release()
	// Once the server is gone, writing a report or a log line would otherwise end this process before it can end its plugins.
	broken := make(chan os.Signal, 1)
	signal.Notify(broken, syscall.SIGPIPE)
	defer signal.Stop(broken)

	f, err := readFrame(in)
	if err != nil {
		return err
	}
	// Unguarded: it ends this process, the local runner's own, either way
	go func() {
		// Marmot writes nothing after the frame, so whatever this returns means it is gone or is not Marmot.
		var b [1]byte
		_, _ = in.Read(b[:])
		log.Warn().Msg("Marmot has gone away; stopping")
		plugin.RemoveInheritedSockets()
		killOwnGroup()
		os.Exit(1)
	}()
	if level, err := zerolog.ParseLevel(f.LogLevel); err == nil && f.LogLevel != "" {
		zerolog.SetGlobalLevel(level)
	}

	reports := newReporter(out)
	defer reports.close()
	err = serveFrame(ctx, cutOff, f, reports, newHost)
	switch {
	case errors.Is(err, pluginserve.ErrLocalPolicy):
		reports.send(report{Event: reportPolicyInvalid, Message: err.Error()})
	case err != nil:
		reports.send(report{Event: reportFailed, Message: err.Error()})
	}
	return err
}

// applySettings gives this process the server's settings that plugins are run by. It is handed none of the MARMOT_ variables, so each of them has to be in the frame; variables of other names, such as those for a proxy or certificates, it inherits.
func (f *frame) applySettings() {
	plugin.UseDirs(f.PluginsDir, f.PluginCacheDir)
	plugin.SetFileGuard(pluginfiles.Policy{Allowed: f.AllowedFilePaths, Denied: f.DeniedFilePaths}.CheckConfig)
}

func serveFrame(ctx context.Context, cutOff <-chan struct{}, f *frame, reports *reporter, newHost func() (ToolHost, pluginserve.Querier, func())) error {
	f.applySettings()
	if err := checkOwn(f.PolicyFile); err != nil {
		return fmt.Errorf("%w: %v", pluginserve.ErrLocalPolicy, err)
	}
	policyFile, err := pluginserve.LoadLocalPolicy(f.PolicyFile)
	if err != nil {
		return err
	}
	host, querier, stopHost := newHost()
	defer stopHost()

	var sources []pluginserve.LocalSource
	var enabled []pluginserve.LocalPolicySource
	loaded := map[string]error{}
	for _, p := range f.Pipelines {
		problem := func(err error) {
			msg := pluginserve.Redactor(pluginserve.LocalSource{PluginID: p.PluginID, Config: p.Config})(err.Error())
			log.Warn().Str("error", msg).Str("pipeline", p.Name).Msg("A pipeline's tools are not available")
			reports.send(report{Event: reportProblem, Pipeline: p.Name, Message: msg})
		}
		if _, tried := loaded[p.PluginID]; !tried {
			loaded[p.PluginID] = plugin.LoadPinnedBinary(p.PluginID, plugin.Binary{Path: p.PluginPath, SHA256: p.PluginSHA256})
		}
		if err := loaded[p.PluginID]; err != nil {
			problem(fmt.Errorf("its plugin %s did not start: %w", p.PluginID, err))
			continue
		}
		entry, err := plugin.GetRegistry().Get(p.PluginID)
		if err != nil {
			problem(err)
			continue
		}
		binding, err := pluginserve.NewBinding(f.BindingKey, p.ID, p.PluginID, p.Config)
		if err != nil {
			problem(err)
			continue
		}
		var specs []pluginsdk.ToolSpec
		if entry.Meta.SupportsTools {
			if specs, err = host.ToolManifest(ctx, p.PluginID); err != nil {
				problem(err)
				continue
			}
		}
		for _, tool := range p.Tools {
			if !slices.ContainsFunc(specs, func(s pluginsdk.ToolSpec) bool { return s.Name == tool }) {
				problem(fmt.Errorf("its plugin no longer has a tool called %q", tool))
			}
		}
		enabled = append(enabled, pluginserve.LocalPolicySource{Name: p.Name, FormerNames: p.FormerNames, Tools: p.Tools, Triggers: triggersFor(p, entry.Meta.Triggers, problem), Specs: specs})
		sources = append(sources, pluginserve.LocalSource{Name: p.Name, PluginID: p.PluginID, Config: p.Config, Binding: binding})
	}
	if len(sources) == 0 {
		return errors.New("none of the pipelines with tools on can be served")
	}
	policy, err := policyFile.Effective(f.Tier3Approvals, enabled)
	if err != nil {
		return err
	}

	auditLog, err := openAudit(f.Audit, reports)
	if err != nil {
		return err
	}
	defer func() { _ = auditLog.Close() }()

	return pluginserve.Serve(ctx, pluginserve.ServeOptions{
		Host:           "127.0.0.1",
		Sources:        sources,
		Enrol:          enrolWith(f.EnrolURL, f.EnrolCertSHA256, f.APIKey),
		Querier:        querier,
		CAFingerprints: f.CAFingerprints,
		Policy:         policy,
		AuditLog:       auditLog,
		AllowTools:     true,
		PluginTools:    host,
		Watcher:        host,
		MintIdentity:   mintWith(f.IdentityURL, f.EnrolCertSHA256, f.APIKey),
		MintConnection: connectWith(f.ConnectionURL, f.EnrolCertSHA256, f.APIKey),
		SpentIn:        f.Audit.SpentIn,
		ApprovedAfter:  f.Audit.ApprovedAfter,
		Drain:          restartDrain,
		CutOff:         cutOff,
		OnConnection: func(connected bool) {
			event := reportDisconnected
			if connected {
				event = reportConnected
			}
			reports.send(report{Event: event})
		},
		OnTriggerRefused: func(source, trigger string, err error) {
			reports.send(report{Event: reportProblem, Pipeline: source, Message: fmt.Sprintf("trigger %q cannot run: %v", trigger, err)})
		},
		OnWatch: func(source, trigger string, err error) {
			rep := report{Event: reportWatch, Pipeline: source, Trigger: trigger}
			switch {
			case errors.Is(err, io.EOF):
				rep.Message = "the plugin stopped watching"
			case err != nil:
				rep.Message = status.Convert(err).Message()
			}
			reports.send(rep)
		},
	})
}

// triggersFor turns the triggers switched on into the policy's, leaving out any the plugin no longer has or whose parameters it no longer takes, so one of them never stops the rest.
func triggersFor(p pipeline, specs []pluginsdk.TriggerSpec, problem func(error)) map[string]pluginserve.TriggerPolicy {
	out := map[string]pluginserve.TriggerPolicy{}
	for name, t := range p.Triggers {
		i := slices.IndexFunc(specs, func(s pluginsdk.TriggerSpec) bool { return s.Name == name })
		if i < 0 {
			problem(fmt.Errorf("its plugin no longer has a trigger called %q", name))
			continue
		}
		if err := pluginsdk.ValidateTriggerParams(specs[i], t.Params); err != nil {
			problem(fmt.Errorf("trigger %q: %w", name, err))
			continue
		}
		cooldown, err := t.CooldownDuration()
		if err != nil {
			problem(fmt.Errorf("trigger %q: %w", name, err))
			continue
		}
		out[name] = pluginserve.TriggerPolicy{Params: t.Params, Cooldown: cooldown}
	}
	return out
}

// openAudit opens the audit file, starting a new one with a line that says which file it follows from, and reports its head as it grows.
func openAudit(a auditFrame, reports *reporter) (*pluginserve.AuditLog, error) {
	info, err := os.Stat(a.Path)
	fresh := err != nil || info.Size() == 0
	auditLog, err := pluginserve.OpenAuditLog(a.Path)
	if err != nil {
		return nil, err
	}
	auditLog.OnAppend(reports.auditHead)
	if fresh {
		if err := auditLog.Append(pluginserve.AuditEntry{Time: time.Now().UTC(), Event: pluginserve.AuditChainStart, Policy: "not applied", PrevFile: a.PrevFile, PrevHead: a.PrevHead}); err != nil {
			_ = auditLog.Close()
			return nil, err
		}
	}
	return auditLog, nil
}

// reporter writes reports to the server. Audit heads are written by a goroutine that keeps only the latest, so a server slow to read never holds up a tool.
type reporter struct {
	mu  sync.Mutex
	out io.Writer

	headMu sync.Mutex
	head   string
	n      int64
	sent   int64
	closed bool
	wake   chan struct{}
	done   chan struct{}
}

func newReporter(out io.Writer) *reporter {
	r := &reporter{out: out, wake: make(chan struct{}, 1), done: make(chan struct{})}
	// Unguarded: this is the local runner's own process, which Marmot starts again
	go func() {
		defer close(r.done)
		for range r.wake {
			r.flushHead()
		}
	}()
	return r
}

// maxReportText bounds the text of a report, which can quote a plugin or a file.
const maxReportText = 4 << 10

func (r *reporter) send(rep report) {
	if len(rep.Message) > maxReportText {
		rep.Message = strings.ToValidUTF8(rep.Message[:maxReportText], "") + "..."
	}
	data, err := json.Marshal(rep)
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, _ = r.out.Write(append(data, '\n'))
}

// auditHead notes a new line in the audit log.
func (r *reporter) auditHead(head string) {
	r.headMu.Lock()
	defer r.headMu.Unlock()
	if r.closed {
		return
	}
	r.head = head
	r.n++
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *reporter) flushHead() {
	r.headMu.Lock()
	head, n := r.head, r.n
	changed := n > r.sent
	r.sent = n
	r.headMu.Unlock()
	if changed {
		r.send(report{Event: reportAudit, Head: head, Lines: n})
	}
}

// close sends the last head.
func (r *reporter) close() {
	r.headMu.Lock()
	r.closed = true
	close(r.wake)
	r.headMu.Unlock()
	<-r.done
	r.flushHead()
}
