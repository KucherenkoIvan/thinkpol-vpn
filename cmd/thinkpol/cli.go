package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// A command's path is space-separated ("service install"); a group is nothing
// but a shared prefix.
type command struct {
	path        string
	args        string // synopsis, e.g. "[-out file] <spec.yaml>"
	summary     string
	hidden      bool // left out of the usage listings
	ownsSignals bool // its context doesn't end at SIGINT/SIGTERM: app.RunWith takes them, or they kill it
	run         func(ctx context.Context, e env, args []string) error
}

type env struct {
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
}

var commands = map[string]command{}

func register(c command) {
	if c.path == "" || strings.Join(strings.Fields(c.path), " ") != c.path || strings.HasPrefix(c.path, "-") {
		panic(fmt.Sprintf("thinkpol: bad command path %q", c.path))
	}
	if _, dup := commands[c.path]; dup {
		panic("thinkpol: command registered twice: " + c.path)
	}
	// A group prefix is never itself a command, so `thinkpol service` always
	// lists the group instead of running something.
	for path := range commands {
		if strings.HasPrefix(path, c.path+" ") || strings.HasPrefix(c.path, path+" ") {
			panic(fmt.Sprintf("thinkpol: command %q and command %q: a group prefix can't be a command", c.path, path))
		}
	}
	commands[c.path] = c
}

var (
	// errUsage makes run print the command's synopsis.
	errUsage = errors.New("usage")
	// errUsagePrinted is errUsage after parseFlags already printed it.
	errUsagePrinted = errors.New("usage printed")
)

// parseFlags parses args into fs, which must be named after the command's
// path. A bad flag exits with exitUsage, where Go's flag package would exit 2.
func parseFlags(fs *flag.FlagSet, e env, args []string) error {
	fs.SetOutput(e.stderr)
	fs.Usage = func() {
		synopsis(e.stderr, fs.Name())
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return errUsagePrinted
	}
	return nil
}

type apiCommand struct {
	*flag.FlagSet
	socket *string
}

func newAPICommand(name string) apiCommand {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	return apiCommand{fs, fs.String("socket", agent.DefaultAPISocket(), "the local API's socket")}
}

// dial's caller closes the client.
func (c apiCommand) dial(e env, args []string, argsOK func(*flag.FlagSet) bool) (*localapi.Client, error) {
	if err := parseFlags(c.FlagSet, e, args); err != nil {
		return nil, err
	}
	if !argsOK(c.FlagSet) {
		return nil, errUsage
	}
	return localapi.Dial(*c.socket)
}

// printOutcome prints the status after a call that changes the node. A
// failure with exitFailure may have changed the node in part (connected
// without DNS protection, a split tunnel kept but failing closed), so it prints
// the current status too, if the service still answers.
func printOutcome(ctx context.Context, e env, c *localapi.Client, st *localapiv1.Status, err error) error {
	if err == nil {
		return localapi.WriteStatus(e.stdout, st, time.Now())
	}
	if exitCode(err) != exitFailure {
		return err
	}
	sctx, cancel := context.WithTimeout(ctx, statusAfterFailure)
	defer cancel()
	now, serr := c.Status(sctx)
	if serr != nil {
		return err
	}
	return errors.Join(err, localapi.WriteStatus(e.stdout, now, time.Now()))
}

// printOption shows one setting of a device, and whose word it is.
func printOption(ctx context.Context, e env, c *localapi.Client, name, key string, value func(*localapiv1.Status) string) error {
	st, err := c.DeviceStatus(ctx)
	if err != nil {
		return err
	}
	line := name + ": " + value(st)
	if from := localapi.SourceText(st, key); from != "" {
		line += "; " + from
	}
	_, err = fmt.Fprintln(e.stdout, line)
	return err
}

const statusAfterFailure = 5 * time.Second

func noArgs(fs *flag.FlagSet) bool { return fs.NArg() == 0 }

func onOffArgs(fs *flag.FlagSet) bool {
	return fs.NArg() == 0 || fs.NArg() == 1 && (fs.Arg(0) == "on" || fs.Arg(0) == "off")
}

func commandWords(args []string) int {
	words := 0
	for words < len(args) && !strings.HasPrefix(args[words], "-") && !strings.ContainsAny(args[words], " \t\n") {
		words++
	}
	return words
}

func matchCommand(args []string) (command, []string, bool) {
	for n := commandWords(args); n > 0; n-- {
		if c, ok := commands[strings.Join(args[:n], " ")]; ok {
			return c, args[n:], true
		}
	}
	return command{}, nil, false
}

func run(ctx context.Context, e env, args []string) int {
	if len(args) == 0 {
		listCommands(e.stderr, "")
		return exitUsage
	}
	if isHelp(args[0]) {
		listCommands(e.stdout, "")
		return 0
	}

	if c, rest, ok := matchCommand(args); ok {
		err := c.run(ctx, e, rest)
		code := exitCode(err)
		switch {
		// A clean stop says nothing: stderr is the crash trace.
		case code == exitOK, errors.Is(err, errUsagePrinted), errors.Is(err, errStopped):
		case errors.Is(err, errUsage):
			synopsis(e.stderr, c.path)
		default:
			_, _ = fmt.Fprintf(e.stderr, "thinkpol %s: %v%s\n", c.path, err, codeSuffix(err))
		}
		return code
	}

	// No command matched: list the longest group the words name, if any.
	for n := commandWords(args); n > 0; n-- {
		group := strings.Join(args[:n], " ")
		if !isGroup(group) {
			continue
		}
		if n < len(args) && isHelp(args[n]) {
			listCommands(e.stdout, group)
			return 0
		}
		if n < len(args) && !strings.HasPrefix(args[n], "-") {
			_, _ = fmt.Fprintf(e.stderr, "thinkpol: unknown command %q\n\n", group+" "+args[n])
		}
		listCommands(e.stderr, group)
		return exitUsage
	}
	_, _ = fmt.Fprintf(e.stderr, "thinkpol: unknown command %q\n\n", args[0])
	listCommands(e.stderr, "")
	return exitUsage
}

// codeSuffix is the local API's code for err, " [code]", for scripts to read
// from stderr.
func codeSuffix(err error) string {
	var refusal localapi.Error
	if !errors.As(err, &refusal) || refusal.Code() == "" {
		return ""
	}
	return " [" + refusal.Code() + "]"
}

func isHelp(arg string) bool {
	return arg == "help" || arg == "-h" || arg == "-help" || arg == "--help"
}

func isGroup(prefix string) bool {
	for path, c := range commands {
		if !c.hidden && strings.HasPrefix(path, prefix+" ") {
			return true
		}
	}
	return false
}

func synopsis(w io.Writer, path string) {
	c, ok := commands[path]
	if !ok {
		panic(fmt.Sprintf("thinkpol: no command %q (a FlagSet passed to parseFlags must be named after its command)", path))
	}
	line := "usage: thinkpol " + path
	if c.args != "" {
		line += " " + c.args
	}
	if c.summary != "" {
		line += "\n\n" + c.summary
	}
	_, _ = fmt.Fprintln(w, line)
}

func listCommands(w io.Writer, group string) {
	prefix, head := "", "thinkpol"
	if group != "" {
		prefix, head = group+" ", "thinkpol "+group
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "usage: %s <command> [arguments]\n\n", head)
	if group == "" {
		_, _ = fmt.Fprint(tw, "tpol is short for thinkpol, where service install has made it\n\n")
	}
	_, _ = fmt.Fprint(tw, "commands:\n")
	for _, path := range slices.Sorted(maps.Keys(commands)) {
		if c := commands[path]; !c.hidden && strings.HasPrefix(path, prefix) {
			_, _ = fmt.Fprintf(tw, "  %s\t%s\n", path, c.summary)
		}
	}
	_ = tw.Flush()
}
