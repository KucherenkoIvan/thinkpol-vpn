//go:build lab

package lab_test

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

func TestTP353Replay(t *testing.T) { tp353(t, "") }

func TestTP353Drip(t *testing.T) { tp353(t, "1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20") }

func tp353(t *testing.T, writes string) {
	l := lab.Start(t, camouflageTopology.WithCleanLinks(
		"what comes after the site closed makes it reset instead: a lost packet would tell the two servers apart"))
	router, dev, server := l.Node(lab.Router), l.Node(lab.DeviceA), l.Node(lab.Server1)
	site := lab.StartCamouflage(t, l)[0]
	space := newM0Space(t, router, server)
	space.spec = "/src/lab/maps/reality.yaml"
	space.env = append(space.env, "CAMOUFLAGE_IPV4="+site.Addr().String())
	envelope, version := space.build(t)
	space.install(t, server, "server-1", envelope)
	space.install(t, dev, "device-a", envelope)
	srv := startUp(t, server)
	waitStatusFor(t, server, 90*time.Second, nil, mapApplied(version))
	waitLog(t, srv, workerApplied(version))

	// The member connects, seen from the router, and goes.
	c := router.Capture(t, "outbound and tcp port 443")
	member := startUp(t, dev)
	waitStatusFor(t, dev, 90*time.Second, nil, tunnelRunning, activeLink("reality"))
	s4, _ := space.overlay(1)
	ping(t, dev, s4)
	_ = member.Stop()
	server4 := server.IPv4(lab.NetServers)
	sent := tcpStreams(complete(t, c), dev.IPv4(lab.NetDevices), server4)
	i := slices.IndexFunc(sent, func(s tcpStream) bool { return len(s.data) > 5 })
	if i < 0 {
		t.Fatal("the member's connection isn't in the capture")
	}
	stream := sent[i].data
	memberHello := stream[:5+int(binary.BigEndian.Uint16(stream[3:]))]
	if len(stream) == len(memberHello) {
		t.Fatal("the member sent nothing after its hello")
	}

	t.Logf("stream %d bytes, hello %d, records %d", len(stream), len(memberHello), recordTypes(stream))
	const runs = 300
	dev.WriteFile(t, "/tmp/probe", stream)
	from := dev.IPv4(lab.NetDevices)
	for _, a := range []netip.AddrPort{site, netip.AddrPortFrom(server4, 443)} {
		c := router.Capture(t, "outbound and tcp port 443")
		_, err := execResult(dev, 5*time.Minute, "sh", "-c", fmt.Sprintf("for i in $(seq %d); do (cat /tmp/probe; for j in %s; do echo xxxxxxxx; done) | nc -w 3 %s %d > /dev/null 2>&1; done", runs, writes, a.Addr(), a.Port()))
		t.Logf("%s: %v", a, err)
		type conn struct {
			start time.Time
			far   string
			ends  []string
			got   int
			lines []string
			first time.Duration
		}
		conns := map[string]*conn{}
		var legs [2][]*conn // the prober's, the server's to the site
		for _, p := range complete(t, c) {
			h := tcpHeader(p)
			fl := h[13]
			leg, port, fromFar := 0, p.SrcPort, false
			switch {
			case p.Src == from:
			case p.Dst == from:
				port, fromFar = p.DstPort, true
			case p.Src == server4 && p.Dst == site.Addr():
				leg = 1
			case p.Src == site.Addr() && p.Dst == server4:
				leg, port, fromFar = 1, p.DstPort, true
			default:
				continue
			}
			k := fmt.Sprint(leg, port)
			cn := conns[k]
			if fl&tcpSYN != 0 && !fromFar {
				cn = &conn{start: p.Time}
				conns[k] = cn
				legs[leg] = append(legs[leg], cn)
			}
			if cn == nil {
				continue
			}
			dir := ">"
			if fromFar {
				dir = "<"
			}
			f := ""
			if fl&tcpFIN != 0 {
				f += "F"
			}
			if fl&tcpRST != 0 {
				f += "R"
			}
			if fromFar && f != "" && len(cn.ends) < 3 {
				cn.ends = append(cn.ends, f)
			}
			if fromFar && len(cn.ends) == 0 {
				cn.got += len(p.Payload)
			}
			if f != "" || len(p.Payload) > 0 {
				cn.lines = append(cn.lines, fmt.Sprintf("%s%s%d@%dus", dir, f, len(p.Payload), p.Time.Sub(cn.start).Microseconds()))
			}
		}
		count := map[string]int{}
		shown := map[string]int{}
		for i, cn := range legs[0] {
			key := "prober sees " + strings.Join(cn.ends[:min(1, len(cn.ends))], ",")
			line := strings.Join(cn.lines, " ")
			if i < len(legs[1]) && len(legs[1]) == len(legs[0]) {
				sl := legs[1][i]
				key += " | server saw " + strings.Join(sl.ends[:min(1, len(sl.ends))], ",")
				if sl.got != cn.got {
					key += " | BYTES DIFFER"
				}
				line += "\n      site leg: " + strings.Join(legs[1][i].lines, " ")
			}
			count[key]++
			if shown[key] < 2 {
				shown[key]++
				t.Logf("  %s: %s", key, line)
			}
		}
		t.Logf("SUMMARY %s: %d/%d conns: %v", a, len(legs[0]), len(legs[1]), count)
	}
}
