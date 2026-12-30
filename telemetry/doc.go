// Package telemetry has the record that a server of a thinkpol VPN sends the VPN's admin: how
// its links are and what is wrong with it. It seals a record, and opens and checks one.
//
// A VPN here is a space: one private network with its own admin, whose machines are its nodes.
// A link is a connection between two of them, which are then neighbors. The nodes that work for
// others, as they let nodes in, pass on their traffic or let it out to the internet, tell the
// admin's program, the admin app, how they are.
//
// Use [Record.Seal] in a program that reports, and [Open] in one that shows reports. The package
// sends nothing: how the bytes travel is for the caller. A record holds states, times and codes,
// and nothing of what the links carry.
//
// # A record
//
// A record is the whole of a node's state at one moment, not a change of it: the newest one is
// how things are, and the ones before it are history. A node makes one whenever something
// changes.
//
// It is sealed as it is made, to a public key of the admin app, in an anonymous sealed box
// (NaCl: X25519, XSalsa20-Poly1305). Neither the node nor whoever passes the record on can open
// it again. Inside is a protocol buffer, padded to a power of two of 256 bytes to 64 KiB
// ([MaxSealedSize]), so that the length says little about how much is wrong.
//
// # What to believe
//
// A record names the node that made it, and [Open] refuses one that names another than the
// caller expects. So the caller must know who handed a record over, by the connection it came
// on. There is no signature: anybody with the app's public key can make a record, and what one
// says of a link is the word of one end. Times are by the node's clock.
//
// # Codes
//
// [Link].Transport, [Link].LastFailure and [Record].Problems are codes, not sentences: at most 64
// lowercase ASCII letters, digits, dashes and underscores, such as "no_link_up". They may be
// shown to a person as they are. A program should expect codes it doesn't know.
//
// # Errors, zero values and goroutines
//
// Every error of [Open] wraps [ErrRecord]. The zero Record can be sealed, but names no node. A
// zero time is "unknown". The functions keep no state and may be called from several
// goroutines; Seal changes nothing in the record.
//
//archcheck:ports-only tpol-admin imports it too
package telemetry
