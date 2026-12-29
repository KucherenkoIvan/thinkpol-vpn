package localapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/redact"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// Report is what a member sends to whoever helps them. It holds what the group may read,
// whoever asks for it.
type Report struct {
	Socket string
	// Command and System are this program's version and what it runs on.
	Command, System string
	// Service is what the OS has of the service, for when that doesn't answer.
	Service func() []string
	// Words are a failure's, for a person.
	Words func(error) error
}

// reportWait is for the service's answers, which it is asked for all at once: one part
// that hangs keeps back no other.
const reportWait = 5 * time.Second

const clock = "2006-01-02 15:04:05 -07:00"

// answers are the service's, each with why it isn't there.
type answers struct {
	st                           *localapiv1.Status
	joining                      *localapiv1.JoinProgress
	diag                         *localapiv1.Diagnostics
	log                          []string
	down, stErr, diagErr, logErr error
}

func askAll(ctx context.Context, socket string) (a answers) {
	c, err := Dial(socket)
	if err != nil {
		return answers{down: err}
	}
	defer func() { _ = c.Close() }()
	var asks sync.WaitGroup
	asks.Go(func() { a.st, a.stErr = c.Status(ctx) })
	asks.Go(func() { a.joining = c.joinProgress(ctx) })
	asks.Go(func() { a.diag, a.diagErr = c.Diagnose(ctx) })
	asks.Go(func() { a.log, a.logErr = c.wholeLog(ctx) })
	asks.Wait()
	return a
}

// Write fails only if w does.
func (r Report) Write(ctx context.Context, w io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, reportWait)
	defer cancel()
	a, now := askAll(ctx, r.Socket), time.Now()
	hung := ctx.Err() != nil
	var b strings.Builder
	line := func(format string, args ...any) { _, _ = fmt.Fprintf(&b, format+"\n", args...) }
	why := func(err error) string {
		if RefusalIn(err).Code == "" && hung {
			return "the service is there and doesn't answer"
		}
		return redact.Text(r.Words(err).Error())
	}
	part := func(title string, err error) bool {
		line("\n== %s ==\n", title)
		if err != nil {
			line("unknown: %s", why(err))
		}
		return err == nil
	}

	line("thinkpol report, %s", now.Format(clock))
	line("command: %s, %s", r.Command, r.System)
	if err := cmp.Or(a.down, a.stErr); err != nil {
		line("service: %s", why(err))
		for _, l := range r.Service() {
			line("  %s", l)
		}
	} else {
		line("service: running")
	}
	line("\nIt has no keys, no join links or codes and no addresses but the space's own. The names of the space's machines are in it.")
	if a.down == nil {
		if a.joining != nil && a.joining.GetState() != localapiv1.JoinState_JOIN_STATE_JOINED {
			part("Joining a space", nil)
			writeJoining(line, a.joining)
		}
		if part("Status", a.stErr) {
			if k := a.st.GetKillSwitch(); k != nil {
				k.LocalNetworkSubnets = nil
			}
			if h := a.st.GetHealth(); h != nil {
				h.DnsCauses = nil // another VPN's domains
			}
			_ = WriteStatus(&b, a.st, now)
		}
		if part("Log, since the service started, or its newest 256 KiB", a.logErr) {
			line("Its details and its addresses are left out: an administrator sees them with `thinkpol logs`.\n")
			_ = WriteLogLines(&b, a.log, 0)
		}
		if part("Details", a.diagErr) {
			for _, l := range slices.Concat(a.diag.GetService(), a.diag.GetServiceDropIns().GetPaths()) {
				line("%s", l)
			}
			for _, m := range []proto.Message{a.diag.GetTun(), a.diag.GetLastApply(), a.diag.GetStatus().GetDataPlane()} {
				line("%s:", m.ProtoReflect().Descriptor().Name())
				_ = WriteJSON(&b, m)
			}
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// writeJoining leaves out the join code: with it somebody else's machine could be approved.
func writeJoining(line func(string, ...any), p *localapiv1.JoinProgress) {
	line("state: %s", displayName(p.GetState()))
	if f := p.GetFailure(); f != localapiv1.JoinFailure_JOIN_FAILURE_UNSPECIFIED {
		line("the last try failed: %s, at %s", displayName(f), p.GetFailedAt().AsTime().Local().Format(clock))
	}
	if u := p.GetUntil(); u != nil {
		line("the join link works until: %s", u.AsTime().Local().Format(clock))
	}
}

var errEnough = errors.New("one is enough")

// joinProgress is nil if the machine isn't joining, or the service doesn't say.
func (c *Client) joinProgress(ctx context.Context) (now *localapiv1.JoinProgress) {
	_ = c.WatchJoin(ctx, func(p *localapiv1.JoinProgress) error {
		now = p
		return errEnough
	})
	return now
}

func (c *Client) wholeLog(ctx context.Context) (all []string, err error) {
	err = c.TailLogs(ctx, math.MaxInt32, false, func(lines []string, _ uint64) error {
		all = append(all, memberLines(lines)...)
		return nil
	})
	return all, cmp.Or(err, ctx.Err())
}

var logLine = regexp.MustCompile(`^((?:worker space=\S+ )?time=\S+ level=(?:INFO|WARN|ERROR)\S* )(.*)$`)

// memberLines is what the group gets of the log: no debug lines, which may quote the map,
// nothing that a plugin said, and no addresses. The rest of a line that the ring cut goes too.
func memberLines(lines []string) []string {
	var out []string
	for _, l := range lines {
		if m := logLine.FindStringSubmatch(l); m != nil && !strings.Contains(m[2], program.Says) {
			out = append(out, m[1]+redact.Text(m[2]))
		}
	}
	return out
}
