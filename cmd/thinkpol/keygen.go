package main

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
)

func init() {
	register(command{
		path:    "keygen",
		args:    "[-out dir] <name>...",
		summary: "make nodes' keys, for a map built by hand",
		run:     runKeygen,
	})
}

func runKeygen(_ context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	dir := fs.String("out", "keys", "key directory to write <name>.key and <name>.pub into")
	if err := parseFlags(fs, e, args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errUsage
	}
	keys, err := keyfile.GenerateNodes(*dir, fs.Args())
	if err != nil {
		return err
	}
	for i, name := range fs.Args() {
		if _, err := fmt.Fprintf(e.stdout, "node %s, id %v\n  %s  private, for %s only\n  %s  public, for the map builder\n",
			name, keys[i].ID, filepath.Join(*dir, keyfile.NodeKeyFile(name)), name, filepath.Join(*dir, keyfile.NodePublicFile(name))); err != nil {
			return err
		}
	}
	return nil
}
