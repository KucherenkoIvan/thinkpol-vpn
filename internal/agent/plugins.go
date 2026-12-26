package agent

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
)

// PluginDir, in the data directory, has the programs Plugins.Add installed, each under
// its transport's name.
const PluginDir = "plugins"

const (
	// newPlugin is a program not installed yet; no transport can be called that.
	newPlugin  = ".new"
	pluginLock = ".lock"
)

// Plugins installs the transports' programs and names them in ConfigFile. A running
// node takes neither before its next start.
type Plugins struct {
	ConfigPath string
	Dir        string
	RunDir     string // program.Program.Dir of a trial
	UID        uint32 // a trial's; 0, in tests, is this process's own user
}

func HostPlugins() Plugins {
	return Plugins{DefaultConfigPath, filepath.Join(DefaultDataDir, PluginDir), programsDir, trialUID}
}

// Installed are the paths of the config's programs by their transports' names; none
// without a config.
func (p Plugins) Installed() (map[string]string, error) {
	if err := program.Supported(); err != nil {
		return nil, err
	}
	data, ok, err := readConfigFile(p.ConfigPath)
	if err != nil || !ok {
		return map[string]string{}, err
	}
	cfg, err := configOf(data)
	return cfg.Programs, err
}

// Add installs the program at file, once it ran and said what it is, as the transport
// name, or if that is empty as what it calls itself, in place of the one before.
// options nil keeps the transport's. Whatever stops it leaves the config with a program
// that is there: the new one is moved into place before the config names it.
func (p Plugins) Add(ctx context.Context, file, name string, options []byte) (as string, about *pluginv1.DescribeResponse, err error) {
	unlock, err := p.lock()
	if err != nil {
		return "", nil, err
	}
	defer unlock()
	if options != nil {
		if options, err = optionsObject(options); err != nil {
			return "", nil, fmt.Errorf("the options: %w", err)
		}
	}
	config, err := p.config()
	if err != nil {
		return "", nil, err
	}
	// What is copied is what runs: the file it came from may change any time.
	fresh := filepath.Join(p.Dir, newPlugin)
	defer func() { _ = os.Remove(fresh) }()
	if err := copyProgram(file, fresh); err != nil {
		return "", nil, err
	}
	if about, err = p.try(ctx, fresh); err != nil {
		return "", nil, fmt.Errorf("not installed: %w", err)
	}
	name = cmp.Or(name, about.GetName())
	switch {
	case netmap.CheckTransport(name) != nil:
		return "", nil, fmt.Errorf("not installed: %q can't be a transport's name (a-z, then also 0-9 and -, 32 at most): give it another with -name", name)
	case slices.Contains(transportNames(), name):
		return "", nil, fmt.Errorf("not installed: %s is built into thinkpol: give this one another name with -name", name)
	}
	path := filepath.Join(p.Dir, name)
	if config, err = editTransport(config, name, func(entry []byte) ([]byte, error) {
		entry, err := setKey(entry, "program", quoted(path))
		if err == nil && options != nil {
			entry, err = setKey(entry, "options", options)
		}
		return entry, err
	}); err != nil {
		return "", nil, fmt.Errorf("not installed: %w", err)
	}
	if err := os.Rename(fresh, path); err != nil {
		return "", nil, err
	}
	if err := p.write(config); err != nil {
		return "", nil, fmt.Errorf("the program is in place, but the config isn't changed (add it again): %w", err)
	}
	return name, about, nil
}

// Remove asks, takes the transport name out of the config, and then its program away
// unless it was installed by hand: kept is its path then.
func (p Plugins) Remove(name string, ask func() bool) (kept string, err error) {
	unlock, err := p.lock()
	if err != nil {
		return "", err
	}
	defer unlock()
	installed, err := p.Installed()
	if err != nil {
		return "", err
	}
	path, ok := installed[name]
	switch {
	case !ok:
		return "", fmt.Errorf("no plugin %q: `thinkpol plugin list` shows them", name)
	case !ask():
		return "", errors.New("nothing changed")
	}
	config, err := p.config()
	if err == nil {
		config, err = editTransport(config, name, nil)
	}
	if err == nil {
		err = p.write(config)
	}
	if err != nil {
		return "", err
	}
	if filepath.Dir(path) != p.Dir {
		return path, nil
	}
	return "", os.Remove(path)
}

// lock makes Dir, which the programs' users pass through the data directory to: what
// else is in there nobody but its owner can read.
func (p Plugins) lock() (unlock func(), err error) {
	if err := program.Supported(); err != nil {
		return nil, err
	}
	if p.UID != 0 && !IsRoot() {
		return nil, &NeedsRootError{Why: "plugins are the machine's"}
	}
	dir, err := trusteddir.Make(p.Dir)
	if err != nil {
		return nil, refused(err)
	}
	defer func() { _ = dir.Close() }()
	for path, mode := range map[string]os.FileMode{p.Dir: 0o755, filepath.Dir(p.Dir): 0o711} {
		if err := os.Chmod(path, mode); err != nil { //nolint:gosec // see above
			return nil, err
		}
	}
	held, err := trusteddir.Lock(dir, pluginLock)
	if err != nil {
		return nil, err
	}
	return func() { _ = held.Close() }, nil
}

func (p Plugins) config() ([]byte, error) {
	data, ok, err := readConfigFile(p.ConfigPath)
	if err == nil && !ok {
		err = &ConfigError{noConfigError{p.ConfigPath}}
	}
	return data, err
}

// write first has the programs' directory on disk: a config that names a program that
// a power cut took would stop the node.
func (p Plugins) write(config []byte) error {
	dir, err := os.Open(p.Dir)
	if err != nil {
		return err
	}
	if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
		return err
	}
	d, err := openTrustedDir(filepath.Dir(p.ConfigPath))
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.write(filepath.Base(p.ConfigPath), config)
}

// try runs the program until it has said what it is.
func (p Plugins) try(ctx context.Context, path string) (*pluginv1.DescribeResponse, error) {
	var about *pluginv1.DescribeResponse
	var said bytes.Buffer
	trial, end := context.WithCancel(ctx)
	defer end()
	run := program.Program{Path: path, Dir: p.RunDir, UID: p.UID, Log: slog.New(slog.NewTextHandler(&said, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key != "line" { // what the program wrote
				return slog.Attr{}
			}
			return a
		}}))}
	err := run.Run(trial, func(_ program.Dial, a *pluginv1.DescribeResponse) error {
		about = a
		end()
		return nil
	})
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case about == nil:
		if wrote := bytes.TrimSpace(said.Bytes()); len(wrote) > 0 {
			err = fmt.Errorf("%w; it wrote:\n%s", err, wrote)
		}
		return nil, err
	}
	return about, nil
}

// copyProgram copies the bytes alone, not the capabilities or a setuid bit.
func copyProgram(from, to string) error {
	if fi, err := os.Stat(from); err != nil {
		return err
	} else if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s: not a file", from)
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	_ = os.Remove(to)                                                     // a killed run's
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700) //nolint:gosec // it is a program
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Chmod(0o755), out.Sync(), out.Close()) //nolint:gosec // its user runs it
}

// editTransport is config with name's entry as edit makes it, or without it if edit is
// nil, and the rest as it was. It is laid out as `config init` does, and one a node
// would refuse is an error.
func editTransport(config []byte, name string, edit func(entry []byte) ([]byte, error)) ([]byte, error) {
	top, err := jsonObject(config)
	if err != nil {
		return nil, &ConfigError{fmt.Errorf("%s: %w", ConfigFile, err)}
	}
	transports := cmp.Or(string(top["transports"]), "{}")
	var entry json.RawMessage
	if edit != nil {
		listed, err := jsonObject([]byte(transports))
		if err != nil {
			return nil, &ConfigError{fmt.Errorf("key %q: %w", "transports", err)}
		}
		if entry, err = edit([]byte(cmp.Or(string(listed[name]), "{}"))); err != nil {
			return nil, err
		}
	}
	changed, err := setKey([]byte(transports), name, entry)
	if err == nil {
		config, err = setKey(config, "transports", changed)
	}
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, config, "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	if out.Len() > configFileLimit {
		return nil, &ConfigError{fmt.Errorf("%s would be larger than %d bytes", ConfigFile, configFileLimit)}
	}
	_, err = configOf(out.Bytes())
	return out.Bytes(), err
}

// setKey is the JSON object obj with key's value, or without key if that is nil, and
// everything else as it was, in its order.
func setKey(obj []byte, key string, value json.RawMessage) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(obj))
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	var members [][]byte
	add := func(k string, v []byte) { members = append(members, slices.Concat(quoted(k), []byte(":"), v)) }
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if k == key {
			v, value = value, nil
		}
		if v != nil {
			add(k.(string), v)
		}
	}
	if value != nil {
		add(key, value)
	}
	return slices.Concat([]byte("{"), bytes.Join(members, []byte(",")), []byte("}")), nil
}

func quoted(s string) json.RawMessage {
	b, _ := json.Marshal(s) // a string always has one
	return b
}
