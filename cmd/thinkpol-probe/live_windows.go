package main

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/miekg/dns"
	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"
)

// publicServers answer DNS over both UDP and TCP, so a query is a cheap way to see
// whether an open connection still carries packets both ways.
var publicServers = []netip.AddrPort{
	netip.MustParseAddrPort("1.1.1.1:53"),
	netip.MustParseAddrPort("8.8.8.8:53"),
	netip.MustParseAddrPort("9.9.9.9:53"),
}

// connections are one TCP connection and one UDP socket to a server, both used once.
type connections struct {
	server   netip.AddrPort
	tcp, udp net.Conn
}

func connect() (*connections, error) {
	var errs []error
	for _, s := range publicServers {
		c := &connections{server: s}
		var err1, err2 error
		c.tcp, err1 = net.DialTimeout("tcp4", s.String(), 3*time.Second)
		c.udp, err2 = net.DialTimeout("udp4", s.String(), 3*time.Second)
		if err1 == nil && err2 == nil {
			err1, err2 = query(c.tcp), query(c.udp)
		}
		if err1 == nil && err2 == nil {
			return c, nil
		}
		errs = append(errs, fmt.Errorf("%v doesn't answer over both UDP and TCP: %w", s, errors.Join(err1, err2)))
		c.close()
	}
	return nil, errors.Join(errs...)
}

func (c *connections) close() {
	for _, conn := range []net.Conn{c.tcp, c.udp} {
		if conn != nil {
			_ = conn.Close()
		}
	}
}

func query(c net.Conn) error {
	q := new(dns.Msg).SetQuestion("example.com.", dns.TypeA)
	d := dns.Conn{Conn: c}
	if err := d.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	if err := d.WriteMsg(q); err != nil {
		return err
	}
	for {
		m, err := d.ReadMsg()
		if err != nil {
			return err
		}
		if m.Id == q.Id {
			return nil
		}
	}
}

// answers asks a connection three times after a change of the firewall and tells how
// often it was answered. Only a refused or a lost packet counts as no answer: an
// error is anything else, such as the server closing.
func answers(c net.Conn) (n int, seen string, err error) {
	for i := range 3 {
		if i > 0 {
			time.Sleep(300 * time.Millisecond) // a late change, if there is one, shows as a mixed answer
		}
		err := query(c)
		var timeout net.Error
		switch {
		case err == nil:
			n++
			seen += "answered; "
		case errors.Is(err, windows.WSAEACCES):
			seen += "send refused; "
		case errors.As(err, &timeout) && timeout.Timeout():
			seen += "no answer; "
		case errors.Is(err, windows.WSAECONNABORTED):
			seen += "aborted by Windows; "
		default:
			return n, seen, err
		}
	}
	return n, seen, nil
}

// checkLiveFlows opens connections, changes the firewall under them and sees which
// still work.
func checkLiveFlows(r *report) {
	for _, tc := range []struct {
		title string
		stays bool // the design wants the connection to go on
		// before the connections open, and after
		prepare, change func(*firewall, *connections) error
	}{
		{"stop when its permit goes (the dynamic session closes)", false,
			func(fw *firewall, _ *connections) error { return permitOver(fw, fw.dies) },
			func(fw *firewall, _ *connections) error { return fw.dies.Close() }},
		{"stop when a block arrives", false,
			func(*firewall, *connections) error { return nil },
			func(fw *firewall, c *connections) error {
				return fw.add(fw.dies, filter{slot: slotB, block: true, weight: 15, program: true, to: addrs(c.server.Addr())})
			}},
		{"stop when a per-packet block arrives (plan B)", false,
			func(*firewall, *connections) error { return nil },
			func(fw *firewall, c *connections) error {
				return errors.Join(perPacket(fw, slotA, windows.IPPROTO_TCP, c.tcp, c.server), perPacket(fw, slotB, windows.IPPROTO_UDP, c.udp, c.server))
			}},
		{"go on when its static permit is replaced in one transaction", true,
			func(fw *firewall, _ *connections) error { return permitOver(fw, fw.outlives) },
			func(fw *firewall, _ *connections) error {
				return fw.transaction(func() error {
					return errors.Join(fw.remove(slotA), permit(fw, fw.outlives, slotB))
				})
			}},
	} {
		liveCase(r, tc.title, tc.stays, tc.prepare, tc.change)
		if err := removeFirewall(); err != nil {
			r.unknown("Are the filters of that question removed?", err)
			return
		}
	}
}

func permit(fw *firewall, s *wf.Session, slot int) error {
	var to []netip.Addr
	for _, p := range publicServers {
		to = append(to, p.Addr())
	}
	return fw.add(s, filter{slot: slot, weight: 10, program: true, to: to})
}

func permitOver(fw *firewall, s *wf.Session) error {
	return errors.Join(fw.add(fw.outlives, filter{slot: blockAll, block: true, program: true}), permit(fw, s, slotA))
}

func perPacket(fw *firewall, slot int, protocol uint8, c net.Conn, server netip.AddrPort) error {
	local, err := netip.ParseAddrPort(c.LocalAddr().String())
	if err != nil {
		return err
	}
	return fw.add(fw.dies, filter{slot: slot, block: true, weight: 15, transport: true, flow: &flow{protocol, local.Port(), server}})
}

func liveCase(r *report, title string, stays bool, prepare, change func(*firewall, *connections) error) {
	fw, err := openFirewall()
	if err == nil {
		defer func() { _, _ = fw.outlives.Close(), fw.dies.Close() }()
		err = prepare(fw, nil)
	}
	var c *connections
	if err == nil {
		c, err = connect()
	}
	if err == nil {
		defer c.close()
		err = change(fw, c)
	}
	if err != nil {
		r.unknown("Does an open connection "+title+"?", err)
		return
	}
	for _, conn := range []net.Conn{c.udp, c.tcp} {
		n, seen, err := answers(conn)
		wanted := n == 0
		if stays {
			wanted = n == 3
		}
		r.ask(fmt.Sprintf("Does an open %s connection %s?", strings.ToUpper(conn.LocalAddr().Network()), title), wanted, err,
			"%s: %s %s", c.server, seen, fw.drops())
	}
}

// drops counts what Windows recorded as dropped by this process's filters.
func (fw *firewall) drops() string {
	events, err := fw.outlives.DropEvents()
	if err != nil {
		return "drop events unread: " + text(err)
	}
	n := 0
	for _, e := range events {
		if fw.added[e.FilterID] {
			n++
		}
	}
	return fmt.Sprintf("%d drops recorded", n)
}
