// Package outlet is the process that opens the members' connections to the internet
// where an exit node is a machine that somebody works on (docs/design/nodes.md):
// `thinkpol outlet`, started by the node's one process as a user of its own, with no
// capability and no environment. Members' packets come to it by a socket; a network
// stack in it ends their connections, and it opens its own, bound to the uplink. So
// nothing is forwarded, no firewall's rule but the kill switch's knows of it, and
// nothing of the exit outlives the process.
//
// What a member may not reach is refused here and nowhere else (policy in outlet.go).
//
//archcheck:ignore package-outside-layers it is a process that the node starts, as the gate (DESIGN.md "Repository layout")
package outlet
