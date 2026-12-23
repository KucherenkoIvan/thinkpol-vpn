package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"
)

// Addresses reserved for documentation: nobody has them, so what the checks send
// there reaches nobody.
var (
	docA = netip.MustParseAddr("192.0.2.1")
	docB = netip.MustParseAddr("192.0.2.2")
	docC = netip.MustParseAddr("198.51.100.1")
	docD = netip.MustParseAddr("203.0.113.1")

	broadcast = netip.MustParseAddr("255.255.255.255")
	group     = netip.MustParseAddr("239.255.77.77")
)

// passes tells whether the firewall lets a new flow of this process to addr start:
// Windows fails the send with WSAEACCES if not.
func passes(addr netip.Addr) (bool, error) {
	c, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(netip.AddrPortFrom(addr, 9))) // discard
	if err == nil {
		_, err = c.Write([]byte(probeName))
		_ = c.Close()
	}
	if errors.Is(err, windows.WSAEACCES) {
		return false, nil
	}
	return err == nil, err
}

// expect tells whether exactly the addresses in open pass, of those and shut.
func expect(open, shut []netip.Addr) (bool, string, error) {
	ok, seen := true, ""
	for i, a := range slices.Concat(open, shut) {
		p, err := passes(a)
		if err != nil {
			return false, seen, fmt.Errorf("sending to %v: %w", a, err)
		}
		ok = ok && p == (i < len(open))
		word := "refused"
		if p {
			word = "passes"
		}
		seen += fmt.Sprintf("%v %s; ", a, word)
	}
	return ok, seen, nil
}

func addrs(a ...netip.Addr) []netip.Addr { return a }

// openForCheck also makes sure that nothing else refuses the probe's packets, which
// every answer after it takes for granted.
func openForCheck(r *report) *firewall {
	fw, err := openFirewall()
	if err != nil {
		r.unknown("Does the firewall library work here?", err)
		return nil
	}
	ok, seen, err := expect(addrs(docA, docB, docC, docD), nil)
	if err != nil || !ok {
		r.unknown("Can the probe send at all?", errors.Join(err, errors.New(seen+"before it added any filter")))
		return nil
	}
	return fw
}

const (
	blockAll = iota // slots
	slotA
	slotB
	slotC
	chunks // and the nine after it
)

func checkSessions(r *report) {
	fw := openForCheck(r)
	if fw == nil {
		return
	}
	err := fw.add(fw.outlives, filter{slot: slotA, block: true, program: true, to: addrs(docA)})
	ok, seen, err2 := expect(addrs(docB), addrs(docA))
	r.ask("Does a filter block this program, and only where it says?", ok, errors.Join(err, err2), "%s", seen)
	if err := fw.remove(slotA); err != nil {
		r.unknown("Can a filter be removed?", err)
		return
	}
	checkKilled(r)

	err = errors.Join(
		fw.remove(slotA),
		fw.add(fw.outlives, filter{slot: blockAll, block: true, program: true}),
		fw.add(fw.dies, filter{slot: slotC, weight: 10, program: true, to: addrs(docC)}))
	ok, seen, err2 = expect(addrs(docC), addrs(docD))
	r.ask("Does a dynamic permit pass over a static block of everything?", ok, errors.Join(err, err2), "%s", seen)
	err = fw.dies.Close()
	shut := time.Now()
	ok, seen, err2 = expect(nil, addrs(docC))
	first := time.Since(shut)
	r.ask("Does closing the dynamic session take its permit away at once?", ok, errors.Join(err, err2), "%s %v after the close", seen, first)
	if err := fw.remove(blockAll); err != nil {
		r.unknown("Is the block removed?", err)
	}
}

// hold is the program checkKilled kills: a static filter to docA and a dynamic one
// to docB.
func hold() error {
	dieWithParent()
	fw, err := openFirewall()
	if err != nil {
		return err
	}
	if err := errors.Join(
		fw.add(fw.outlives, filter{slot: slotA, block: true, program: true, to: addrs(docA)}),
		fw.add(fw.dies, filter{slot: slotB, block: true, program: true, to: addrs(docB)}),
	); err != nil {
		return err
	}
	fmt.Println("ready")
	select {}
}

func checkKilled(r *report) {
	const (
		together = "Can a dynamic filter live in a static sublayer?"
		static   = "Does a static filter stay when its program is killed?"
		dynamic  = "Does a dynamic filter go when its program is killed?"
	)
	holder, err := startHelper("hold", "")
	if err != nil {
		for _, q := range []string{together, static, dynamic} {
			r.unknown(q, err)
		}
		return
	}
	ok, seen, err := expect(addrs(docC), addrs(docA, docB))
	r.ask(together, ok, err, "%s", seen)
	err = errors.Join(holder.cmd.Process.Kill(), ignoreExit(holder.cmd.Wait()))
	killed := time.Now()
	gone, err2 := false, error(nil)
	// Windows says nothing when it has dropped a dead program's filters.
	for time.Since(killed) < 10*time.Second && !gone && err2 == nil {
		if gone, err2 = passes(docB); !gone {
			time.Sleep(20 * time.Millisecond)
		}
	}
	took := time.Since(killed)
	r.ask(dynamic, gone, errors.Join(err, err2), "looked for %v after the kill", took)
	ok, seen, err2 = expect(nil, addrs(docA))
	r.ask(static, ok, errors.Join(err, err2), "%s", seen)
}

func ignoreExit(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil
	}
	return err
}

func checkFilters(r *report) {
	fw := openForCheck(r)
	if fw == nil {
		return
	}
	toA := filter{slot: slotA, block: true, program: true, to: addrs(docA)}
	toB := filter{slot: slotA, block: true, program: true, to: addrs(docB)}
	err := fw.add(fw.outlives, toA)
	err = errors.Join(err, fw.transaction(func() error {
		return errors.Join(fw.remove(slotA), fw.add(fw.outlives, toB))
	}))
	ok, seen, err2 := expect(addrs(docA), addrs(docB))
	r.answer("Can one transaction remove a filter and add another under its key?", ok && err == nil && err2 == nil, "%s %s", seen, text(errors.Join(err, err2)))
	_ = fw.remove(slotA)

	err = errors.Join(
		fw.add(fw.outlives, filter{slot: blockAll, block: true, program: true}),
		fw.add(fw.outlives, filter{slot: slotA, weight: 10, program: true, to: addrs(docA, docB)}))
	ok, seen, err2 = expect(addrs(docA, docB), addrs(docC))
	r.ask("Do two addresses in one filter mean either, not both?", ok, errors.Join(err, err2), "%s", seen)
	_ = fw.remove(slotA)

	checkManyAddresses(r, fw)
	_ = fw.remove(blockAll)

	before, seen, err := expect(addrs(group, broadcast), nil)
	if err == nil && !before {
		err = errors.New(seen + "before the probe's own block")
	}
	err = errors.Join(err, fw.add(fw.outlives, filter{slot: slotA, block: true, program: true, exceptGroups: true}))
	ok, seen, err2 = expect(addrs(group), addrs(docA, broadcast))
	r.ask("Can a block take unicast and broadcast, and leave multicast alone?", ok, errors.Join(err, err2), "%s", seen)
	_ = fw.remove(slotA)
}

// many is n addresses: three the checks send to, first, in the middle and last,
// among reserved ones nobody sends to.
func many(n int) []netip.Addr {
	list := make([]netip.Addr, n)
	for i := range list {
		list[i] = netip.AddrFrom4([4]byte{240, 0, byte(i >> 8), byte(i)})
	}
	list[0], list[n/2], list[n-1] = docA, docB, docC
	return list
}

func checkManyAddresses(r *report, fw *firewall) {
	const n = 10_000
	for _, tc := range []struct {
		question string
		n, per   int
	}{
		{"Does a filter take 1,000 addresses?", 1000, 1000},
		{"Does a filter take 10,000 addresses?", n, n},
		{"Do ten filters of 1,000 addresses do the same?", n, n / 10},
	} {
		start := time.Now()
		var err error
		slot := chunks
		for part := range slices.Chunk(many(tc.n), tc.per) {
			err = errors.Join(err, fw.add(fw.outlives, filter{slot: slot, weight: 10, program: true, to: part}))
			slot++
		}
		added := time.Since(start)
		ok, seen, err2 := expect(addrs(docA, docB, docC), addrs(docD))
		start = time.Now()
		for s := chunks; s < slot; s++ {
			err2 = errors.Join(err2, fw.remove(s))
		}
		r.answer(tc.question, ok && err == nil && err2 == nil, "added in %v, removed in %v; %s %s", added, time.Since(start), seen, text(errors.Join(err, err2)))
	}
}

func checkFirewallContents(r *report) {
	s, err := wf.New(&wf.Options{Name: probeName})
	if err != nil {
		r.unknown("Does the firewall library work here?", err)
		return
	}
	defer func() { _ = s.Close() }()
	providers, err := s.Providers()
	if err != nil {
		r.unknown("Can the library list the firewall's providers?", err)
	}
	names := map[wf.ProviderID]string{{}: "(none)"}
	var b strings.Builder
	for _, p := range providers {
		names[p.ID] = p.Name
		_, _ = fmt.Fprintf(&b, "%-50s %v service=%q persistent=%v\r\n", p.Name, p.ID, p.ServiceName, p.Persistent)
	}
	r.list("Providers", b.String())

	sublayers, err := s.Sublayers()
	if err != nil {
		r.unknown("Can the library list the sublayers?", err)
	}
	slices.SortFunc(sublayers, func(a, b *wf.Sublayer) int { return cmp.Compare(b.Weight, a.Weight) })
	weight := map[wf.SublayerID]uint16{}
	b.Reset()
	for _, l := range sublayers {
		weight[l.ID] = l.Weight
		_, _ = fmt.Fprintf(&b, "%#06x %-60s provider=%s persistent=%v\r\n", l.Weight, l.Name, names[l.Provider], l.Persistent)
	}
	r.list("Sublayers, heaviest first", b.String())

	rules, err := s.Rules()
	r.ask("Can the firewall library read every filter there is?", err == nil, nil, "%d read, %s", len(rules), text(err))
	b.Reset()
	hard := 0
	for _, f := range rules {
		if !slices.Contains([]wf.LayerID{wf.LayerALEAuthConnectV4, wf.LayerALEAuthConnectV6, wf.LayerALEAuthRecvAcceptV4, wf.LayerALEAuthRecvAcceptV6}, f.Layer) {
			continue
		}
		overrules := f.HardAction && f.Action == wf.ActionPermit
		if overrules {
			hard++
		}
		if overrules || weight[f.Sublayer] == heaviest || f.Action != wf.ActionPermit && f.Action != wf.ActionBlock {
			_, _ = fmt.Fprintf(&b, "%#06x %v action=%#x hard=%v provider=%s %q\r\n", weight[f.Sublayer], f.Layer, uint32(f.Action), f.HardAction, names[f.Provider], f.Name)
		}
	}
	if err == nil {
		r.answer("Is the firewall free of permits that could overrule thinkpol's blocks?", hard == 0, "%d hard permits, listed below", hard)
	}
	r.list("Filters at thinkpol's layers that are hard permits, in the heaviest sublayers, or drivers' callouts", b.String())
}

// helper is another process of this program, which talks over its standard streams.
type helper struct {
	cmd *exec.Cmd
	in  io.Writer
	out io.Reader
}

// startHelper starts exe (this program if empty) and, for hold, waits until it is
// ready.
func startHelper(command, exe string) (*helper, error) {
	if exe == "" {
		var err error
		if exe, err = os.Executable(); err != nil {
			return nil, err
		}
	}
	cmd := exec.Command(exe, command)
	var errOut tail
	cmd.Stderr = &errOut
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	h := &helper{cmd, in, out}
	if command == "hold" {
		if _, err := out.Read(make([]byte, 16)); err != nil {
			return nil, errors.Join(fmt.Errorf("the helper didn't start: %s", errOut), err, cmd.Wait())
		}
	}
	return h, nil
}
