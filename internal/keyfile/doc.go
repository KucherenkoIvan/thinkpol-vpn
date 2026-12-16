// Package keyfile names the key files `thinkpol dev keygen` writes, their
// fields and the typed values they hold (docs/design/config-revision.md,
// "The space directory").
//
// Each key value carries a prefix naming its kind (tpmapsk: for a node's
// map private key, tpwgpk: for a WireGuard public key, and so on), so a
// value pasted into the wrong line is refused, never used; a field without
// a prefix (the IPv6 network) refuses a typed value too. Only these names
// and typed values are read.
//
// Each File lists its fields in the order keygen writes them; writers and
// readers lay files out from it. The package holds the names, layouts and
// value format only. The node reads node.key and space.pub with
// internal/agent's own reader; the map builder reads and writes every key
// file with internal/devmap.
package keyfile
