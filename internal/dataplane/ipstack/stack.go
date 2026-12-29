//go:build !windows

package ipstack

import (
	"context"
	"fmt"
	"net"
	"net/netip"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

// The ports a stack asks from, which Linux gives no program by itself: its own begin at 32768.
// Android's resolver picks any.
const FirstPort, LastPort = 16000, 32767

const nic = 1

// Stack takes any address for its own, so it stays while the node's change.
type Stack struct {
	*stack.Stack
	ep  *channel.Endpoint
	out func(packet []byte)
}

// New has out get each packet that leaves the stack, for as long as the call lasts.
func New(mtu uint32, out func(packet []byte)) (*Stack, error) {
	n := &Stack{out: out, ep: channel.New(256, mtu, ""), Stack: stack.New(stack.Options{
		NetworkProtocols: []stack.NetworkProtocolFactory{ // loopback addresses are the tests': whoever takes packets keeps them out
			ipv4.NewProtocolWithOptions(ipv4.Options{AllowExternalLoopbackTraffic: true}),
			ipv6.NewProtocolWithOptions(ipv6.Options{AllowExternalLoopbackTraffic: true}),
		},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})}
	n.ep.AddNotify(n)
	sack := tcpip.TCPSACKEnabled(true)
	for _, err := range []tcpip.Error{
		n.SetTransportProtocolOption(tcp.ProtocolNumber, &sack),
		n.SetPortRange(FirstPort, LastPort),
		n.CreateNIC(nic, n.ep),
		n.SetPromiscuousMode(nic, true),
		n.SetSpoofing(nic, true),
	} {
		if err != nil {
			return nil, fmt.Errorf("the TCP/IP stack: %v", err)
		}
	}
	n.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: nic}, {Destination: header.IPv6EmptySubnet, NIC: nic}})
	return n, nil
}

// SetMTU is for the connections that open from now on.
func (n *Stack) SetMTU(mtu int) { n.ep.SetMTU(uint32(mtu)) }

// WriteNotify is the endpoint's: a packet is ready.
func (n *Stack) WriteNotify() {
	if p := n.ep.Read(); p != nil {
		v := p.ToView()
		p.DecRef()
		n.out(v.AsSlice())
		v.Release()
	}
}

// Take is for a packet that has an IP header.
func (n *Stack) Take(p []byte) {
	proto := tcpip.NetworkProtocolNumber(ipv4.ProtocolNumber)
	if p[0]>>4 == 6 {
		proto = ipv6.ProtocolNumber
	}
	b := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(p)}) // a copy
	n.ep.InjectInbound(proto, b)
	b.DecRef()
}

func (n *Stack) Dial(ctx context.Context, network string, local netip.Addr, to netip.AddrPort) (net.Conn, error) {
	from, proto := full(netip.AddrPortFrom(local, 0))
	remote, _ := full(to)
	if network == "tcp" {
		return gonet.DialTCPWithBind(ctx, n.Stack, from, remote, proto)
	}
	return gonet.DialUDP(n.Stack, &from, &remote, proto)
}

// Listen lets 16 connections wait to be accepted: they hold memory that nobody counts.
func (n *Stack) Listen(at netip.AddrPort) (net.Listener, error) {
	a, proto := full(at)
	var wq waiter.Queue
	ep, err := n.NewEndpoint(tcp.ProtocolNumber, proto, &wq)
	if err != nil {
		return nil, fmt.Errorf("listen at %v: %v", at, err)
	}
	if err = ep.Bind(a); err == nil {
		err = ep.Listen(16)
	}
	if err != nil {
		ep.Close()
		return nil, fmt.Errorf("listen at %v: %v", at, err)
	}
	return gonet.NewTCPListener(n.Stack, &wq, ep), nil
}

func (n *Stack) ListenPacket(at netip.AddrPort) (net.PacketConn, error) {
	a, proto := full(at)
	return gonet.DialUDP(n.Stack, &a, nil, proto)
}

func full(a netip.AddrPort) (tcpip.FullAddress, tcpip.NetworkProtocolNumber) {
	proto := tcpip.NetworkProtocolNumber(ipv4.ProtocolNumber)
	if a.Addr().Is6() {
		proto = ipv6.ProtocolNumber
	}
	return tcpip.FullAddress{NIC: nic, Addr: tcpip.AddrFromSlice(a.Addr().AsSlice()), Port: a.Port()}, proto
}

func addrPort(a tcpip.Address, port uint16) netip.AddrPort {
	addr, _ := netip.AddrFromSlice(a.AsSlice())
	return netip.AddrPortFrom(addr, port)
}
