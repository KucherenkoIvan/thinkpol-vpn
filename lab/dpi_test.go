//go:build lab

package lab_test

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// The link every carrier's traffic crosses: the delay is one way's.
const dpiLink = "delay 20ms rate 20mbit loss 0.2% limit 200"

// The carriers. A real browser going straight to the camouflage site is
// what ours are compared with. The plain WireGuard and TLS tunnels are what
// the tools must catch, or their silence about ours says nothing.
const (
	carrierBrowser   = "browser, no tunnel"
	carrierWireGuard = "plain WireGuard"
	carrierTLSinTLS  = "a plain TLS tunnel"
	carrierUDP       = "udp"
	carrierReality   = "reality"
	carrierCoalesce  = "reality, coalescing"
)

var dpiCarriers = []string{carrierBrowser, carrierWireGuard, carrierTLSinTLS, carrierUDP, carrierReality, carrierCoalesce}

// The loads, each a page the browser opens (dpiPages).
var dpiLoads = []string{"browse", "bulk"}

// TestOutsideTools shows what traffic-inspection tools we didn't write
// call each transport's traffic, and puts its records beside a real
// browser's. The same Chrome loads the same pages from the same site every
// time, over a link with delay, loss and a rate limit: straight, or through
// a tunnel. It fails when a tool takes reality for a tunnel, or misses
// what it is known to catch; the rest is for a person to read (make lab-dpi).
func TestOutsideTools(t *testing.T) {
	t.Parallel()
	var r dpiReport
	t.Run("labs", func(t *testing.T) {
		t.Run("controls", func(t *testing.T) {
			t.Parallel()
			k := newDPILab(t, &r)
			site := k.site.Addr()
			k.measure(carrierBrowser, site, k.site, func() {})
			k.measure(carrierTLSinTLS, k.server4, k.startTLSTunnel(), func() {})
			k.measure(carrierWireGuard, k.server4, k.startWireGuard(), func() {}) // last: it goes on sending after its load
		})
		t.Run("udp", func(t *testing.T) {
			t.Parallel()
			k := newDPILab(t, &r)
			k.measure(carrierUDP, k.server4, k.startServer("/src/lab/maps/m0.yaml", "off"), k.startDevice)
		})
		for carrier, coalesce := range map[string]string{carrierReality: "off", carrierCoalesce: "on"} {
			t.Run("reality coalesce="+coalesce, func(t *testing.T) {
				t.Parallel()
				k := newDPILab(t, &r)
				k.measure(carrier, k.server4, k.startServer("/src/lab/maps/reality.yaml", coalesce), k.startDevice)
			})
		}
	})
	t.Logf("what each tool calls the traffic:\n%s", r.verdicts())
	t.Logf("TLS records (datagrams for udp and WireGuard) as they crossed the link:\n%s", r.messages())
	for _, row := range r.rows {
		for tool, calls := range row.calls {
			tunnel := row.carrier == carrierWireGuard
			switch row.carrier {
			case carrierUDP:
				continue // whatever they call it
			case carrierTLSinTLS:
				if tool == "OpenGFW" {
					continue // its analyzer for TLS in TLS misses this one
				}
				tunnel = true
			}
			if calls.tunnel != tunnel || !tunnel && !calls.tls {
				t.Errorf("%s calls %s (%s) %s, want a tunnel: %v", tool, row.carrier, row.load, calls, tunnel)
			}
		}
	}
}

// dpiLab is device-a, server-1 in container mode, so that a site can listen
// on its overlay address, and the camouflage site, with dpiLink between
// device-a and either.
type dpiLab struct {
	t                   *testing.T
	report              *dpiReport
	router, dev, server *lab.Node
	site                netip.AddrPort // the camouflage site
	dev4, server4       netip.Addr
	space               *m0Space
	version             string
	up                  *lab.Process // device-a's agent
	runs                int
}

func newDPILab(t *testing.T, r *dpiReport) *dpiLab {
	t.Helper()
	l := lab.StartOwnSlot(t, lab.Upstream().WithConfined(lab.Server1).Only(lab.Router, lab.DeviceA, lab.Server1, lab.Camouflage))
	router, dev, server, camouflage := l.Node(lab.Router), l.Node(lab.DeviceA), l.Node(lab.Server1), l.Node(lab.Camouflage)
	k := &dpiLab{t: t, report: r, router: router, dev: dev, server: server,
		dev4: dev.IPv4(lab.NetDevices), server4: server.IPv4(lab.NetRelay), site: lab.StartCamouflage(t, l)[0]}
	// One segment per skb on the senders, so the router queues, drops and
	// captures packets as a real path does, not GSO super-packets.
	for n, network := range map[*lab.Node]string{dev: lab.NetDevices, server: lab.NetRelay, camouflage: lab.NetWorld} {
		n.MustExec(t, "ip", "link", "set", "dev", n.Interface(network), "gso_max_segs", "1")
	}
	k.shape(dpiLink)
	writePages(t, camouflage, "/var/www/html")
	writePages(t, server, "/tmp/site")
	server.WriteFile(t, "/tmp/site.conf", []byte(tunnelledSite))
	server.Start(t, "nginx", "-c", "/tmp/site.conf", "-g", "daemon off;")
	waitListeners(t, server, tunnelledPort, 1)
	return k
}

// shape makes the router's side of every link what netem says.
func (k *dpiLab) shape(netem string) {
	k.t.Helper()
	for _, network := range []string{lab.NetDevices, lab.NetRelay, lab.NetWorld} {
		k.router.MustExec(k.t, "sh", "-c", "tc qdisc replace dev "+k.router.Interface(network)+" root netem "+netem)
	}
}

// tunnelledSite is the site behind the tunnels: the camouflage site's own
// settings, on every address of server-1, whose root's nginx can't change a
// file's owner.
const (
	tunnelledPort = 8443
	tunnelledSite = `user root;
worker_processes 1;
pid /tmp/nginx.pid;
error_log stderr;
events {}
http {
  access_log off;
  client_body_temp_path /tmp/nginx;
  proxy_temp_path /tmp/nginx;
  fastcgi_temp_path /tmp/nginx;
  uwsgi_temp_path /tmp/nginx;
  scgi_temp_path /tmp/nginx;
  server {
    listen 8443 ssl http2;
    server_name camouflage.example.net;
    ssl_certificate /etc/lab/camouflage/cert.pem;
    ssl_certificate_key /etc/lab/camouflage/key.pem;
    ssl_protocols TLSv1.2 TLSv1.3;
    root /tmp/site;
  }
}
`
)

// dpiPages are the loads' pages: browse is four pages' worth of objects,
// a person's pause between them; bulk is one download. The number is an
// object's size in KB.
var dpiPages = map[string][][]int{
	"browse": {{30}, {12, 60, 90, 8, 25}, {45}, {5, 180, 20, 9, 70, 33}, {25}, {110, 14, 6, 48}, {60}, {15, 240, 30}},
	"bulk":   {{10000}},
}

func writePages(t *testing.T, n *lab.Node, dir string) {
	t.Helper()
	for load, waves := range dpiPages {
		list, err := json.Marshal(waves)
		if err != nil {
			t.Fatal(err)
		}
		n.WriteFile(t, dir+"/"+load+".html", fmt.Appendf(nil, `<!doctype html><title>lab</title><script>
(async () => {
  const from = performance.getEntriesByType("navigation")[0].fetchStart;
  let until, asked = from, waited = 0;
  for (const [i, wave] of %s.entries()) {
    if (i && i %% 2 == 0) {
      await new Promise(r => setTimeout(r, 1500));
      asked = performance.now();
    }
    await Promise.all(wave.map(kb => fetch(kb + ".bin", {cache: "no-store"}).then(r => r.arrayBuffer())));
    until = performance.now();
    waited += until - asked;
    asked = until;
  }
  console.log("lab: the page is done", performance.timeOrigin + from, performance.timeOrigin + until, waited);
})();
</script>`, list))
		for _, kb := range slices.Concat(waves...) {
			n.MustExec(t, "sh", "-ec", fmt.Sprintf("head -c %d /dev/urandom > %s/%d.bin", kb*1000, dir, kb))
		}
	}
}

// measure captures each load over carrier, on connections of its own, from
// before device-a's end starts, and adds what the tools call it and its
// records while the page loaded to the report. The browser reaches the site at to.
func (k *dpiLab) measure(carrier string, peer netip.Addr, to netip.AddrPort, start func()) {
	t := k.t
	t.Helper()
	for _, load := range dpiLoads {
		c := k.router.Capture(t, fmt.Sprintf("outbound and host %s and host %s", k.dev4, peer))
		start()
		page := k.browse(load, to)
		if k.up != nil {
			_ = k.up.Stop()
		}
		packets := complete(t, c)
		row := dpiRow{carrier: carrier, load: load, calls: k.judge(packets)}
		read := appRecords
		if carrier == carrierUDP || carrier == carrierWireGuard {
			read = datagrams
		}
		within := func(m message) bool { return m.at.After(page.from) && !m.at.After(page.until) }
		row.up = keep(read(packets, k.dev4, peer), within)
		row.down = keep(read(packets, peer, k.dev4), within)
		if len(row.down) == 0 {
			t.Fatalf("%s, %s: nothing from the server in the capture", carrier, load)
		}
		k.report.add(row)
	}
}

func keep(in []message, want func(message) bool) (out []message) {
	for _, m := range in {
		if want(m) {
			out = append(out, m)
		}
	}
	return out
}

// datagrams are the UDP payloads the node at src sent the one at dst.
func datagrams(packets []lab.Packet, src, dst netip.Addr) (out []message) {
	for _, p := range packets {
		if p.Proto == lab.ProtoUDP && p.Src == src && p.Dst == dst {
			out = append(out, message{len(p.Payload), p.Time})
		}
	}
	return out
}

// pageLoad is a page's load as Chrome saw it, by the machine's clock, which
// the captures use too: from when it began to fetch the page to the last
// object's last byte. waited leaves out the pauses the page itself makes.
type pageLoad struct {
	from, until time.Time
	waited      time.Duration
}

var pageDone = regexp.MustCompile(`lab: the page is done ([0-9.]+) ([0-9.]+) ([0-9.]+)`)

// browse opens a load's page in a fresh Chrome on device-a, for which the
// site's name leads to to, and waits until the page has loaded everything.
func (k *dpiLab) browse(load string, to netip.AddrPort) pageLoad {
	k.t.Helper()
	k.runs++
	netLog := fmt.Sprintf("/tmp/chrome-%d.json", k.runs)
	p := k.dev.Start(k.t, "/usr/lib/chrome/chrome-headless-shell", "--no-sandbox", "--disable-gpu", "--disable-dev-shm-usage",
		"--disable-background-networking", "--ignore-certificate-errors", "--enable-logging=stderr", "--remote-debugging-port=0",
		fmt.Sprintf("--user-data-dir=/tmp/chrome-%d", k.runs),
		"--log-net-log="+netLog,
		fmt.Sprintf("--host-resolver-rules=MAP %s %s", lab.CamouflageName, to),
		"https://"+lab.CamouflageName+"/"+load+".html")
	k.t.Cleanup(func() {
		if k.t.Failed() { // Chrome doesn't log why a page didn't load
			out, _ := execRead(k.dev, time.Minute, "sh", "-c", "grep net_error "+netLog+" | cut -c1-300 | tail -20; wc -l "+netLog)
			k.t.Logf("%s over %s: Chrome's network errors:\n%s", load, to, out)
		}
	})
	waitLog(k.t, p, pageDone.String())
	_ = p.Stop()
	var ms [3]float64
	for i, s := range pageDone.FindStringSubmatch(p.Output())[1:] {
		ms[i], _ = strconv.ParseFloat(s, 64)
	}
	at := func(ms float64) time.Time { return time.UnixMicro(int64(ms * 1000)) }
	return pageLoad{at(ms[0]), at(ms[1]), time.Duration(ms[2] * float64(time.Millisecond))}
}

// startServer runs server-1 on the map spec and returns the site's address
// in the overlay.
func (k *dpiLab) startServer(spec, coalesce string) netip.AddrPort {
	t := k.t
	t.Helper()
	k.space = newM0SpaceOn(t, k.router, k.server, lab.NetRelay)
	k.space.spec = spec
	k.space.env = append(k.space.env, "CAMOUFLAGE_IPV4="+k.site.Addr().String())
	envelope, version := k.space.build(t)
	k.version = version
	k.space.install(t, k.server, "server-1", envelope)
	k.space.install(t, k.dev, "device-a", envelope)
	configure(t, k.server, containerIsolation, coalesceConfig(coalesce))
	configure(t, k.dev, coalesceConfig(coalesce))
	up := startUp(t, k.server)
	waitStatusFor(t, k.server, 90*time.Second, nil, inMode("server"), mapApplied(version))
	waitLog(t, up, workerApplied(version))
	s4, _ := k.space.overlay(1)
	return netip.AddrPortFrom(s4, tunnelledPort)
}

// startDevice starts device-a's agent and waits for its link.
func (k *dpiLab) startDevice() {
	k.up = startUp(k.t, k.dev)
	waitStatusFor(k.t, k.dev, 90*time.Second, nil, mapApplied(k.version), linkUp)
	s4, _ := k.space.overlay(1)
	ping(k.t, k.dev, s4)
}

// startWireGuard joins device-a and server-1 by the kernel's WireGuard, and
// returns the site's address in it.
func (k *dpiLab) startWireGuard() netip.AddrPort {
	t := k.t
	t.Helper()
	key := func(n *lab.Node) string {
		return strings.TrimSpace(n.MustExec(t, "sh", "-ec", "umask 077; wg genkey > /tmp/wg.key; wg pubkey < /tmp/wg.key"))
	}
	join := func(n *lab.Node, own, peerKey, other string, more ...string) {
		n.MustExec(t, "ip", "link", "add", "wg0", "type", "wireguard")
		n.MustExec(t, append([]string{"wg", "set", "wg0", "private-key", "/tmp/wg.key", "listen-port", "51820", "peer", peerKey, "allowed-ips", other + "/32"}, more...)...)
		n.MustExec(t, "ip", "addr", "add", own+"/24", "dev", "wg0")
		n.MustExec(t, "ip", "link", "set", "wg0", "up")
	}
	devKey, serverKey := key(k.dev), key(k.server)
	join(k.server, "198.51.100.1", devKey, "198.51.100.2")
	join(k.dev, "198.51.100.2", serverKey, "198.51.100.1", "endpoint", k.server4.String()+":51820")
	return netip.MustParseAddrPort("198.51.100.1:" + fmt.Sprint(tunnelledPort))
}

// startTLSTunnel runs what reality must not look like, a TLS connection
// that carries another one as it is, and returns its end on device-a.
func (k *dpiLab) startTLSTunnel() netip.AddrPort {
	t := k.t
	t.Helper()
	k.server.Start(t, "socat", "OPENSSL-LISTEN:443,fork,reuseaddr,verify=0,cert=/etc/lab/camouflage/cert.pem,key=/etc/lab/camouflage/key.pem",
		fmt.Sprintf("TCP:127.0.0.1:%d", tunnelledPort))
	waitListeners(t, k.server, 443, 1)
	k.dev.Start(t, "socat", "TCP-LISTEN:1443,bind=127.0.0.1,fork,reuseaddr",
		fmt.Sprintf("OPENSSL:%s:443,verify=0,snihost=%s", k.server4, lab.CamouflageName))
	waitListeners(t, k.dev, 1443, 1)
	return netip.MustParseAddrPort("127.0.0.1:1443")
}

// toolCalls is what a tool calls a capture: its names for the flows in it,
// whether it read TLS there, and whether one of the names means a tunnel.
type toolCalls struct {
	names       []string
	tls, tunnel bool
}

func (c toolCalls) String() string { return cmp.Or(strings.Join(c.names, ", "), "nothing") }

func (c *toolCalls) add(name string, tunnel bool) {
	if !slices.Contains(c.names, name) {
		c.names = append(c.names, name)
	}
	c.tls = c.tls || name == "TLS"
	c.tunnel = c.tunnel || tunnel
}

// judge has each tool read packets offline.
func (k *dpiLab) judge(packets []lab.Packet) map[string]toolCalls {
	k.router.WriteFile(k.t, "/tmp/dpi/capture.pcap", ethernetPcap(packets))
	return map[string]toolCalls{"nDPI": k.askNDPI(), "OpenGFW": k.askOpenGFW()}
}

// askNDPI runs nDPI with the heuristics for obfuscated traffic on, which
// its own example configuration for them (obfuscation.conf) sets.
func (k *dpiLab) askNDPI() (c toolCalls) {
	t := k.t
	k.router.MustExec(t, "ndpiReader", "-i", "/tmp/dpi/capture.pcap", "-K", "json", "-k", "/tmp/dpi/ndpi.json", "-q",
		"--cfg=packets_limit_per_flow,255", "-U", "0", "-T", "0", "--cfg=fully_encrypted_heuristic,1",
		"--cfg=tls,dpi.heuristics,0x07", "--cfg=tls,dpi.heuristics.max_packets_extra_dissection,25", "--cfg=openvpn,dpi.heuristics,0x01")
	for line := range strings.Lines(k.router.MustExec(t, "cat", "/tmp/dpi/ndpi.json")) {
		var flow struct {
			NDPI struct {
				Proto      string            `json:"proto"`
				Category   string            `json:"category"`
				Confidence map[string]string `json:"confidence"`
				Risks      map[string]struct {
					Risk string `json:"risk"`
				} `json:"flow_risk"`
			} `json:"ndpi"`
		}
		if err := json.Unmarshal([]byte(line), &flow); err != nil {
			t.Fatalf("nDPI's flow %q: %v", line, err)
		}
		name := flow.NDPI.Proto
		for _, how := range flow.NDPI.Confidence {
			if how != "DPI" {
				name += " (" + how + ")" // guessed from the port, not read from the packets
			}
		}
		c.add(name, flow.NDPI.Category == "VPN")
		for _, r := range flow.NDPI.Risks {
			c.add("risk: "+r.Risk, r.Risk == "Obfuscated Traffic" || r.Risk == "TLS (probably) Not Carrying HTTPS")
		}
	}
	slices.Sort(c.names)
	return c
}

// openGFWRules log what OpenGFW's analyzers find and block nothing.
var openGFWRules = []struct {
	name, expr string
	tunnel     bool
}{
	{"TLS", "tls != nil && tls.req != nil", false},
	{"QUIC", "quic != nil && quic.req != nil", false},
	{"WireGuard", "wireguard != nil", true},
	{"OpenVPN", "openvpn != nil && openvpn.rx_pkt_cnt + openvpn.tx_pkt_cnt > 50", true},
	{"fully encrypted", "fet != nil && fet.yes", true},
	{"Trojan (TLS in TLS)", "trojan != nil && trojan.yes", true},
}

func (k *dpiLab) askOpenGFW() (c toolCalls) {
	t := k.t
	var rules strings.Builder
	for _, r := range openGFWRules {
		fmt.Fprintf(&rules, "- name: %q\n  log: true\n  expr: %s\n", r.name, r.expr)
	}
	k.router.WriteFile(t, "/tmp/dpi/rules.yaml", []byte(rules.String()))
	k.router.WriteFile(t, "/tmp/dpi/config.yaml", []byte("workers:\n  count: 1\n"))
	out := k.router.MustExec(t, "sh", "-ec", "cd /tmp/dpi && OpenGFW -c config.yaml -p capture.pcap -f json rules.yaml 2>&1")
	for line := range strings.Lines(out) {
		var log struct{ Msg, Name string }
		if json.Unmarshal([]byte(line), &log) != nil || log.Msg != "ruleset log" {
			continue
		}
		for _, r := range openGFWRules {
			if r.name == log.Name {
				c.add(r.name, r.tunnel)
			}
		}
	}
	slices.Sort(c.names)
	return c
}

// ethernetPcap is packets as a pcap file of Ethernet frames, the one link
// type both tools read.
func ethernetPcap(packets []lab.Packet) []byte {
	var b bytes.Buffer
	le := binary.LittleEndian
	b.Write(le.AppendUint32(le.AppendUint32(le.AppendUint32(le.AppendUint16(le.AppendUint16(le.AppendUint32(nil, 0xa1b2c3d4), 2), 4), 0), 0), 1<<18))
	b.Write(le.AppendUint32(nil, 1))
	for _, p := range packets {
		n := uint32(14 + len(p.IP))
		b.Write(le.AppendUint32(le.AppendUint32(le.AppendUint32(le.AppendUint32(nil, uint32(p.Time.Unix())), uint32(p.Time.Nanosecond()/1000)), n), n))
		b.Write([]byte{2, 0, 0, 0, 0, 1, 2, 0, 0, 0, 0, 2, 8, 0})
		b.Write(p.IP)
	}
	return b.Bytes()
}

// dpiRow is one load over one carrier.
type dpiRow struct {
	carrier, load string
	calls         map[string]toolCalls // by tool
	up, down      []message
}

type dpiReport struct {
	mu   sync.Mutex
	rows []dpiRow
}

func (r *dpiReport) add(row dpiRow) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows = append(r.rows, row)
	slices.SortFunc(r.rows, func(a, b dpiRow) int {
		return cmp.Or(cmp.Compare(slices.Index(dpiLoads, a.load), slices.Index(dpiLoads, b.load)),
			cmp.Compare(slices.Index(dpiCarriers, a.carrier), slices.Index(dpiCarriers, b.carrier)))
	})
}

func (r *dpiReport) verdicts() string {
	return table("load\tcarrier\tnDPI\tOpenGFW", func(line func(cells ...any)) {
		for _, w := range r.rows {
			line(w.load, w.carrier, w.calls["nDPI"], w.calls["OpenGFW"])
		}
	})
}

func (r *dpiReport) messages() string {
	return table("load\tway\tcarrier\tKB\trecords\ta second\tbytes: p10\tp50\tp90\tmax\tgap ms: p50\tp90\tp99", func(line func(cells ...any)) {
		for _, load := range dpiLoads {
			for _, way := range []string{"down", "up"} {
				for _, w := range r.rows {
					if w.load != load {
						continue
					}
					m := w.down
					if way == "up" {
						m = w.up
					}
					line(append([]any{load, way, w.carrier}, summary(m)...)...)
				}
			}
		}
	})
}

// summary is messages' kilobytes, count, rate while they were being sent,
// sizes and the gaps between them.
func summary(m []message) []any {
	if len(m) == 0 {
		return []any{0, 0}
	}
	slices.SortStableFunc(m, func(a, b message) int { return a.at.Compare(b.at) })
	total := 0
	var sizes []int
	var gaps []time.Duration
	for i, x := range m {
		total += x.size
		sizes = append(sizes, x.size)
		if i > 0 {
			gaps = append(gaps, x.at.Sub(m[i-1].at))
		}
	}
	slices.Sort(sizes)
	slices.Sort(gaps)
	size := func(p int) int { return sizes[(len(sizes)-1)*p/100] }
	gap := func(p int) string {
		if len(gaps) == 0 {
			return "-"
		}
		return fmt.Sprintf("%.1f", gaps[(len(gaps)-1)*p/100].Seconds()*1000)
	}
	rate := float64(len(m)) / max(m[len(m)-1].at.Sub(m[0].at).Seconds(), 0.001)
	return []any{total / 1000, len(m), fmt.Sprintf("%.0f", rate), size(10), size(50), size(90), size(100), gap(50), gap(90), gap(99)}
}

func table(header string, rows func(line func(cells ...any))) string {
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, header)
	rows(func(cells ...any) {
		for i, c := range cells {
			if i > 0 {
				_, _ = fmt.Fprint(w, "\t")
			}
			_, _ = fmt.Fprint(w, c)
		}
		_, _ = fmt.Fprintln(w)
	})
	_ = w.Flush()
	return b.String()
}
