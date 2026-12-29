// Package mobile is the agent for `gomobile bind`: the core of the Android app, a process of
// its own that the app's holder starts. Its other side is that repository's.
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
	"github.com/KucherenkoIvan/thinkpol-vpn/mobile/android"
)

// Holder is the app's process that Android knows as the VPN.
type Holder interface {
	// SetUp makes the VPN that vpn describes (JSON, android.VPN) and returns its TUN's
	// descriptor, which is the core's from then on. The one that is up with the same vpn
	// stays, and its descriptor is returned.
	SetUp(vpn string) (int, error)
	TakeDown() error
	// Covers is whether the VPN is for the app that has this socket (addresses of 4 or 16
	// bytes). Only asked while the VPN is for some apps.
	Covers(protocol int, from []byte, fromPort int, to []byte, toPort int) bool
	// SitesChanged says that sites go another way from now on (android.Holder).
	SitesChanged()
}

// Core is this process's node, or its joining.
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

// NewCore's dir is the app's alone and holds everything the node keeps. The core runs once.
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

// Run runs the active space's node, or a machine in no space that may join one, until
// Stop (nil), a member's Quit (nil) or a failure. The process then ends, and a holder that is
// there starts another.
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

func (c *Core) Stop() { c.stop() }

// restWithin is how long the phone stays awake for its links to be suspended, which takes
// some 20 s without traffic.
const restWithin = time.Minute

// Rest says whether the phone rests, its screen off. With resting it returns once the phone
// may sleep.
func (c *Core) Rest(resting bool) {
	ctx, cancel := context.WithTimeout(c.ctx, restWithin)
	defer cancel()
	if n := c.node.Load(); n != nil {
		_ = n.Rest(ctx, resting) // it may sleep whatever came of it
	}
}

// SetNetwork is the phone's network without the VPN: what Android calls it, the phone's IPv4
// address in it as a prefix, its gateway, and its resolvers, separated by spaces. Empty:
// there is none. One call at a time.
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
