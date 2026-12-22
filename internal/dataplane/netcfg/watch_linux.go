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

// watchBuffer: an Apply of tens of thousands of routes floods the
// subscription. An overflow (ENOBUFS) still signals.
const watchBuffer = 4 << 20

func (c *linuxConfigurator) Watch(ctx context.Context) (<-chan struct{}, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, ErrClosed
	}
	return WatchNetlink(ctx, c.ns, func(m *syscall.NetlinkMessage) bool {
		e := eventLost
		if m != nil {
			e = c.eventOf(*m)
		}
		c.events.add(e)
		return e != eventNone
	}, unix.RTNLGRP_LINK, unix.RTNLGRP_IPV4_ROUTE, unix.RTNLGRP_IPV6_ROUTE, unix.RTNLGRP_IPV4_RULE, unix.RTNLGRP_IPV6_RULE)
}

// WatchNetlink signals, coalesced, for each message of the groups that
// matters; nil stands for messages the kernel dropped. ns -1 is the calling
// thread's namespace. The channel closes when ctx ends or the socket fails.
func WatchNetlink(ctx context.Context, ns netns.NsHandle, matters func(*syscall.NetlinkMessage) bool, groups ...uint) (<-chan struct{}, error) {
	sock, err := nl.SubscribeAt(ns, netns.None(), unix.NETLINK_ROUTE, groups...)
	if err != nil {
		return nil, fmt.Errorf("netcfg: watch routes: %w", err)
	}
	if err := sock.SetReceiveBufferSize(watchBuffer, false); err != nil {
		sock.Close()
		return nil, fmt.Errorf("netcfg: watch routes: %w", err)
	}
	out := make(chan struct{}, 1)
	tell := func(m *syscall.NetlinkMessage) {
		if !matters(m) {
			return
		}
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
				tell(nil)
				continue
			}
			if err != nil {
				return
			}
			// Only the kernel's events count: a process with CAP_NET_ADMIN can
			// send to the groups too, and a malformed rule message would panic
			// the attribute parser.
			if from == nil || from.Pid != 0 {
				continue
			}
			for i := range msgs {
				tell(&msgs[i])
			}
		}
	}()
	return out, nil
}

var _ EventCounter = (*linuxConfigurator)(nil)

func (c *linuxConfigurator) WatchEvents() WatchEvents { return c.events.events() }

// eventOf is eventNone if m can't call for an Apply. A link going down takes
// its IPv4 routes along without a word. Another protocol's rule never counts,
// so other software's rule churn drives no Apply; one with our protocol counts
// even when added, as it may be a twin someone put beside ours.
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
