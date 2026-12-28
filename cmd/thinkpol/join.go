package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

func init() {
	register(command{
		path: "join",
		args: "[-socket path] [-name name] [-lan=false] [-tunnel=false] [-kill-switch=false] <join link> | [-socket path] [-cancel]",
		summary: "ask to join a space by a join link, and show the join code to compare with whoever sent it; " +
			"the service goes on when this command is closed, and `thinkpol join` alone shows how it goes. " +
			"The same join link with other flags changes nothing: -cancel, and ask for a new one",
		run: runJoin,
	})
}

func runJoin(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("join")
	name := cmd.String("name", "", "ask to be called this in the space, not by the computer's name")
	lan := cmd.Bool("lan", true, "reach the space's nodes and be reached by them")
	tunnel := cmd.Bool("tunnel", true, "send the internet traffic through the space")
	killSwitch := cmd.Bool("kill-switch", true, "with -tunnel: nothing leaves around the tunnel while it is down")
	stop := cmd.Bool("cancel", false, "stop joining and forget the join link")
	var link string
	c, err := cmd.dial(e, args, func(fs *flag.FlagSet) bool {
		if fs.NArg() == 0 {
			return true
		}
		// People add a flag after what they pasted.
		link = fs.Arg(0)
		return fs.Parse(fs.Args()[1:]) == nil && fs.NArg() == 0
	})
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	switch {
	case *stop && link != "":
		return errUsage
	case *stop:
		if err := c.StopJoin(ctx); err != nil {
			return printOutcome(ctx, e, c, nil, err)
		}
		_, err := fmt.Fprintln(e.stdout, "Not joining any more. To join later, ask for a new join link.")
		return err
	case link != "":
		if _, err := c.Join(ctx, &localapiv1.JoinRequest{Link: link, Name: *name, Lan: *lan, Tunnel: *tunnel, KillSwitch: *killSwitch}); err != nil {
			return printOutcome(ctx, e, c, nil, err)
		}
	}
	return watchJoin(ctx, e.stdout, c)
}

// slowConnect is when a person starts to wonder.
const slowConnect = 20 * time.Second

var errNotJoined = errors.New("this computer didn't join")

func watchJoin(ctx context.Context, w io.Writer, c *localapi.Client) error {
	var mu sync.Mutex // the timer talks too
	said := ""
	say := func(text string) {
		mu.Lock()
		defer mu.Unlock()
		if text != said {
			said = text
			_, _ = fmt.Fprintln(w, text)
		}
	}
	var state localapiv1.JoinState
	unfinished := func() bool { return state < localapiv1.JoinState_JOIN_STATE_JOINED }
	slow := time.AfterFunc(slowConnect, func() { say("Can't reach the server yet, still trying.") })
	defer slow.Stop()
	watch := func() error {
		return c.WatchJoin(ctx, func(p *localapiv1.JoinProgress) error {
			state = p.GetState()
			if state != localapiv1.JoinState_JOIN_STATE_CONNECTING {
				slow.Stop()
			}
			say(joinText(p))
			return nil
		})
	}
	err := watch()
	// A service that leaves its space for this, or whose kill switch was set, ends and comes back.
	for ctx.Err() == nil && unfinished() && (err == nil || localapi.RefusalIn(err).Code == localapi.ServiceDown) {
		if _, back := comeBack(ctx, c, func(*localapiv1.Status) bool { return true }); back != nil {
			if state != localapiv1.JoinState_JOIN_STATE_UNSPECIFIED {
				err = nil // it was there: one that answered a last call as it stopped, too
			}
			break
		}
		err = watch()
	}
	switch {
	case err != nil:
		return err
	case state == localapiv1.JoinState_JOIN_STATE_JOINED:
		return nil
	case state > localapiv1.JoinState_JOIN_STATE_JOINED:
		return errNotJoined
	case ctx.Err() == nil:
		say("The thinkpol service stopped. It goes on once it starts again.")
		return errNotJoined
	}
	return nil
}

func joinText(p *localapiv1.JoinProgress) string {
	switch p.GetState() {
	case localapiv1.JoinState_JOIN_STATE_CONNECTING:
		return "Connecting."
	case localapiv1.JoinState_JOIN_STATE_WAITING:
		return fmt.Sprintf("Waiting for approval. Your join code:\n\n    %s\n\nRead it to whoever sent you the join link, by voice.\n"+
			"You can close this window or restart the computer. The join link works until %s.", p.GetJoinCode(), p.GetUntil().AsTime().Local().Format("2 January, 15:04"))
	case localapiv1.JoinState_JOIN_STATE_APPROVED:
		return "Approved, connecting."
	case localapiv1.JoinState_JOIN_STATE_JOINED:
		return "Joined. This computer is in the space now."
	case localapiv1.JoinState_JOIN_STATE_USED:
		return "This join link was already used. Ask for a new one."
	case localapiv1.JoinState_JOIN_STATE_DECLINED:
		return "Declined."
	case localapiv1.JoinState_JOIN_STATE_ENDED:
		return "This join link has expired, or this computer's clock is wrong. Check the clock, or ask for a new join link."
	}
	return "Joining."
}
