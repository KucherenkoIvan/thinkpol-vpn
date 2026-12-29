// Package ipstack is a TCP/IP stack within the process (gVisor's), for where the machine's own
// may not take the packets: [Stack] to dial and listen by, and on it [Forwarder], which opens
// by sockets of the process what the packets ask for.
//
// # What a forwarder is given
//
//   - [Forwarder.Take] gets the packets, one at a time or from many goroutines, each whole and
//     with an IP header (ask package packet first). Where it says no, the caller answers the sender by
//     [Forwarder.Refuse], which resets TCP, and [Unreachable], or doesn't.
//   - Options.Out carries what comes back. It may be called from inside Take, so it must
//     not call the forwarder. It may wait, and all connections wait with it.
//   - Options.Goes is every refusal there is: the forwarder has none of its own, not even
//     for loopback. A caller whose answer changes calls [Forwarder.Recheck], and one whose
//     network does [Forwarder.EndAll].
//   - Options.Control binds the sockets to where they leave. Without it they follow the
//     machine's routes, into its own tunnel too.
//   - The bounds hold for nothing that listens on the [Stack] itself: its listeners need their own.
//
// The kernel's memory for the sockets comes on top of Options.Buffer and Spare.
package ipstack
