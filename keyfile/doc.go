// Package keyfile writes and reads the key files of the thinkpol VPN: small text files, one
// value a line, whose values say what kind of key they are.
//
// Some words first. A space is one private network with its own admin. A node is a machine in
// it. The map is the space's whole configuration, which the admin signs and every node checks.
// Each node has an id and two private keys, one for WireGuard and one that opens its part of
// the map; the space has a signing key, and a recovery key that can replace it.
//
// Use the package in a program that makes keys for nodes or hands them out. To make keys in
// memory alone, or to use them, package netmap is enough.
//
// # The files
//
//	node.key      a node's own: its id and both private keys. Never leaves the node
//	<name>.pub    the same node's id and public keys, for whoever builds the map
//	space.pub     what a node needs to check a map: the space's id, its public
//	              signing key and its public recovery key
//	space.key     the space's id, its IPv6 network and the private signing key
//	recovery.key  the space's id and the private recovery key
//
// A file is UTF-8 text. An empty line, or one that begins with #, says nothing. Every other
// line is a field, whose value may stand in double quotes:
//
//	node-id: "tpnid:0011223344556677"
//
// A key or an id is a prefix that names its kind, then hex: 8 bytes for a node's id,
// 16 for a space's, 32 for any key. The IPv6 network has no prefix. So a private key pasted
// where a public one belongs is refused, not used. [Fields] lists the names and prefixes, and
// each [File] its fields in order.
//
// # Reading and writing
//
// [GenerateNodes] makes keys and writes both files of each node, [Write] writes any key file,
// and [NodeKeys.Text], [NodeKeys.PublicText] and [TrustText] give a file's text without writing
// it. [ParseNodeKeys] and [ParseTrust] read the text of a node.key and a space.pub. The other
// three files have no reader here; [Field.Value] checks one value of any of them.
//
// Files are created with mode 0600 and never replaced. On Windows the mode restricts nobody:
// write into a folder that only the right people can open. Nothing is encrypted.
//
// # Errors and goroutines
//
// Errors are texts for the person who made the file and have no types to test for. They name
// the file, the line and the field, and never quote a value. What the file system answered is
// wrapped.
//
// Everything may be used from several goroutines. The zero [NodeKeys] is no usable key.
//
//archcheck:ports-only tpol-admin imports it too
package keyfile
