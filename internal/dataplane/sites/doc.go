// Package sites has a connection go by the name of its site: where a rule by name decides, the
// resolver answers with an address of the device's own that stands for the site
// ([dns.Sites]), and here a packet to such an address goes where the rules send that site
// (docs/design/routing.md "And it goes by a site's name").
//
//   - [Flows] has a site's packets into a tunnel carry its real address there, and the answers
//     the one that the app knows.
//   - [Direct] opens the connections to direct sites itself, by sockets outside the tunnel. A
//     phone's do ([package android]).
//   - [TUN] is a computer's: the kernel takes a direct site's packets around the tunnel by
//     itself ([Kernel]), and the rest come by the TUN. Where the kernel can't, on macOS and
//     Windows, direct sites have a TUN of their own ([Own]), and this process opens their
//     connections.
//
// With [Own] a direct site has an address in [dns.DirectSites], and one in the tunnel an address
// in the rest of the range. So neither TUN needs to change a packet's source, or the size of
// TCP's segments, for the other. It costs half of the numbers there are, on every system: a run
// gives one again after 2^26 others (2^16 on Windows), and one that starts again no earlier than
// 15 days (22 minutes) after ([dns.Sites]). An open connection never gets to another site by
// that. [Flows] and [Direct] keep the site that it began with for as long as they know it, and
// reset a TCP segment that is of none they know. Linux's kernel forgets a silent connection
// after 5 days, long before its address is given again. What an app does by an address that it
// has kept for longer is a new connection, to the site that has it then.
//
// An address goes direct only while the rules say so: where nobody can tell, or the kernel
// doesn't know it (yet), its packets come to the TUN, which refuses them. With [Own] that TUN
// opens the ones that go direct by now, and Own's refuses those that don't any more. While no agent runs
// there is no TUN, and the routes refuse them.
//
// [package android]: https://pkg.go.dev/github.com/KucherenkoIvan/thinkpol-vpn/mobile/android
package sites
