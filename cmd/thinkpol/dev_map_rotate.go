package main

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/devmap"
)

func init() {
	register(command{
		path:    "dev map rotate",
		args:    "[-keys dir] [-out file] [-force] <spec.yaml>",
		summary: "development tooling: rebuild the deployed map with new link secrets and a version past it",
		run:     runDevMapRotate,
	})
}

// The pre-controller way to change a running network; copying the file to
// the nodes is docs/runbook-pre-controller.md's.
func runDevMapRotate(_ context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("dev map rotate", flag.ContinueOnError)
	o := devmap.BuildOptions{Rotate: true}
	fs.StringVar(&o.KeysDir, "keys", "keys", "key directory: space.key, space.pub and <name>.pub for every node; the maps' link secrets are kept there too")
	fs.StringVar(&o.Out, "out", "map.bin", "file to rotate: the deployed map is read from it and the next one written to it")
	fs.BoolVar(&o.Force, "force", false, "rotate even while the secrets before the last change still work: nodes that have no newer map are cut off until they get this one")
	spec, err := buildMap(e, fs, &o, args)
	if err != nil {
		return err
	}
	names := make([]string, len(spec.Nodes))
	for i, n := range spec.Nodes {
		names[i] = n.Name
	}
	_, err = fmt.Fprintf(e.stdout,
		"rotate: copy %s to every node's map file; every node takes the same file, within its map poll or on SIGHUP: %s\n",
		o.Out, strings.Join(names, ", "))
	return err
}
