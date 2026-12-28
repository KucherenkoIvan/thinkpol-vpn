//go:build lab

package lab_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
)

// TestDevicesFollowTheSpacesDefaults: the next map turns the kill switch on for every
// device. Where nobody chose it goes on, and a disconnected device gets nothing out;
// one whose member turned it off, and one whose config.json has it off, stay open. A
// machine that joined by a link takes the space's local network. The map after that has
// no defaults, and all of it is as before.
func TestDevicesFollowTheSpacesDefaults(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, joinerTopology)
	// phone is device-c: its file says off, as device-b's member does.
	nobody, chose, file, joined, server := l.Node(lab.DeviceA), l.Node(lab.DeviceB), l.Node(phone), l.Node(laptop), l.Node(lab.Server1)
	space := newHome(t, l, linksettings.UDP)
	space.builder.MustExec(t, "sh", "-ec", `cd /tmp/m0
		thinkpol keygen -out keys device-c >/dev/null
		sed -i 's/^paths:/  - name: device-c\n\npaths:\n  - [device-c, server-1]/' spec.yaml`)
	envelope, _ := space.build(t)
	for name, n := range map[string]*lab.Node{"server-1": server, "device-a": nobody, "device-b": chose, "device-c": file} {
		space.install(t, n, name, envelope)
	}
	configure(t, file, `{"defaults": {"kill_switch": false}}`)
	for _, n := range []*lab.Node{server, nobody, chose, file, joined} {
		startUp(t, n)
	}
	devices := []*lab.Node{nobody, chose, file}
	for _, n := range devices {
		waitStatusFor(t, n, 90*time.Second, nil, tunnelRunning, linkUp)
	}
	chose.MustExec(t, "thinkpol", "kill-switch", "off")

	waitStatus(t, joined, problem("no_space"))
	window := joined.Start(t, "thinkpol", "join", space.newLink(t, "ann", lab.Server1), "-name", "anns-laptop")
	code := shownCode(t, window)
	space.asks(t, code)
	space.mustTpolAdmin(t, append([]string{"link", "approve", "ann", "-name", "anns-laptop"}, strings.Fields(code)...)...)
	ends(t, window, true, "Joined.")
	devices = append(devices, joined)

	says := func(n *lab.Node, option, want string) {
		t.Helper()
		if got := n.MustExec(t, "thinkpol", option); !strings.HasPrefix(got, option+": ") || !strings.HasSuffix(got, want+"\n") {
			t.Errorf("%s says %q, want %q", n.Name, got, want)
		}
	}
	take := func(envelope []byte, version string) {
		t.Helper()
		putMap(t, server, envelope)
		for _, n := range devices {
			waitStatusFor(t, n, 90*time.Second, nil, mapApplied(version), linkUp)
		}
	}
	// outside is a machine that no kill switch lets through.
	outside := l.Node(lab.Camouflage).IPv4(lab.NetWorld)
	disconnected := func(n *lab.Node, open bool) {
		t.Helper()
		n.MustExec(t, "thinkpol", "disconnect")
		if open {
			ping(t, n, outside)
		} else {
			noPing(t, n, "-c", "5", "-i", "0.2", "-W", "2", outside.String())
		}
		n.MustExec(t, "thinkpol", "connect")
		waitStatusFor(t, n, 90*time.Second, nil, tunnelRunning, linkUp)
	}
	says(nobody, "kill-switch", "; built in")
	says(joined, "local-network", "; built in")

	plain := space.spec
	space.builder.MustExec(t, "sh", "-ec", `cd /tmp/m0 && sed 's/^  - name: \(device-.\|anns-laptop\)$/&\n    defaults: {kill_switch: true, allow_local_network: true}/' spec.yaml >defaults.yaml`)
	space.spec = "defaults.yaml"
	take(space.build(t))
	says(nobody, "kill-switch", "; from the space")
	says(chose, "kill-switch", "; chosen here")
	says(file, "kill-switch", "; from this machine's config.json")
	says(joined, "kill-switch", "; chosen here")
	says(joined, "local-network", "; from the space")
	if got := joined.MustExec(t, "thinkpol", "local-network"); !strings.Contains(got, ": on") {
		t.Errorf("the joined machine's local network: %q", got)
	}
	disconnected(nobody, false)
	disconnected(chose, true)
	disconnected(file, true)

	space.spec = plain
	take(space.build(t))
	says(nobody, "kill-switch", "; built in")
	says(joined, "local-network", "; built in")
	disconnected(nobody, true)
	disconnected(joined, false)
}

// TestTwoNodesCheckTheirQuietLinkAsTheMapSays: device-a and server-1 take a map that has
// them check an idle link every 16 to 20 s, over the 5 to 14 s of udp, and the link
// they have does so.
func TestTwoNodesCheckTheirQuietLinkAsTheMapSays(t *testing.T) {
	t.Parallel()
	k := upLink(t, linksettings.UDP, "", everyPacket)
	k.router.MustExec(t, "sh", "-ec", `sed 's/^  - name: \(server-1\|device-a\)$/&\n    defaults: {transports: {udp: {idle_check: {min: 16s, max: 20s}}}}/' `+k.space.spec+` >/tmp/m0/quiet.yaml`)
	k.space.spec = "quiet.yaml"
	envelope, version := k.space.build(t)
	putMap(t, k.server, envelope)
	putMap(t, k.dev, envelope)
	waitLog(t, k.serverUp, workerApplied(version))
	waitStatus(t, k.dev, mapApplied(version), linkUp)
	from := len(k.capture.Packets())
	var gaps []time.Duration
	lab.Eventually(t, 5*time.Minute, func() error {
		// The first may have begun before the map; one after it is over udp's own 14 s.
		if gaps = idleGaps(k.capture.Packets()[from:]); len(gaps) < 2 {
			return fmt.Errorf("%d idle intervals so far, want 2", len(gaps))
		}
		return nil
	})
	t.Logf("idle intervals %v", gaps)
	for _, g := range gaps[1:] {
		if g < 16*time.Second-100*time.Millisecond || g > 20*time.Second+loadSlack {
			t.Errorf("an idle exchange %v after the one before, want 16 s to 20 s", g)
		}
	}
}
