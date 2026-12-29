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
//     itself ([Kernel]), and the rest come by the TUN.
//
// An address goes direct only while the rules say so: where nobody can tell, or the kernel
// doesn't know it (yet), its packets come to the TUN, which refuses them. While no agent runs
// there is no TUN, and the routes refuse them.
//
// [package android]: https://pkg.go.dev/github.com/KucherenkoIvan/thinkpol-vpn/mobile/android
package sites
