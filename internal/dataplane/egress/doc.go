// Package egress finds the way an exit node's internet traffic leaves it: the
// uplink the root namespace's default routes use, and the families it
// carries. Linux-only, and not on Android.
//
// # Egress
//
// A server whose section allows egress is its space's exit through Linux's
// own forwarding and nftables NAT (masquerade, NAT66 for IPv6), in two
// places: the space's worker namespace, which forwards and SNATs the
// space's traffic to its transit address, and the root namespace, which
// masquerades the transit ranges out of the uplink to the node's public
// address. Both are the supervisor's tables (package supervisor, under
// "Egress"). Its worker's engine writes what peers send for the internet to its TUN (dataplane.EngineConfig.ClosedOff makes the
// overlay device one of router.Table's Forward egresses, relaxing the
// Local check for destinations outside the overlay networks; other overlay
// destinations are still dropped). A node that isn't closed off never forwards: its
// engine gives them to an outlet (dataplane.EngineConfig.Outlet), a process
// that opens the connections itself (package outlet).
//
// # The uplink
//
// [FindUplink] takes the interface of the preferred IPv4 default route in
// the main table (lowest metric; a multipath route by its first next hop),
// or of the IPv6 one on a node without IPv4. IPv6 counts only when an IPv6
// default route leaves by that same interface and it has a global IPv6
// address (not link-local or unique local): NAT66 masquerades to it, and a
// unique local address is no internet. One uplink carries both families.
// No default route at all is [ErrNoUplink]: no internet to egress to. The
// supervisor asks again on every change of its spaces and whenever the
// root namespace's default routes change.
//
// # A named interface
//
// [FindInterface] takes the way out the server's owner named instead
// (`egress.interface`), such as a VPN provider's WireGuard device. It
// must be up, point-to-point or without ARP (a default route on it needs no
// gateway), and have an address; its families are its addresses', private and
// unique local ones included. The members' traffic then leaves by it, and the
// space's own dials by the uplink above, but for those the map sends by the
// interface too.
package egress
