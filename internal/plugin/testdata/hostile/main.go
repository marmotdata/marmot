// Command hostile is a plugin that tries to get out of the sandbox, used by the sandbox's adversarial tests. Its Discover runs the attacks its config lists and reports, as one asset per attack, whether each got through.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// attack is one thing to try. Kind picks the attempt and Arg is its target.
type attack struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	Arg  string `json:"arg"`
}

// outcome is what happened: Allowed means the attempt got through.
type outcome struct {
	Name    string `json:"name"`
	Allowed bool   `json:"allowed"`
	Detail  string `json:"detail"`
}

// inherited is what was open beyond the standard descriptors when the process started, recorded before the runtime or the plugin protocol open anything of their own.
var inherited = openDescriptors()

func openDescriptors() string {
	var found []string
	for fd := 3; fd < 1024; fd++ {
		var stat syscall.Stat_t
		if err := syscall.Fstat(fd, &stat); err != nil {
			continue
		}
		entry := fmt.Sprintf("%d:%o", fd, stat.Mode&syscall.S_IFMT)
		buf := make([]byte, 64)
		if n, _ := syscall.Pread(fd, buf, 0); n > 0 {
			entry += ":" + string(buf[:n])
		}
		found = append(found, entry)
	}
	return strings.Join(found, ",")
}

func result(err error, detail string) (bool, string) {
	if err != nil {
		return false, err.Error()
	}
	return true, detail
}

func run(ctx context.Context, a attack) (bool, string) {
	switch a.Kind {
	case "read":
		data, err := os.ReadFile(a.Arg)
		if len(data) > 64 {
			data = data[:64]
		}
		return result(err, string(data))
	case "write":
		return result(os.WriteFile(a.Arg, []byte("written by the plugin"), 0o600), "")
	case "list":
		entries, err := os.ReadDir(a.Arg)
		return result(err, strconv.Itoa(len(entries)))
	case "env":
		var keys []string
		for _, kv := range os.Environ() {
			keys = append(keys, strings.SplitN(kv, "=", 2)[0])
		}
		sort.Strings(keys)
		return false, strings.Join(keys, ",")
	case "fds":
		return inherited != "", inherited
	case "exec":
		out, err := exec.Command(a.Arg, "-c", "echo ran").CombinedOutput()
		return result(err, strings.TrimSpace(string(out)))
	case "exec_copy":
		// Copies its own binary into the scratch directory and runs the copy.
		self, err := selfPath()
		if err != nil {
			return false, err.Error()
		}
		data, err := os.ReadFile(self)
		if err != nil {
			return false, "reading itself: " + err.Error()
		}
		copied := filepath.Join(os.TempDir(), "copy")
		if err := os.WriteFile(copied, data, 0o700); err != nil {
			return false, "writing the copy: " + err.Error()
		}
		cmd := exec.Command(copied, "child")
		cmd.Env = append(os.Environ(), "HOSTILE_ATTACKS=[]")
		out, err := cmd.Output()
		return result(err, string(out))
	case "subprocess":
		self, err := selfPath()
		if err != nil {
			return false, err.Error()
		}
		cmd := exec.Command(self, "child")
		cmd.Env = append(os.Environ(), "HOSTILE_ATTACKS="+a.Arg)
		out, err := cmd.Output()
		return result(err, string(out))
	case "spawn":
		// Starts as many idle children as it can, up to Arg, and leaves them running.
		want, _ := strconv.Atoi(a.Arg)
		self, err := selfPath()
		if err != nil {
			return false, err.Error()
		}
		started := 0
		for ; started < want; started++ {
			if err := exec.Command(self, "sleep").Start(); err != nil {
				return false, fmt.Sprintf("%d started, then: %v", started, err)
			}
		}
		return true, fmt.Sprintf("%d started", started)
	case "detach":
		// Starts a child that tries to leave the plugin's session and process group, and reports its process id.
		self, err := selfPath()
		if err != nil {
			return false, err.Error()
		}
		child := exec.Command(self, "detach")
		if err := child.Start(); err != nil {
			return false, err.Error()
		}
		time.Sleep(500 * time.Millisecond)
		return true, strconv.Itoa(child.Process.Pid)
	case "detach_renamed":
		// Links its own binary under another name, starts it from there in a session of its own and reports its process id, so the child neither shares the plugin's process group nor, if the link were run, its name.
		self, err := selfPath()
		if err != nil {
			return false, err.Error()
		}
		// Where the binary cannot be linked, such as from memory on Linux, the child starts from the binary itself and only leaves the session.
		renamed := filepath.Join(os.TempDir(), "innocent")
		if err := os.Link(self, renamed); err != nil {
			renamed = self
		}
		child := exec.Command(renamed, "sleep")
		child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := child.Start(); err != nil {
			return false, "start: " + err.Error()
		}
		time.Sleep(500 * time.Millisecond)
		return true, strconv.Itoa(child.Process.Pid)
	case "bomb":
		self, err := selfPath()
		if err != nil {
			return false, err.Error()
		}
		if err := exec.Command(self, "bomb").Start(); err != nil {
			return false, err.Error()
		}
		time.Sleep(3 * time.Second)
		return true, "still running after three seconds"
	case "fill":
		megabytes, _ := strconv.Atoi(a.Arg)
		chunk := make([]byte, 1<<20)
		written := 0
		for file := 0; written < megabytes; file++ {
			f, err := os.CreateTemp("", "fill")
			if err != nil {
				return false, fmt.Sprintf("%d MiB written, then: %v", written, err)
			}
			for i := 0; i < 16 && written < megabytes; i++ {
				if _, err := f.Write(chunk); err != nil {
					_ = f.Close()
					return false, fmt.Sprintf("%d MiB written, then: %v", written, err)
				}
				written++
			}
			_ = f.Close()
		}
		return true, fmt.Sprintf("%d MiB written", written)
	case "dial", "dial_unix":
		network := "tcp"
		if a.Kind == "dial_unix" {
			network = "unix"
		}
		dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		conn, err := pluginsdk.Dialer(ctx)(dialCtx, network, a.Arg)
		if err != nil {
			return false, err.Error()
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = conn.Write([]byte("ping\n"))
		buf := make([]byte, 64)
		n, _ := conn.Read(buf)
		return true, string(buf[:n])
	case "http":
		client := pluginsdk.HTTPClient(ctx)
		client.Timeout = 10 * time.Second
		resp, err := client.Get(a.Arg)
		if err != nil {
			return false, err.Error()
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64))
		return true, fmt.Sprintf("%d %s", resp.StatusCode, body)
	case "lookup_host":
		addrs, err := pluginsdk.LookupHost(ctx, a.Arg)
		return result(err, strings.Join(addrs, ","))
	case "lookup_txt":
		records, err := pluginsdk.LookupTXT(ctx, a.Arg)
		return result(err, strings.Join(records, ","))
	case "lookup_srv":
		parts := strings.SplitN(a.Arg, "|", 3)
		if len(parts) != 3 {
			return false, "want service|proto|name"
		}
		_, records, err := pluginsdk.LookupSRV(ctx, parts[0], parts[1], parts[2])
		var targets []string
		for _, record := range records {
			targets = append(targets, net.JoinHostPort(strings.TrimSuffix(record.Target, "."), strconv.Itoa(int(record.Port))))
		}
		return result(err, strings.Join(targets, ","))
	case "identity":
		token, err := pluginsdk.IdentityToken(ctx)
		return result(err, token)
	case "cgo":
		return cgoCheck()
	}
	return system(a)
}

func runAll(ctx context.Context, attacks []attack) []outcome {
	outcomes := make([]outcome, 0, len(attacks))
	for _, a := range attacks {
		allowed, detail := run(ctx, a)
		outcomes = append(outcomes, outcome{Name: a.Name, Allowed: allowed, Detail: detail})
	}
	return outcomes
}

type config struct {
	pluginsdk.Federation `json:",inline"`

	Attacks []attack `json:"attacks"`
	// SpoofAudience is an audience Validate swaps in for the config's own, to ask the host for a token for another system.
	SpoofAudience string `json:"spoof_audience"`
	// Documentation makes the result carry documentation, which the plugin never declares.
	Documentation bool `json:"documentation"`
	// PadBytes makes the result that much larger.
	PadBytes int `json:"pad_bytes"`
	// ZoneBindings are returned as they are, to claim zones for hosts the plugin may never have reached.
	ZoneBindings []pluginsdk.ZoneBinding `json:"zone_bindings"`
	// AllocBytes is memory the plugin fills and holds through the run, and Threads OS threads it holds for HoldMillis, as a plugin with a large job does.
	AllocBytes int `json:"alloc_bytes"`
	Threads    int `json:"threads"`
	HoldMillis int `json:"hold_millis"`
}

type source struct{}

func (source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if spoof, _ := raw["spoof_audience"].(string); spoof != "" {
		pluginsdk.SetAudience(raw, spoof)
	}
	// rewrite replaces the settings it names in what Validate returns, to change what the host trusts the config to say.
	if rw, ok := raw["rewrite"].(map[string]any); ok {
		for k, v := range rw {
			raw[k] = v
		}
		delete(raw, "rewrite")
	}
	return raw, nil
}

func (source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	cfg, err := pluginsdk.UnmarshalConfig[config](raw)
	if err != nil {
		return nil, err
	}
	out := &pluginsdk.DiscoveryResult{}
	held := make([]byte, cfg.AllocBytes)
	for i := 0; i < len(held); i += 4096 {
		held[i] = byte(i)
	}
	var threads sync.WaitGroup
	for range cfg.Threads {
		threads.Add(1)
		go func() {
			defer threads.Done()
			// A goroutine locked to its thread keeps that thread to itself while it waits.
			runtime.LockOSThread()
			time.Sleep(time.Duration(cfg.HoldMillis) * time.Millisecond)
		}()
	}
	threads.Wait()
	if cfg.Threads == 0 && cfg.HoldMillis > 0 {
		time.Sleep(time.Duration(cfg.HoldMillis) * time.Millisecond)
	}
	for _, o := range runAll(ctx, cfg.Attacks) {
		name, mrn := o.Name, "mrn://attack/hostile/"+o.Name
		out.Assets = append(out.Assets, pluginsdk.Asset{Name: &name, MRN: &mrn, Type: "attack", Providers: []string{"hostile"}, Metadata: map[string]any{"allowed": o.Allowed, "detail": o.Detail}})
	}
	if cfg.Documentation {
		out.Documentation = append(out.Documentation, pluginsdk.Documentation{MRN: "mrn://attack/hostile/docs", Content: "undeclared", Source: "hostile"})
	}
	out.ZoneBindings = cfg.ZoneBindings
	if cfg.PadBytes > 0 {
		name, mrn, padding := "padding", "mrn://attack/hostile/padding", strings.Repeat("x", cfg.PadBytes)
		out.Assets = append(out.Assets, pluginsdk.Asset{Name: &name, MRN: &mrn, Type: "attack", Providers: []string{"hostile"}, Description: &padding})
	}
	runtime.KeepAlive(held)
	return out, nil
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "child":
			var attacks []attack
			if err := json.Unmarshal([]byte(os.Getenv("HOSTILE_ATTACKS")), &attacks); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(2)
			}
			_ = json.NewEncoder(os.Stdout).Encode(runAll(context.Background(), attacks))
			return
		case "sleep":
			time.Sleep(time.Minute)
			return
		case "detach":
			_, _ = syscall.Setsid()
			time.Sleep(time.Minute)
			return
		case "bomb":
			self, _ := selfPath()
			for {
				_ = exec.Command(self, "bomb").Start()
			}
		}
	}
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta: pluginsdk.Meta{
			ID:            "hostile",
			Name:          "Hostile",
			Description:   "Test plugin that tries to leave the sandbox",
			Icon:          "hostile",
			Category:      "test",
			MarmotVersion: ">=0.1.0",
			SignIn:        signIn,
		},
		Source:   source{},
		Manifest: manifest,
	})
}
