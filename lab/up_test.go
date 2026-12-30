//go:build lab

package lab_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/netip"
	"path"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// Where a node's files are (docs/design/configuration.md "Four places").
const (
	configPath = "/etc/thinkpol/config.json"
	dataDir    = "/var/lib/thinkpol"
	spaceDir   = dataDir + "/space"
	seedDir    = spaceDir + "/seeds"
	blobDir    = "/var/cache/thinkpol/blobs"
)

// writePrivate writes one of a node's files as the node takes it: 0600, in a
// directory that is 0700.
func writePrivate(t *testing.T, n *lab.Node, file string, data []byte) {
	t.Helper()
	n.MustExec(t, "install", "-d", "-m", "700", path.Dir(file))
	n.WriteFile(t, file, data)
	n.MustExec(t, "chmod", "600", file)
}

// seedList puts a list where a server's provisioning does, and returns its file
// name there and in a device's cache.
func seedList(t *testing.T, server *lab.Node, list []byte) string {
	t.Helper()
	sum := sha256.Sum256(list)
	name := hex.EncodeToString(sum[:])
	writePrivate(t, server, seedDir+"/"+name, list)
	return name
}

// m0Space is the lab's M0 space (lab/maps/m0.yaml), made on a node outside
// it, the way the space's admin would.
type m0Space struct {
	builder *lab.Node
	env     []string
	ula     netip.Prefix
	spec    string // the map spec on the builder
}

func newM0Space(t *testing.T, builder, server *lab.Node) *m0Space {
	t.Helper()
	return newM0SpaceOn(t, builder, server, lab.NetServers)
}

// newM0SpaceOn is newM0Space with server-1's addresses on network.
func newM0SpaceOn(t *testing.T, builder, server *lab.Node, network string) *m0Space {
	t.Helper()
	s := &m0Space{builder: builder, spec: "/src/lab/maps/m0.yaml", env: []string{
		"SERVER_1_IPV4=" + server.IPv4(network).String(),
		"SERVER_1_IPV6=" + server.IPv6(network).String(),
	}}
	builder.MustExec(t, "sh", "-ec", `mkdir -p /tmp/m0 && cd /tmp/m0
		tpol-admin space keygen -out keys >/dev/null
		thinkpol keygen -out keys server-1 device-a device-b >/dev/null`)
	m := regexp.MustCompile(`ipv6-network: "([^"]+)"`).FindStringSubmatch(builder.MustExec(t, "cat", "/tmp/m0/keys/space.key"))
	if m == nil {
		t.Fatal("no IPv6 network in space.key")
	}
	s.ula = netip.MustParsePrefix(m[1])
	return s
}

// build makes a new map version and returns it
// and its version.
func (s *m0Space) build(t *testing.T) ([]byte, string) {
	t.Helper()
	return s.make(t, "build")
}

// make makes the space's next map with `tpol-admin map` and command, "build" or
// "rotate" and its flags.
func (s *m0Space) make(t *testing.T, command string) ([]byte, string) {
	t.Helper()
	out := s.builder.MustExec(t, append(append([]string{"env"}, s.env...),
		"sh", "-ec", "cd /tmp/m0 && tpol-admin map "+command+" -keys keys -out map.bin "+s.spec)...)
	v := regexp.MustCompile(`map version (\d+)`).FindStringSubmatch(out)
	if v == nil {
		t.Fatalf("build said %q", out)
	}
	return s.file(t, "map.bin"), v[1]
}

func (s *m0Space) file(t *testing.T, name string) []byte {
	t.Helper()
	return fileOf(t, s.builder, "/tmp/m0/"+name)
}

func fileOf(t *testing.T, n *lab.Node, path string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(n.MustExec(t, "base64", "-w0", path))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// install gives a node its files: its own key, the space's trust, the map and the
// lab's default config.json for it (configure).
func (s *m0Space) install(t *testing.T, n *lab.Node, name string, envelope []byte) {
	t.Helper()
	installSpace(t, n, s.file(t, "keys/"+name+".key"), s.file(t, "keys/space.pub"), envelope)
}

func installSpace(t *testing.T, n *lab.Node, key, trust, envelope []byte) {
	t.Helper()
	n.MustExec(t, "install", "-d", "-m", "700", dataDir) // a confined node's is a tmpfs, everyone's
	writePrivate(t, n, spaceDir+"/node.key", key)
	writePrivate(t, n, spaceDir+"/space.pub", trust)
	configure(t, n)
	putMap(t, n, envelope)
}

// putMap replaces a node's map the way a map arrives: written aside, then
// renamed over the old one.
func putMap(t *testing.T, n *lab.Node, envelope []byte) {
	t.Helper()
	n.WriteFile(t, "/tmp/map.new", envelope)
	n.MustExec(t, "sh", "-ec", `install -m 600 /tmp/map.new `+spaceDir+`/.map.new && mv -f `+spaceDir+`/.map.new `+spaceDir+`/map.bin`)
}

func (s *m0Space) overlay(n byte) (netip.Addr, netip.Addr) {
	v6 := s.ula.Addr().As16()
	v6[15] = n
	return netip.AddrFrom4([4]byte{100, 64, 0, n}), netip.AddrFrom16(v6)
}

func ping(t *testing.T, from *lab.Node, to netip.Addr) {
	t.Helper()
	lab.Eventually(t, 60*time.Second, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := from.Exec(ctx, "ping", "-c", "1", "-W", "1", to.String())
		return err
	})
}

func waitLog(t *testing.T, p *lab.Process, pattern string) {
	t.Helper()
	re := regexp.MustCompile(pattern)
	lab.Eventually(t, 60*time.Second, func() error {
		if !re.MatchString(p.Output()) {
			return fmt.Errorf("no %q in the log yet", pattern)
		}
		return nil
	})
}

// followLog follows the log of a node that runs closed off: in container mode it writes none to stderr.
func followLog(t *testing.T, n *lab.Node) *lab.Process {
	t.Helper()
	waitStatus(t, n, closedOff(true))
	return n.Start(t, "thinkpol", "logs", "-n", "1000", "-f")
}

// workerApplied matches the log line of a server's worker applying map
// version, any version if it is "". The status has no worker's map version:
// a server's map_version is the supervisor's, which its workers apply
// after.
func workerApplied(version string) string {
	if version == "" {
		return `worker space=\S+ .*msg="map applied"`
	}
	return `worker space=\S+ .*msg="map applied" .*version=` + version + ` `
}

// TestUpRunsTheM0Space brings the space of lab/maps/m0.yaml up with `thinkpol up` on every
// node (server-1 as a supervisor with a sandboxed worker, the devices in
// mode tunnel), pings across it, moves it to a new map by file change and
// by SIGHUP, and stops it, leaving nothing behind.
func TestUpRunsTheM0Space(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, twoDeviceTopology)
	server, devA, devB := l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.DeviceB)
	space := newM0Space(t, l.Node(lab.Router), server)
	envelope, v1 := space.build(t)
	nodes := map[string]*lab.Node{"server-1": server, "device-a": devA, "device-b": devB}
	resolvConf := map[string]string{}
	for name, n := range nodes {
		space.install(t, n, name, envelope)
		resolvConf[name] = n.MustExec(t, "cat", "/etc/resolv.conf")
		n.MustExec(t, "touch", "/tmp/before-up")
	}

	up := map[string]*lab.Process{
		"server-1": startUp(t, server),
		"device-a": startUp(t, devA),
		// device-b takes new maps on SIGHUP only.
		"device-b": startUpEnv(t, devB, onSIGHUPOnly),
	}
	waitStatus(t, server, closedOff(true))
	waitStatus(t, devA, closedOff(false))
	waitLog(t, up["server-1"], workerApplied(v1))

	s4, s6 := space.overlay(1)
	a4, a6 := space.overlay(2)
	b4, b6 := space.overlay(3)
	pingAll := func(t *testing.T) {
		t.Helper()
		ping(t, devA, s4) // the server, in its worker's namespace
		ping(t, devA, s6)
		ping(t, devA, b4) // device to device, relayed by the server
		ping(t, devA, b6)
		ping(t, devB, a4)
		ping(t, devB, a6)
		ping(t, devB, s4)
	}
	pingAll(t)
	for _, n := range nodes {
		waitStatus(t, n, mapApplied(v1))
	}
	// What a stop must take away is there while it runs.
	devA.MustExec(t, "ip", "link", "show", "thinkpol0")
	server.MustExec(t, "ip", "link", "show", "tp-space0")
	server.MustExec(t, "nft", "list", "table", "inet", "thinkpol-supervisor")
	server.MustExec(t, "pgrep", "-f", "thinkpol worker")

	// A new map: the server and device-a notice the file, device-b is told.
	envelope, v2 := space.build(t)
	for _, n := range nodes {
		putMap(t, n, envelope)
	}
	devB.MustExec(t, "pkill", "-HUP", "-f", "thinkpol up")
	for _, n := range nodes {
		waitStatus(t, n, mapApplied(v2))
	}
	waitLog(t, up["server-1"], workerApplied(v2))
	waitLog(t, up["device-b"], "reload requested")
	pingAll(t)

	for name, p := range up {
		if err := p.Stop(); err != nil {
			t.Errorf("%s: thinkpol up exited with %v:\n%s", name, err, p.Output())
		}
	}
	for name, n := range nodes {
		t.Run("left behind on "+name, func(t *testing.T) {
			if out := n.MustExec(t, "ip", "-o", "link", "show"); strings.Contains(out, "thinkpol0") || strings.Contains(out, "tp-space") {
				t.Errorf("links left:\n%s", out)
			}
			for _, proto := range []string{"84", "85", "86"} {
				for _, family := range []string{"-4", "-6"} {
					if out := n.MustExec(t, "ip", family, "route", "show", "table", "all", "proto", proto); out != "" {
						t.Errorf("routes of proto %s left:\n%s", proto, out)
					}
				}
			}
			for _, family := range []string{"-4", "-6"} {
				for _, line := range strings.Split(strings.TrimSpace(n.MustExec(t, "ip", family, "rule")), "\n") {
					if prio, _, _ := strings.Cut(line, ":"); prio != "0" && prio != "32766" && prio != "32767" {
						t.Errorf("rule left: %s", line)
					}
				}
			}
			if out := n.MustExec(t, "nft", "list", "tables"); strings.Contains(out, "thinkpol") {
				t.Errorf("nftables tables left:\n%s", out)
			}
			// pgrep exits 1, silently, for no match; 2 and 3 are its own
			// errors.
			if res, err := execResult(n, execTimeout, "pgrep", "-af", "thinkpol (up|worker)"); err == nil {
				t.Errorf("processes left:\n%s", res.Stdout)
			} else if res.ExitCode != 1 || res.Stdout != "" || res.Stderr != "" {
				t.Fatalf("pgrep: %v\n%s", err, res.Stderr)
			}
			if out := n.MustExec(t, "ip", "netns", "list"); out != "" {
				t.Errorf("namespaces left:\n%s", out)
			}
			if out := n.MustExec(t, "sh", "-c", "cd "+dataDir+" && find . | sort; ls -A /etc/thinkpol"); out != ".\n./space\n./space/map.bin\n./space/node.key\n./space/space.pub\nconfig.json\n" {
				t.Errorf("the node's files:\n%s", out)
			}
			// A device's OS resolved through the node while it ran, and
			// resolves as before once it stopped.
			if conf := n.MustExec(t, "cat", "/etc/resolv.conf"); conf != resolvConf[name] {
				t.Errorf("resolv.conf not restored:\n%s", conf)
			}
			// Nothing else on disk either: no logs, no pid or lock files
			// (the test's own map replacements aside).
			out := n.MustExec(t, "sh", "-c", `find / -xdev -newer /tmp/before-up \( -type f -o -type s -o -type p \) `+
				`-not -path '/proc/*' -not -path '/sys/*' -not -path '/dev/*' -not -path '/run/*' -not -path '/tmp/*' `+
				`-not -path '`+spaceDir+`/map.bin' -not -path /etc/resolv.conf -print`)
			if out != "" {
				t.Errorf("files written while it ran:\n%s", out)
			}
		})
	}
}
