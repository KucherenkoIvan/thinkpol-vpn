// Package mobile is the thinkpol VPN's service as a library for an Android app. Bind it with
// gomobile, which makes a Java or Kotlin library of it: that is why its functions take and return
// only strings, numbers, bytes and interfaces.
//
// It is for an app that is to be a node, a machine of a private network called a space. To control
// a thinkpol that is installed on a computer, use the package apisocket of the module
// github.com/KucherenkoIvan/thinkpol-vpn instead.
//
// # What the app has to do
//
// Three parts work together, best as three processes:
//
//   - the window, which the user sees. It speaks the local API through [Core.Call] and
//     [Core.Watch];
//   - the holder, the app's VpnService, which Android knows as the VPN. It implements [Holder];
//   - the core, which has one [Core] from [NewCore] and runs it with [Core.Run]. It is outside
//     the VPN, so exclude the app from it.
//
// Run returns when the core is done: after [Core.Stop], after the user's Quit, or with an error. In
// each case end the process. After an error start a new one, and leave the VPN up meanwhile, so
// that nothing goes around it. Tell the core with [Core.SetNetwork] when the phone changes networks
// and with [Core.Rest] when its screen goes off or on.
//
// # The local API
//
// Call and Watch take the name of a method of LocalService and its request, and return its
// answer, all as JSON in the mapping of protocol buffers (proto3). The methods and messages, with
// their comments, are in the package proto/gen/thinkpol/localapi/v1 of the module named above. A
// machine in no space yet has the API too, and joins by the method Join.
//
// # Errors, goroutines and other systems
//
// Every method may be called from several threads at once, except SetNetwork: one call of it at a
// time. A [Core] comes from NewCore; the zero one isn't usable. The errors of Call and Watch, and
// the end of a stream, are a JSON object with code, details and message, as [Core.Call] says. Other
// errors are texts. The package builds on macOS too, for tests, but the
// core can't take over a VPN.
package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/go-kernel/grpckit"
	"golang.org/x/sys/unix"
	wgtun "golang.zx2c4.com/wireguard/tun"
	"google.golang.org/grpc"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
	"github.com/KucherenkoIvan/thinkpol-vpn/mobile/internal/android"
)

// Holder is the app's VpnService, as the core sees it. The app implements it. The core may call
// it from several threads at once.
type Holder interface {
	// SetUp makes the VPN that vpn describes and returns the file descriptor of its
	// interface, which is the core's from then on: detach it. If the VPN that is up was made
	// from the same vpn, keep it and return its descriptor. vpn is a JSON object:
	//
	//	addresses  the interface's addresses, as prefixes
	//	routes     the prefixes that go into the VPN
	//	excluded   parts of routes that stay outside
	//	resolver   the address of the DNS server to set
	//	search     the DNS search domains
	//	mtu        the interface's MTU
	//	apps       the package names of the only apps that it is for; none: every app
	//
	// The names are those of VpnService.Builder's methods, more or less. A list may be null.
	SetUp(vpn string) (int, error)
	// TakeDown leaves the phone without a VPN. Without one it does nothing.
	TakeDown() error
	// Covers says whether the VPN is for the app that has this connection, as
	// ConnectivityManager.getConnectionOwnerUid tells it: protocol is the IP protocol's number,
	// from the phone's end, and addresses have 4 or 16 bytes. False where nobody has it. The
	// core asks only while the VPN is for some apps.
	Covers(protocol int, from []byte, fromPort int, to []byte, toPort int) bool
	// SitesChanged says that some sites go another way from now on. Have apps ask for
	// names again, as after a change of networks.
	SitesChanged()
}

// Core is the phone's node, or, while it is in no space, its joining one.
type Core struct {
	dir, version string
	logs         agent.Logs
	holder       Holder
	phone        *android.Phone
	network      string // the one there is: Android's name for it and the phone's address in it
	joining      atomic.Bool
	node         atomic.Pointer[agent.Node]
	api          *grpc.ClientConn
	ctx          context.Context
	stop         context.CancelFunc
}

// NewCore returns a core that keeps everything in dir, its keys too: a directory that is the app's
// alone, with a path short enough for a Unix socket in it, some 80 bytes. version is the app's,
// which the local API reports. Make one core a process, and run it once.
func NewCore(dir, version string, h Holder) (*Core, error) {
	c := &Core{dir: dir, version: version, holder: h}
	c.ctx, c.stop = context.WithCancel(context.Background())
	var err error
	if c.logs, err = processLogs(); err != nil {
		return nil, err
	}
	if c.phone, err = android.New(vpns{c}); err != nil {
		return nil, err
	}
	c.api, err = dialAPI(c.socket())
	return c, err
}

var processLogs = sync.OnceValues(func() (agent.Logs, error) {
	logs, err := agent.NewLogs("info", os.Stderr) // logcat
	if err == nil {
		slog.SetDefault(logs.Logger)
		grpckit.SetGRPCLogger(logs.Logger)
	}
	return logs, err
})

func (c *Core) socket() string { return filepath.Join(c.dir, "api", "api.sock") }

// Run runs the node, or in no space waits for one to join, and returns when that is over: nil after
// [Core.Stop] and after the user's Quit, an error otherwise. End the process then.
func (c *Core) Run() error {
	defer func() { _ = c.api.Close() }()
	if err := c.run(); err != nil && !errors.Is(err, agent.ErrQuit) {
		c.logs.Error("the core ends", "err", err)
		return err
	}
	return nil
}

func (c *Core) run() error {
	run := localapi.Run{Logs: c.logs, Trace: &agent.CrashTrace{}, Version: c.version}
	for {
		var err error
		if run.Config, err = c.config(); err != nil {
			return err
		}
		if err := agent.PutInPlace(run.Config, c.logs.Logger); err != nil {
			return err
		}
		if agent.OutsideSpace(run.Config) {
			err = c.runNewcomer(run)
		} else {
			err = c.runNode(run)
		}
		if !errors.Is(err, agent.ErrRestart) {
			return agent.CleanStop(err)
		}
	}
}

func (c *Core) runNewcomer(run localapi.Run) error {
	c.joining.Store(true)
	defer c.joining.Store(false)
	if err := c.holder.TakeDown(); err != nil {
		return err
	}
	return run.Newcomer(c.ctx, c.platform())
}

func (c *Core) runNode(run localapi.Run) error {
	node, err := agent.Prepare(run.Config, c.logs, c.platform())
	if err != nil {
		return err
	}
	if node.Member.KeepsHostAsFound() {
		// It doesn't touch the VPN that the last space's node left up.
		if err := c.holder.TakeDown(); err != nil {
			return err
		}
	}
	c.node.Store(node)
	defer c.node.Store(nil)
	return run.Node(c.ctx, node, nil)
}

func (c *Core) config() (agent.Config, error) {
	cfg := agent.DefaultConfig()
	cfg.ConfigPath, cfg.DataDir, cfg.CacheDir = filepath.Join(c.dir, agent.ConfigFile), filepath.Join(c.dir, "data"), filepath.Join(c.dir, "cache")
	cfg.APISocket, cfg.APIGroup, cfg.Service = c.socket(), "", true
	err := agent.ApplySettings(&cfg, agent.BindConfigFlags(flag.NewFlagSet("", flag.ContinueOnError)))
	cfg.FailClosedAfterCrash = false // by the kill switch's rules; here the holder keeps the TUN
	return cfg, err
}

// Stop has [Core.Run] return. The VPN stays as it is.
func (c *Core) Stop() { c.stop() }

// restWithin is how long the phone stays awake for its links to be suspended, which takes
// some 20 s without traffic.
const restWithin = time.Minute

// Rest tells the core whether the phone rests, with its screen off. With resting it returns once
// the phone may sleep, after a minute at the latest: hold a wake lock until then.
func (c *Core) Rest(resting bool) {
	ctx, cancel := context.WithTimeout(c.ctx, restWithin)
	defer cancel()
	if n := c.node.Load(); n != nil {
		_ = n.Rest(ctx, resting) // it may sleep whatever came of it
	}
}

// SetNetwork tells the core of the network that the phone is on, not counting the VPN: Android's
// name for it, the phone's IPv4 address in it as a prefix such as 192.0.2.7/24, the gateway's
// address, and the addresses of its DNS servers, separated by spaces. What there is none of is
// empty, and without a network all are. Call it at the start and on every change, one call at a
// time. An address that can't be read is an error, and the core goes on with the network before.
func (c *Core) SetNetwork(name, address, gateway, resolvers string) error {
	var n android.Network
	var err error
	if address != "" {
		if n.Address, err = netip.ParsePrefix(address); err != nil {
			return err
		}
	}
	if gateway != "" {
		if n.Gateway, err = netip.ParseAddr(gateway); err != nil {
			return err
		}
	}
	for _, r := range strings.Fields(resolvers) {
		a, err := netip.ParseAddr(r)
		if err != nil {
			return err
		}
		n.Resolvers = append(n.Resolvers, a)
	}
	c.phone.SetNetwork(n)
	before := c.network
	c.network = strings.TrimSpace(name + " " + address)
	if before != c.network {
		c.phone.Moved()
		if node := c.node.Load(); node != nil {
			_ = node.Moved(c.ctx, name != "") // fails for a node that ends, and has no links then
		}
	}
	return nil
}

// vpns is the phone's holder.
type vpns struct{ c *Core }

func (h vpns) SetUp(v android.VPN) (wgtun.Device, error) {
	if h.c.joining.Load() {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	fd, err := h.c.holder.SetUp(string(b))
	if err != nil {
		return nil, err
	}
	d, err := openTUN(fd)
	if err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("the VPN's TUN: %w", err)
	}
	return d, nil
}

// TakeDown leaves the VPN to what comes after a node that ends for another space, so that
// nothing goes around it meanwhile: the next node replaces it or, not to connect, takes it
// down, as a machine in no space does.
func (h vpns) TakeDown() error {
	if n := h.c.node.Load(); h.c.joining.Load() || n != nil && n.Conn.Restarts() {
		return nil
	}
	return h.c.holder.TakeDown()
}

func (h vpns) Covers(protocol byte, from, to netip.AddrPort) bool {
	return h.c.holder.Covers(int(protocol), from.Addr().AsSlice(), int(from.Port()), to.Addr().AsSlice(), int(to.Port()))
}

func (h vpns) SitesChanged() { h.c.holder.SitesChanged() }

const notHere = "an app can't read this on Android"

func (c *Core) platform() agent.Platform {
	return agent.Platform{
		Host: agent.Host{
			WorkerHost: agent.WorkerHost{
				Namespace: c.phone.Namespace(),
				Transports: func(o agent.TransportOptions) (*transport.Registry, error) {
					o.RoutesAll = nil // the process is outside the VPN
					return agent.Transports(o)
				},
				BlobNet: c.phone.BlobNet(),
			},
			Device: c.phone.Device(),
		},
		// Android runs one process of a name.
		LockHost:      func() (func(), error) { return func() {}, nil },
		ConnectRecord: folder.ConnectRecord{Dir: filepath.Join(c.dir, "run"), Boot: trusteddir.BootSession},
		Ways:          c.phone.Ways(),

		SuspendIdleLinks: true,
		PicksApps:        true,
		RoutesSites:      true,

		Inspect: agent.Inspector{
			Interface: func(string) netcfg.InterfaceReport { return netcfg.InterfaceReport{Unreadable: notHere} },
			Routes: func() netcfg.Inspection {
				return netcfg.Inspection{RoutesUnreadable: notHere, RulesUnreadable: notHere}
			},
			Guard:      func(context.Context) routetable.GuardReport { return routetable.GuardReport{Unreadable: notHere} },
			KillSwitch: func(context.Context) firewall.KillSwitchReport { return firewall.KillSwitchReport{Unreadable: notHere} },
			DNS:        func(context.Context) dns.HostReport { return dns.HostReport{Unreadable: notHere} },
			DropIns:    func() agent.DropInReport { return agent.DropInReport{Unreadable: notHere} },
			Service:    func() []string { return nil },
		},
	}
}
