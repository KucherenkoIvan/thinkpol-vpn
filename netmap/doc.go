// Package netmap builds, checks and reads the map of a thinkpol VPN: its whole configuration,
// signed by its admin, in one file of which every machine can read only its own part.
//
// Use it in a program that makes maps, or in one that receives and applies them. It opens no
// connection and changes nothing on a machine.
//
// # Words
//
// A space is one private network with its own admin, a node a machine in it. Each node has an
// id, [NodeID], and a WireGuard key and a map key of its own. A section is the part of the map
// for one node. A link is a connection between two nodes that are neighbors, a transport is how
// it looks on the wire, and a peer is a node that this one exchanges encrypted traffic with,
// over one link or several. A chain is a way out to the internet, by its name, and its exit node
// is where the traffic leaves the space.
//
// What a node does is up to five [Switches]. With ingress other nodes may connect to it, with
// relay it passes on their traffic, with egress their internet traffic leaves the space from it,
// with LAN it reaches the space's nodes and they reach it, and with tunnel its own internet
// traffic goes through the space. All are off unless its section says otherwise.
//
// # The life of a map
//
//   - [Build] takes the [Contents], one [Section] for each node, and returns the map's bytes,
//     signed with the space's signing key. They may be passed on by anybody.
//   - [Verify] checks the bytes against what a node trusts, a [Trust]: the space's signing key,
//     its id and its recovery key. It returns a [Map].
//   - [Map.Open] returns the section that is for the holder of a [NodePrivateKey].
//   - [Map.Next] checks the bytes of another map and returns it only if it is newer than this one.
//   - [Map.Bytes] is what to store and pass on: always the bytes that were signed.
//
// Maps are ordered by key epoch, then by version, and a node never goes back. A map has no end
// date: a node that is left out of the newest one is out from when it hears of that.
//
// # What others can read
//
// The [Header] is signed but not secret: whoever has the bytes reads the space's id, the key
// epoch, the version, two public keys, and the hashes and sizes of the lists it uses.
// The sections are sealed, and nothing says whose they are. Build adds dummies, so that their
// number is a power of two of at least 8, makes them equally long, a power of two of at least
// 8 KiB, and shuffles them. The bytes give away no more than those two sizes.
//
// # The recovery key
//
// A space has a second key pair, made with it and kept offline. It signs one kind of statement:
// from this key epoch on, the signing key is that one ([SignRecovery]). With such a record in
// [Contents].Recovery the maps of a new signing key are taken by every node that knows the
// recovery key. So a space survives the loss or theft of its signing key.
//
// # Format and cryptography
//
// A map is a protocol buffer, whose messages are in this module's package
// proto/gen/thinkpol/netmap/v1, but only this package should read or write it. The signatures
// are Ed25519ctx (RFC 8032), with one context for maps and another for recovery records. A
// section is an anonymous sealed box (NaCl: X25519, XSalsa20-Poly1305) to the node's map key,
// which is not its WireGuard key. A map is at most 16 MiB ([MaxEnvelopeSize]) and has at most
// 1024 sections, dummies included.
//
// This package reads and writes format 2 ([Format]) and no other. Every format keeps the header
// where it is, so that a node can tell a map that it is too old to read from a broken one:
// [ErrUnsupportedFormat]. A section says which reader it needs at least ([SectionReader]). Fields
// that a reader doesn't know and may ignore are ignored.
//
// # Errors
//
// Test for the Err variables with errors.Is; the errors are wrapped with what was wrong. Build
// returns [ErrInvalidContents] for contents that no map may have, and checks more than readers
// do: a section that Open returns is well formed, and may still break a rule of Build's. So a
// node looks at what it is about to use. Errors quote ids and public keys, never a secret.
//
// # Zero values and goroutines
//
// A [Map] from Verify or Next never changes and may be used from several goroutines. The zero
// Map and a nil one are unusable: their methods return zero values, or [ErrUnverified]. A zero
// id or key is no id or key: Build refuses one. The functions keep no state. Don't change the
// package's variables.
//
//archcheck:ports-only tpol-admin imports it too
//archcheck:domain-may-import what a node is in its space is read from its map, whose types have no adapter in them
package netmap
