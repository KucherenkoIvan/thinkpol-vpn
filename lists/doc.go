// Package lists makes, stores and searches sets of IP addresses, such as "every address in a
// country". It reads two public GeoIP databases, reduces a set to the fewest prefixes, and
// encodes it so that equal sets have equal bytes.
//
// It is made for the routing rules of the thinkpol VPN, which send the addresses of a list one
// way and the rest another, but knows nothing of rules. Use it where many prefixes have to be
// merged, subtracted or looked up quickly. For a lookup that gives a value for each prefix, use
// a routing table instead: a [Set] only says whether an address is in it.
//
// # Sets
//
// Collect prefixes and ranges in a [Builder], in any order, overlapping freely, and call
// [Builder.Build]. The result is a [Set], which never changes: [Set.Contains] is one binary
// search, [Set.Prefixes] and [Set.Ranges] list it, and [Set.Minus] and [Set.Intersect] make new
// ones. [Local] and [All] are built in.
//
// IPv4 and IPv6 are kept apart. An IPv6 prefix or range that overlaps ::ffff:0:0/96, the
// notation of IPv4 addresses in IPv6, is refused with [ErrMappedIPv6]. So no IPv6 entry, not
// even ::/0, puts IPv4 addresses into a set by accident, and Contains looks up ::ffff:192.0.2.1
// as 192.0.2.1.
//
// # Blobs
//
// [Set.Blob] encodes a set, and [Decode] reads it. A set has exactly one encoding, whatever its
// source and order were, so the SHA-256 of a blob can name the set. The format:
//
//	"TPIP"   4 bytes
//	version  1 byte, 0x01
//	count    of the IPv4 prefixes, as an unsigned varint, then the prefixes
//	count    of the IPv6 prefixes, the same, then the prefixes
//
// A prefix is its length in bits, in one byte, then as many bytes of the address as hold those
// bits, the rest of the last one zero. The prefixes are the fewest that cover the set, in order.
// Decode refuses any other encoding of the same set.
//
// # Databases
//
// [BuildFile] reads a database that you have downloaded and writes a blob for each list in it:
//
//   - [FormatV2flyGeoIP], the geoip.dat of the v2fly project: countries, and names such as
//     "private";
//   - [FormatDBIPCSV], the "IP to Country Lite" CSV of DB-IP: countries.
//
// A list is called by the source's name for it in lowercase, for a country its two letters.
// The package downloads nothing and brings no data. Both databases have licenses that ask for a
// notice wherever the lists are passed on: [Format.Attribution] is its text. A source of more
// than 256 MiB unpacked, or of more than 4,194,304 entries, is refused.
//
// # Errors, zero values and goroutines
//
// The errors are wrapped: test for [ErrInvalidPrefix], [ErrMappedIPv6], [ErrMalformedBlob],
// [ErrUnsupportedBlob] and [ErrUnknownName] with errors.Is. The zero Builder is ready to use, and
// a nil *Set is the empty set. A Set may be read from several goroutines. A Builder may not be
// used from two at once.
//
//archcheck:ports-only tpol-admin imports it too
//archcheck:domain-may-import what may leave past the kill switch is a set of addresses, and this is what one is here
package lists
