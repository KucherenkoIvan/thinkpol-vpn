package agent

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// inspected records what the test's inspector was asked to read.
type inspected struct {
	mu     sync.Mutex
	asked  []string
	report netcfg.InterfaceReport
	// hostReads counts the reads of the host parts.
	hostReads  int
	routes     netcfg.Inspection
	guard      routetable.GuardReport
	killSwitch firewall.KillSwitchReport
	dns        dns.HostReport
	dropIns    DropInReport
	service    []string
}

func (i *inspected) inspector() Inspector {
	return Inspector{
		Interface: func(name string) netcfg.InterfaceReport {
			i.mu.Lock()
			defer i.mu.Unlock()
			i.asked = append(i.asked, name)
			r := i.report
			if r.Unreadable == "" {
				r.Name = name
			}
			return r
		},
		Routes: func() netcfg.Inspection {
			i.mu.Lock()
			defer i.mu.Unlock()
			i.hostReads++
			return i.routes
		},
		Guard: func(context.Context) routetable.GuardReport {
			i.mu.Lock()
			defer i.mu.Unlock()
			i.hostReads++
			return i.guard
		},
		KillSwitch: func(context.Context) firewall.KillSwitchReport {
			i.mu.Lock()
			defer i.mu.Unlock()
			i.hostReads++
			return i.killSwitch
		},
		DNS: func(context.Context) dns.HostReport {
			i.mu.Lock()
			defer i.mu.Unlock()
			i.hostReads++
			return i.dns
		},
		DropIns: func() DropInReport { return i.dropIns },
		Service: func() []string { return i.service },
	}
}

func (i *inspected) reads() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.hostReads
}

// TestTheHostPartsAreRoots: without host, the routes, the guard, the kill
// switch and the resolvers aren't
// read at all, and say they are root's; with it, they are what the host's
// readers said, whatever the data plane's state.
func TestTheHostPartsAreRoots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		insp := &inspected{
			routes:     netcfg.Inspection{Routes: []netcfg.HostRoute{{Owner: netcfg.OwnerRouteTable, Family: netcfg.IPv6, Dst: netip.MustParsePrefix("::/0"), Type: "unreachable"}}},
			guard:      routetable.GuardReport{Where: "test", Present: true, Exempt: []netip.Prefix{netip.MustParsePrefix("2001:db8:d0::/48")}},
			killSwitch: firewall.KillSwitchReport{Where: "test", Present: true, Sets: []firewall.KillSwitchSetReport{{Name: "allow4", Entries: 2}}},
			dns:        dns.HostReport{Sources: []dns.HostSource{{Name: "resolv.conf", Present: true, Resolvers: []dns.HostResolver{{Servers: []string{"192.0.2.53"}}}}}},
			// Not a host part: paths only, the group sees them too.
			dropIns: DropInReport{Paths: []string{"/etc/systemd/system/thinkpol.service.d/override.conf"}},
			service: []string{"running"},
		}
		b := startDevice(t, s, reg, false, withInspector(insp))
		b.tunnel(t, domain.ConnectionStopped)
		ctx := context.Background()

		d := b.node.Diagnose(ctx, false)
		if insp.reads() != 0 || d.HostParts || d.Routes.RoutesUnreadable != UnreadableRootOnly || d.Routes.RulesUnreadable != UnreadableRootOnly ||
			d.Routes.Routes != nil || d.Guard.Unreadable != UnreadableRootOnly || d.Guard.Present ||
			d.KillSwitch.Unreadable != UnreadableRootOnly || d.KillSwitch.Present || d.DNS.Unreadable != UnreadableRootOnly || d.DNS.Sources != nil {
			t.Fatalf("not root: %d reads, %+v, %+v, %+v", insp.reads(), d.Routes, d.Guard, d.KillSwitch)
		}
		if !slices.Equal(d.DropIns.Paths, insp.dropIns.Paths) || !slices.Equal(d.Service, insp.service) {
			t.Fatalf("not root: drop-ins %+v, service %q", d.DropIns, d.Service)
		}
		// Disconnected, what is left on the host still shows: a crash's.
		d = b.node.Diagnose(ctx, true)
		if insp.reads() != 4 || !d.HostParts || len(d.Routes.Routes) != 1 || d.Routes.RoutesUnreadable != "" || !d.Guard.Present || len(d.Guard.Exempt) != 1 ||
			!d.KillSwitch.Present || len(d.KillSwitch.Sets) != 1 || d.DNS.Unreadable != "" || len(d.DNS.Sources) != 1 {
			t.Fatalf("root: %d reads, %+v, %+v, %+v", insp.reads(), d.Routes, d.Guard, d.KillSwitch)
		}
	})
}

// The previous run's trace shows in the snapshot, root's only, and the
// status says the last run crashed; a run that stopped cleanly shows
// nothing.
func TestThePreviousRunsTraceShows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		b := startDevice(t, s, reg, false, withInspector(&inspected{}))
		b.tunnel(t, domain.ConnectionStopped)
		ctx := context.Background()

		if err := b.node.KeepLastRun(&CrashTrace{}); err != nil {
			t.Fatal(err)
		}
		for _, root := range []bool{true, false} {
			if d := b.node.Diagnose(ctx, root); d.LastRun != (domain.LastRun{}) || d.Status.LastRunCrashed || b.node.Status().LastRunCrashed {
				t.Fatalf("a clean stop, root %v: %+v, crashed %v", root, d.LastRun, d.Status.LastRunCrashed)
			}
		}

		trace := "panic: boom\n\ngoroutine 1 [running]:\n"
		if err := b.node.KeepLastRun(&CrashTrace{LastRun: domain.LastRun{Trace: trace, Truncated: true}}); err != nil {
			t.Fatal(err)
		}
		if !b.node.Status().LastRunCrashed {
			t.Fatal("the status doesn't say the last run crashed")
		}
		if d := b.node.Diagnose(ctx, true); d.LastRun.Trace != trace || !d.LastRun.Truncated || d.LastRun.Unreadable != "" || !d.Status.LastRunCrashed {
			t.Fatalf("root: %+v", d.LastRun)
		}
		if d := b.node.Diagnose(ctx, false); d.LastRun != (domain.LastRun{Unreadable: UnreadableRootOnly}) || !d.Status.LastRunCrashed {
			t.Fatalf("not root: %+v", d.LastRun)
		}

		// A trace that wasn't read isn't a crash, and why is root's too.
		if err := b.node.KeepLastRun(&CrashTrace{LastRun: domain.LastRun{Unreadable: "hard-linked"}}); err != nil {
			t.Fatal(err)
		}
		if st := b.node.Status(); st.LastRunCrashed || !st.LastRunUnreadable {
			t.Fatalf("an unread trace: %+v", st)
		}
		if d := b.node.Diagnose(ctx, false); d.LastRun != (domain.LastRun{Unreadable: UnreadableRootOnly}) {
			t.Fatalf("not root: %+v", d.LastRun)
		}
		if d := b.node.Diagnose(ctx, true); d.LastRun.Unreadable != "hard-linked" {
			t.Fatalf("root: %+v", d.LastRun)
		}
	})
}

func (i *inspected) names() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]string(nil), i.asked...)
}

func withInspector(i *inspected) deviceOpt {
	return deviceOpt{prepare: func(_ *Config, p *Platform) { p.Inspect = i.inspector() }}
}

func TestDiagnoseReadsTheTUNTheDataPlaneRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		insp := &inspected{report: netcfg.InterfaceReport{Index: 7, MTU: 1328, Up: true, Running: true, Addrs: []netip.Prefix{netip.MustParsePrefix("100.64.0.2/10")}}}
		b := startDevice(t, s, reg, false, withInspector(insp))
		ctx := context.Background()

		// Disconnected: no TUN to read, and the snapshot says so rather than
		// showing an empty one.
		b.tunnel(t, domain.ConnectionStopped)
		d := b.node.Diagnose(ctx, true)
		if d.TUN.Unreadable != UnreadableNoTUN || d.TUN.Name != "" || len(insp.names()) != 0 {
			t.Fatalf("disconnected: TUN %+v, inspector asked for %q", d.TUN, insp.names())
		}
		if d.Status.Connection != domain.ConnectionStopped || d.Status.Space != s.id {
			t.Fatalf("disconnected: status %+v", d.Status)
		}
		if d.LastApply.Unreadable != UnreadableNoApply || len(d.LastApply.Trace.Steps) != 0 {
			t.Fatalf("disconnected: last apply %+v", d.LastApply)
		}

		if err := b.node.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		b.tunnel(t, domain.ConnectionRunning)
		d = b.node.Diagnose(ctx, true)
		if d.Status.Connection != domain.ConnectionRunning || d.Status.DataPlane == nil {
			t.Fatalf("connected: status %+v", d.Status)
		}
		asked := insp.names()
		if len(asked) != 1 || asked[0] == "" {
			t.Fatalf("connected: the inspector was asked for %q", asked)
		}
		if d.TUN.Unreadable != "" || d.TUN.Name != asked[0] || d.TUN.MTU != 1328 || d.TUN.Index != 7 || !d.TUN.Up || len(d.TUN.Addrs) != 1 {
			t.Fatalf("connected: TUN %+v", d.TUN)
		}
		// The data plane's map applied: its steps, the route table's last.
		if a := d.LastApply; a.Unreadable != "" || a.Trace.Failed != "" || len(a.Trace.Steps) < 5 ||
			a.Trace.Steps[0].Step != dataplane.StepSection || a.Trace.Steps[len(a.Trace.Steps)-1].Step != dataplane.StepRouteTable || a.Trace.Started.IsZero() {
			t.Fatalf("connected: last apply %+v", a)
		}

		// What the host couldn't show comes through as the reader said it.
		insp.report = netcfg.InterfaceReport{Unreadable: "route ip+net: no such network interface"}
		if d = b.node.Diagnose(ctx, true); d.TUN.Unreadable != insp.report.Unreadable || d.TUN.Name != "" {
			t.Fatalf("an unreadable TUN: %+v", d.TUN)
		}
	})
}

// TestDiagnosticsHoldNoSecret takes a connected device's snapshot and
// looks in every string and byte field of it for the device's private
// keys and its links' credentials, in hex, base64 and raw.
func TestDiagnosticsHoldNoSecret(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		insp := &inspected{report: netcfg.InterfaceReport{MTU: 1328, Up: true}}
		b := startDevice(t, s, reg, true, withInspector(insp))
		b.tunnel(t, domain.ConnectionRunning)
		d := b.node.Diagnose(context.Background(), true)
		if d.Status.DataPlane == nil || d.TUN.Name == "" {
			t.Fatalf("the snapshot holds no data plane to look in: %+v", d)
		}

		var secrets []string
		for _, b := range [][]byte{s.b.Map[:], s.b.WireGuard[:], s.secret} {
			secrets = append(secrets, hex.EncodeToString(b), base64.StdEncoding.EncodeToString(b),
				base64.RawStdEncoding.EncodeToString(b), base64.RawURLEncoding.EncodeToString(b))
		}
		secrets = append(secrets, string(s.secret))
		leaves := snapshotLeaves(reflect.ValueOf(d))
		if len(leaves) < 10 {
			t.Fatalf("only %d values in the snapshot: %q", len(leaves), leaves)
		}
		for _, l := range leaves {
			for _, sec := range secrets {
				if strings.Contains(l, sec) {
					t.Errorf("the snapshot holds a secret: %q", l)
				}
			}
		}
	})
}

// snapshotLeaves are v's values as text: strings and Stringers as they
// are, bytes (arrays and slices) in hex and base64, numbers as numbers.
func snapshotLeaves(v reflect.Value) []string {
	if !v.IsValid() {
		return nil
	}
	if s, ok := v.Interface().(fmt.Stringer); ok && v.Kind() != reflect.Pointer && v.Kind() != reflect.Struct {
		return []string{s.String()}
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return nil
		}
		return snapshotLeaves(v.Elem())
	case reflect.String:
		return []string{v.String()}
	case reflect.Array, reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			b := make([]byte, v.Len())
			reflect.Copy(reflect.ValueOf(b), v)
			return []string{hex.EncodeToString(b), base64.StdEncoding.EncodeToString(b), string(b)}
		}
		var out []string
		for i := range v.Len() {
			out = append(out, snapshotLeaves(v.Index(i))...)
		}
		return out
	case reflect.Map:
		var out []string
		for _, k := range v.MapKeys() {
			out = append(out, snapshotLeaves(k)...)
			out = append(out, snapshotLeaves(v.MapIndex(k))...)
		}
		return out
	case reflect.Struct:
		if s, ok := v.Interface().(fmt.Stringer); ok {
			return []string{s.String()}
		}
		var out []string
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				out = append(out, snapshotLeaves(v.Field(i))...)
			}
		}
		return out
	}
	return []string{fmt.Sprint(v.Interface())}
}

// TestAServersSnapshotSaysItIsOne: a server's data planes run in its
// workers, so its TUN and last Apply say so, not "the data plane is
// down"; its host parts are read like a device's.
func TestAServersSnapshotSaysItIsOne(t *testing.T) {
	s := newTestSpace(t)
	plat := testPlatform()
	insp := &inspected{}
	plat.Inspect = insp.inspector()
	n, err := Prepare(serverConfig(s.nodeDir(t, s.a, 1)), Logs{}, plat)
	if err != nil {
		t.Fatal(err)
	}
	d := n.Diagnose(context.Background(), true)
	if !d.Status.ClosedOff() || d.TUN.Unreadable != UnreadableClosedOff || d.LastApply.Unreadable != UnreadableClosedOff ||
		len(insp.names()) != 0 || !d.HostParts || insp.reads() != 4 {
		t.Fatalf("%+v; TUN asked for %q, %d host reads", d, insp.names(), insp.reads())
	}
}
