// Package join has the messages by which a machine joins a space of the thinkpol VPN: the join
// link, the join request, and the answers to it. It encodes, seals and checks them, and opens
// no connection.
//
// A space is one private network with its own admin. Its machines are its nodes, and its map is
// its whole configuration, which the admin app signs. Three programs take part:
//
//   - the admin app, which holds the space's signing key and has a key of its own here, the
//     app's key, that requests are sealed to;
//   - the server, a node that the new machine can reach before it is in the space. A home
//     computer can be one;
//   - the machine that wants in.
//
// Use the package to write one of the three. Members of a space need only the installed
// program.
//
// # The course of it
//
//  1. The admin app makes a [Link] and publishes a map with a place for it, a netmap.Place: the
//     right to connect to that server and ask, and nothing more, until an end date.
//     [Link.Encode] gives the text that the admin sends to the person by any chat.
//  2. The machine reads it with [ParseLink], makes its keys, seals a [Request] with
//     [Request.Seal], connects to the server and sends an [Ask].
//  3. The server passes the sealed request on to the admin app and answers [Kept].
//  4. The machine and the admin app each work out the [Code], six digits. The two people
//     compare them by voice or chat. If they are the same, nobody has replaced the request on
//     its way.
//  5. The admin app opens the request with [OpenRequest]. If the admin agrees, it publishes a
//     map with the machine in it.
//  6. The machine asks again, with the same request or a fresh one, and the server answers
//     [Approved] with an [Approval]: what it takes to open the tunnel and fetch the first map.
//
// The server knows the machine again by its [Tag] and keeps the first request of a place. The
// machine may ask as often as it likes, such as after a lost answer. A person who changes their
// mind has the machine send a [Withdrawal].
//
// # What protects it
//
// Whoever has the link's text can ask in the machine's place, so the link is a secret until it
// is used, and the [Code] is what tells the admin whose request it is. The server can neither
// read a request nor change one: requests are anonymous sealed boxes (NaCl: X25519,
// XSalsa20-Poly1305) to the app's key. It can throw a request away and make one of its own, and
// that one has another code. So an admin must never agree before the codes were compared.
//
// # The formats
//
// A link is "thinkpol://join/" and the unpadded base64url of a protocol buffer, at most 2048
// characters. A sealed request is always 512 bytes, an encoded [Ask] 544 and an encoded
// [Answer] 256, whatever is in them. Fields that a newer version adds are ignored.
//
// # Errors, zero values and goroutines
//
// Text that isn't a whole link gives [ErrLink], and a request that can't be opened
// [ErrRequest]; both are wrapped, so test for them with errors.Is. A malformed ask or answer is
// an error without a type: it comes from a broken or hostile program at the other end. Don't
// use a value that came with an error: it may be half-read.
//
// The zero [Link], [Request], [Ask] and [Answer] are not valid messages. The package keeps no
// state, and its functions may be called from several goroutines.
//
//archcheck:ports-only tpol-admin imports it too
//archcheck:domain-may-import a link, and what a server answers to it, are the words joining is in
package join
