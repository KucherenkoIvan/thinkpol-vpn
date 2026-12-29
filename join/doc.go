// Package join is what a machine, a server and the admin app say to each other
// before the machine is in the space (docs/design/control-plane.md "A device
// joins by a link"). It opens no connection and imports no data plane, so the
// admin app can use it too.
//
//	admin app                 server                       machine
//	  Link ────────────────── by any chat ───────────────►  ParseLink
//	  map with a netmap.Place ─►                            Request.Seal
//	                          DecodeAsk ◄─── Ask ───────────
//	                          ─────────── Answer: Kept ───► Code, to read out
//	  OpenRequest, Code ◄──── the sealed join request
//	  map with the machine ──►
//	                          ─────────── Answer: Approved ► tunnel, first map
//
// The server is not trusted with more than passing a join request on: it can't read
// one, and one it made itself has another [Code]. It never gets the join code.
//
// An [Ask] and an [Answer] each have one size, whatever is in them, and it is a
// size WireGuard's packets have, so neither stands out on a link.
//
// A machine asks again whenever its connection is new or an answer may have been
// lost, with the same sealed join request or a fresh one: the server knows it by
// [MachineTag] and keeps the first request. A member who stops joining has it withdrawn
// ([Withdrawal]), until it is approved; the link stays with that machine.
//
//archcheck:ports-only tpol-admin imports it too
//archcheck:domain-may-import a link, and what a server answers to it, are the words joining is in
package join
