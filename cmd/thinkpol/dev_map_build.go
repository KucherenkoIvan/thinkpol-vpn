package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/devmap"
)

func init() {
	register(command{
		path:    "dev map build",
		args:    "[-keys dir] [-out file] [-version n] [-force] <spec.yaml>",
		summary: "development tooling: build and sign a map from a spec (format: dev map spec)",
		run:     runDevMapBuild,
	})
}

func runDevMapBuild(_ context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("dev map build", flag.ContinueOnError)
	var o devmap.BuildOptions
	fs.StringVar(&o.KeysDir, "keys", "keys", "key directory: space.key, space.pub and <name>.pub for every node; the maps' link secrets are kept there too")
	fs.StringVar(&o.Out, "out", "map.bin", "file to write the signed map to")
	fs.Uint64Var(&o.Version, "version", 0, "map version (default: the current Unix time, or one past the map in -out if that is higher)")
	fs.BoolVar(&o.AllowCutOff, "force", false, "build the map even if it cuts nodes off from the network: they need it by hand")
	_, err := buildMap(e, fs, &o, args)
	return err
}

// buildMap is what dev map build and dev map rotate share.
func buildMap(e env, fs *flag.FlagSet, o *devmap.BuildOptions, args []string) (*devmap.Spec, error) {
	if err := parseFlags(fs, e, args); err != nil {
		return nil, err
	}
	if fs.NArg() != 1 {
		return nil, errUsage
	}
	data, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		return nil, input(err)
	}
	spec, err := devmap.ParseSpec(fs.Arg(0), data, os.LookupEnv)
	if err != nil {
		return nil, err
	}
	if err := devmap.ReadLists(spec, os.ReadFile); err != nil {
		return nil, err
	}
	keys, err := devmap.LoadKeys(o.KeysDir, spec)
	if err != nil {
		return nil, inputAt(err, nil, []string{o.KeysDir})
	}
	o.Now = time.Now()
	b, err := devmap.BuildFile(spec, keys, *o)
	if err != nil {
		return nil, inputAt(err, []string{o.Out}, []string{o.KeysDir})
	}
	msg := fmt.Sprintf("map version %d of space %v: %d nodes, %d bytes, written to %s\n", b.Version, keys.Space, len(spec.Nodes), b.Size, o.Out)
	if b.NothingKept {
		msg += fmt.Sprintf("every link secret is new, and those of the map before were not kept (%s is new): nodes on that map can't connect to nodes on this one, so copy it to every node by hand\n", filepath.Join(o.KeysDir, devmap.SecretsFile))
	}
	if !b.PreviousUntil.IsZero() {
		msg += fmt.Sprintf("every link secret is new; the ones before work until %s: every node needs this map or a later one by then\n", devmap.Date(b.PreviousUntil))
	}
	if len(b.Removed) > 0 {
		msg += "taken out: " + strings.Join(b.Removed, ", ") + "\n"
	}
	if len(b.CutOff) > 0 {
		msg += "cut off until they get this map by hand: " + strings.Join(b.CutOff, ", ") + "\n"
	}
	_, err = fmt.Fprint(e.stdout, msg)
	return spec, err
}
