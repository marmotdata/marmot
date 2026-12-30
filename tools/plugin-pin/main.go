// Command plugin-pin pins core plugins in internal/plugin/install/core_plugins.json, writing each pin's version, digest, gallery summary and the names of its connection settings together. They come from the pinned binary itself: it is pulled by digest, asked for its metadata with --dump-metadata and deleted again.
//
//	go run ./tools/plugin-pin postgresql@0.6.2 kafka@0.5.0   pin these versions
//	go run ./tools/plugin-pin postgresql                     refresh the summary of the current pin
//	go run ./tools/plugin-pin -missing                       add the summary to every pin without one
//	go run ./tools/plugin-pin -recognises                    copy every plugins/<name>/recognises.json into its pin, which needs no network
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/recognise"
)

const manifestPath = "internal/plugin/install/core_plugins.json"

func main() {
	missing := flag.Bool("missing", false, "Summarise every pin that has no summary yet")
	all := flag.Bool("all", false, "Summarise every pin again")
	recognises := flag.Bool("recognises", false, "Copy what each plugin is recognised by from the tree and pull nothing")
	flag.Parse()

	if *recognises {
		if err := copyDeclarations(); err != nil {
			fmt.Fprintln(os.Stderr, "plugin-pin:", err)
			os.Exit(1)
		}
		return
	}
	if err := run(context.Background(), flag.Args(), *missing, *all); err != nil {
		fmt.Fprintln(os.Stderr, "plugin-pin:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, missing, all bool) error {
	manifest, err := readManifest()
	if err != nil {
		return err
	}
	targets := map[string]string{}
	for _, arg := range args {
		name, version, _ := strings.Cut(arg, "@")
		targets[name] = version
	}
	for name, pin := range manifest.Plugins {
		if all || (missing && pin.Summary == nil) {
			if _, ok := targets[name]; !ok {
				targets[name] = ""
			}
		}
	}
	if len(targets) == 0 {
		return fmt.Errorf("name the plugins to pin as name or name@version, or pass -missing or -all")
	}

	names := make([]string, 0, len(targets))
	for name := range targets {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		pin, err := resolve(ctx, manifest, name, targets[name])
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		meta, err := metadata(ctx, manifest.Registry, name, pin.Digest)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		summary, connects := install.Summarise(meta), install.ConnectsBy(meta.ConfigSpec)
		pin.Summary, pin.Connects = &summary, &connects
		if pin.Recognises, err = declaration(name); err != nil {
			return err
		}
		manifest.Plugins[name] = pin
		// Written after each plugin, so an interrupted run keeps what it finished.
		if err := writeManifest(manifest); err != nil {
			return err
		}
		fmt.Printf("%s %s %s\n", name, pin.Version, pin.Digest)
	}
	return nil
}

// resolve returns the pin for a plugin: the current one when version is empty, otherwise that version's image index by the digest the registry gives for its tag.
func resolve(ctx context.Context, manifest *install.Manifest, name, version string) (install.ManifestPlugin, error) {
	current, ok := manifest.Plugins[name]
	if version == "" || version == current.Version {
		if !ok {
			return install.ManifestPlugin{}, fmt.Errorf("not pinned yet; give a version as %s@<version>", name)
		}
		return current, nil
	}
	repo, err := install.Repository(manifest.Registry+"/"+name, false)
	if err != nil {
		return install.ManifestPlugin{}, err
	}
	desc, err := repo.Resolve(ctx, version)
	if err != nil {
		return install.ManifestPlugin{}, fmt.Errorf("resolving %s: %w", version, err)
	}
	return install.ManifestPlugin{Version: version, Digest: desc.Digest.String()}, nil
}

// metadata pulls the binary for this platform by digest, asks it for its metadata and deletes it again.
func metadata(ctx context.Context, registry, name, digest string) (pluginsdk.Meta, error) {
	dir, err := os.MkdirTemp("", "plugin-pin-")
	if err != nil {
		return pluginsdk.Meta{}, err
	}
	defer os.RemoveAll(dir)

	repo, err := install.Repository(registry+"/"+name, false)
	if err != nil {
		return pluginsdk.Meta{}, err
	}
	binary := filepath.Join(dir, "marmot-plugin-"+name)
	if err := install.PullBinary(ctx, repo, digest, binary); err != nil {
		return pluginsdk.Meta{}, err
	}

	runCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(runCtx, binary, pluginsdk.DumpMetadataFlag) //nolint:gosec // G204: a binary pulled by the digest being pinned
	cmd.Stdout = &out
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return pluginsdk.Meta{}, fmt.Errorf("dumping metadata: %w", err)
	}
	var meta pluginsdk.Meta
	if err := json.Unmarshal(out.Bytes(), &meta); err != nil {
		return pluginsdk.Meta{}, fmt.Errorf("reading metadata: %w", err)
	}
	if meta.ID != name {
		return pluginsdk.Meta{}, fmt.Errorf("the binary reports id %q", meta.ID)
	}
	return meta, nil
}

// declaration reads what a plugin is recognised by from the tree, or nil where it says nothing.
func declaration(name string) (*recognise.Declaration, error) {
	path := filepath.Join("plugins", name, "recognises.json")
	data, err := os.ReadFile(path) //nolint:gosec // G304: a tracked file of a pinned plugin
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d, err := recognise.Parse(name, data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return d, nil
}

func copyDeclarations() error {
	manifest, err := readManifest()
	if err != nil {
		return err
	}
	for name, pin := range manifest.Plugins {
		if pin.Recognises, err = declaration(name); err != nil {
			return err
		}
		manifest.Plugins[name] = pin
	}
	return writeManifest(manifest)
}

func readManifest() (*install.Manifest, error) {
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("run from the repository root: %w", err)
	}
	var m install.Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

func writeManifest(m *install.Manifest) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		return err
	}
	return os.WriteFile(manifestPath, buf.Bytes(), 0o644) //nolint:gosec // G306: a tracked source file
}
