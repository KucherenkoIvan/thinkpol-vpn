// Package repeater sends the broadcasts of this machine's programs to its local network, where
// they would have gone without the tunnel: the OS gives a program that names no adapter the
// TUN alone.
//
// What goes out is the program's own packet, from its own port, with this machine's address
// there as the sender, so an answer comes back to the program by the ordinary way. IPv6's is
// from the adapter's link-local address. It takes a raw socket, since a UDP one on the
// program's port would take the program's answers; the socket is bound to the adapter of the
// physical default route, as a link's is (package ifbind), so nothing it sends comes back into
// the TUN. That route may lead out of a network that the member didn't allow, while another of
// this machine's is: each packet says where it may go. No router passes it on.
//
// The sockets are kept for [keep] and then opened anew, which is how a network that changed is
// noticed; until then a packet may be lost, or go out to a network that isn't allowed (RR120).
// One that can't be sent at once is lost, as on a network.
//
// Linux and Windows have it ([Supported]). Linux sends no copy to the programs of this machine
// that listen on that adapter; Windows can't be told not to.
package repeater
