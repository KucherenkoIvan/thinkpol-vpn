// Package keyfile names the key files of a space and its nodes, their fields
// and the typed values they hold (docs/design/configuration.md, "The space
// directory"), and writes them.
//
// Each key value carries a prefix naming its kind (tpmapsk: for a node's
// map private key, tpwgpk: for a WireGuard public key, and so on), so a
// value pasted into the wrong line is refused, never used; a field without
// a prefix (the IPv6 network) refuses a typed value too. Only these names
// and typed values are read.
//
// Each File lists its fields in the order they are written; writers and
// readers lay files out from it. `thinkpol keygen` makes a node's files here
// and `tpol-admin space keygen` (thinkpol-admin) a space's. The node reads
// node.key and space.pub with internal/agent's own reader; the map builder in
// thinkpol-admin reads the rest.
//
//archcheck:ports-only tpol-admin imports it too
package keyfile
