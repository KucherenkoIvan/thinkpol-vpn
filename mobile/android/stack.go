package android

import (
	"context"
	"errors"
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
)

// The ports the stack asks from, which Linux gives no app by itself: its own begin at 32768.
// Android's resolver picks any.
const firstPort, lastPort = 16000, 32767

const nic = 1

// ipStack is a TCP/IP stack that takes any address for its own, so it stays while the
// node's change.
type ipStack struct {
	s   *stack.Stack
	ep  *channel.Endpoint
	out func(packet []byte)
}

func newStack(out func(packet []byte)) (*ipStack, error) {
	n := &ipStack{out: out, ep: channel.New(256, MTU, ""), s: stack.New(stack.Options{
		NetworkProtocols: []stack.NetworkProtocolFactory{ // loopback addresses are the tests': the TUN's reader keeps them out
			ipv4.NewProtocolWithOptions(ipv4.Options{AllowExternalLoopbackTraffic: true}),
			ipv6.NewProtocolWithOptions(ipv6.Options{AllowExternalLoopbackTraffic: true}),
		},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})}
	n.ep.AddNotify(n)
	sack := tcpip.TCPSACKEnabled(true)
	for _, err := range []tcpip.Error{
		n.s.SetTransportProtocolOption(tcp.ProtocolNumber, &sack),
		n.s.SetPortRange(firstPort, lastPort),
		n.s.CreateNIC(nic, n.ep),
		n.s.SetPromiscuousMode(nic, true),
		n.s.SetSpoofing(nic, true),
	} {
		if err != nil {
			return nil, fmt.Errorf("the node's TCP/IP stack: %v", err)
		}
	}
	n.s.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: nic}, {Destination: header.IPv6EmptySubnet, NIC: nic}})
	return n, nil
}

// WriteNotify is the endpoint's: a packet is ready.
func (n *ipStack) WriteNotify() {
	if p := n.ep.Read(); p != nil {
		v := p.ToView()
		p.DecRef()
		n.out(v.AsSlice())
		v.Release()
	}
}

func (n *ipStack) take(packet []byte) {
	proto := tcpip.NetworkProtocolNumber(ipv4.ProtocolNumber)
	if packet[0]>>4 == 6 {
		proto = ipv6.ProtocolNumber
	}
	p := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(packet)}) // a copy
	n.ep.InjectInbound(proto, p)
	p.DecRef()
}

func (n *ipStack) dial(ctx context.Context, network string, local netip.Addr, to netip.AddrPort) (net.Conn, error) {
	from, proto := full(netip.AddrPortFrom(local, 0))
	remote, _ := full(to)
	if network == "tcp" {
		return gonet.DialTCPWithBind(ctx, n.s, from, remote, proto)
	}
	return gonet.DialUDP(n.s, &from, &remote, proto)
}

func (n *ipStack) listen(at netip.AddrPort) (net.Listener, error) {
	a, proto := full(at)
	return gonet.ListenTCP(n.s, a, proto)
}

func (n *ipStack) listenPacket(at netip.AddrPort) (net.PacketConn, error) {
	a, proto := full(at)
	return gonet.DialUDP(n.s, &a, nil, proto)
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

var errNoAddress = errors.New("the node has no address to ask from")
