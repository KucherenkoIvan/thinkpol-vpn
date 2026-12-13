//go:build linux && !android

package netcfg

import (
	"context"
	"errors"
	"fmt"
	"syscall"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"
)

// watchBuffer is the subscription's receive buffer: an Apply of tens of
// thousands of routes floods it, which is still only a change (ENOBUFS
// signals too).
const watchBuffer = 4 << 20

func (c *linuxConfigurator) Watch(ctx context.Context) (<-chan struct{}, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClosed
	}
	sock, err := nl.SubscribeAt(c.ns, netns.None(), unix.NETLINK_ROUTE, unix.RTNLGRP_LINK,
		unix.RTNLGRP_IPV4_ROUTE, unix.RTNLGRP_IPV6_ROUTE, unix.RTNLGRP_IPV4_RULE, unix.RTNLGRP_IPV6_RULE)
	c.mu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("netcfg: watch routes: %w", err)
	}
	if err := sock.SetReceiveBufferSize(watchBuffer, false); err != nil {
		sock.Close()
		return nil, fmt.Errorf("netcfg: watch routes: %w", err)
	}
	out := make(chan struct{}, 1)
	signal := func() {
		select {
		case out <- struct{}{}:
		default:
		}
	}
	stop := context.AfterFunc(ctx, sock.Close)
	go func() {
		defer close(out)
		defer stop()
		defer sock.Close()
		for {
			msgs, from, err := sock.Receive()
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, unix.ENOBUFS) {
				c.events.add(eventLost)
				signal() // events were lost: assume they mattered
				continue
			}
			if err != nil {
				return
			}
			// Only the kernel's events count: a process with CAP_NET_ADMIN
			// can send to the groups too, and a malformed rule message
			// would panic the attribute parser.
			if from == nil || from.Pid != 0 {
				continue
			}
			for _, m := range msgs {
				if e := c.eventOf(m); e != eventNone {
					c.events.add(e)
					signal()
				}
			}
		}
	}()
	return out, nil
}

var _ EventCounter = (*linuxConfigurator)(nil)

// WatchEvents counts the events Watch signalled for (EventCounter).
func (c *linuxConfigurator) WatchEvents() WatchEvents { return c.events.events() }

// eventOf says what kind of event m is if it may call for an Apply,
// eventNone if not: a link that came, went or changed flags (a TUN going
// down takes its routes along without a word for IPv4), a main-table
// default route of no owner or an on-link route of the kernel's that
// changed, our routes deleted (eventOwnRoute: mostly the echo of our own
// writes), or a rule with our protocol added or deleted (a twin someone
// added beside ours, which an Apply removes). A rule event that can't be
// read counts; another protocol's rule never does, so other software's
// rule churn drives no Apply. Our own adds count too: a re-Apply that
// adds rules brings one more, which finds nothing to do.
func (c *linuxConfigurator) eventOf(m syscall.NetlinkMessage) watchEvent {
	switch m.Header.Type {
	case unix.RTM_DELLINK:
		return eventLink
	case unix.RTM_NEWLINK:
		// Wireless events and statistics come with no flag changed.
		if len(m.Data) >= unix.SizeofIfInfomsg && nl.DeserializeIfInfomsg(m.Data).Change != 0 {
			return eventLink
		}
		return eventNone
	case unix.RTM_NEWRULE, unix.RTM_DELRULE:
		r, err := parseRawRule(m.Data)
		if err != nil || r.protocol == c.proto { // unreadable: assume it mattered
			return eventRule
		}
		return eventNone
	}
	if len(m.Data) < unix.SizeofRtMsg {
		return eventNone
	}
	h := nl.DeserializeRtMsg(m.Data)
	switch m.Header.Type {
	case unix.RTM_DELROUTE:
		if h.Protocol == uint8(c.proto) {
			return eventOwnRoute
		}
		fallthrough
	case unix.RTM_NEWROUTE:
		if h.Table != unix.RT_TABLE_MAIN || h.Type != unix.RTN_UNICAST {
			return eventNone
		}
		if h.Protocol == unix.RTPROT_KERNEL || h.Dst_len == 0 && !isOwnerProtocol(netlink.RouteProtocol(h.Protocol)) {
			return eventRoute
		}
	}
	return eventNone
}
