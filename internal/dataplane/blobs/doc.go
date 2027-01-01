// Package blobs fetches content-addressed files (lists, later releases)
// from peers by hash, verifies, caches and serves them, with no outside
// server (docs/design/routing.md "Lists"). It also carries the
// newest map between a device and its servers ("Maps" below), tells the
// admin's device what a server knows ("A server's news"), and brings the question for
// a p2p link to a peer ("P2P links").
//
// The signed map says which blobs exist: its header lists every blob the
// space uses (the availability set servers hold and pass on), and each
// section names the blobs its node uses. A [Service] holds what its node's
// map asks for ([Plan].Want, from [PlanFrom]), fetches what it lacks from
// the node's WireGuard peers through the overlay, checks every blob against
// its reference (size, SHA-256, and for a GeoIP list that it decodes)
// before holding or serving it, and serves what it holds to its peers.
// Nodes fetch only from peers, never from outside the network.
//
// # Roles
//
// Servers serve. A server's worker holds the header's whole set: from the
// seeds it was provisioned with, which the supervisor sends it, or fetched
// from other servers. It answers on its own overlay addresses, only to its
// WireGuard peers, and only for blobs it holds, all of which a signed map
// of its space listed.
//
// A device holds the blobs its section names and passes none on. It answers the
// question for a p2p link, with ingress on the one for the map ([Plan].KeepsMap is off),
// and with that or a telemetry key the one for news ([Plan].KeepsNews). It listens only
// while its map lets a peer in, or a machine that asks to join, or has such a key.
//
// So each kind of question has an [Answer], and a node gives the service those for
// the kinds it answers ([Options].Answers). Any other kind gets statusBadRequest.
// A peer that may sleep ([Peer].Sleeps) is asked for nothing but a p2p link.
//
// # Protocol
//
// TCP on the overlay, port [Port] (4717), to a peer's overlay address:
// inside WireGuard, so the far end is the peer WireGuard authenticated, and
// nothing about it shows on the wire beyond ordinary tunnel traffic. Both
// sockets are bound to the overlay's TUN, so only traffic through the
// tunnel reaches the service and nothing it sends can leave another way.
// One request per connection, for one blob by its SHA-256:
//
//	request:  "TPB" | version 1 | SHA-256 [32] | offset [8, big endian]
//	response: status [1] | (statusOK only) length [8, big endian] | the blob's bytes from offset on
//
// A server answers statusOK only for a blob it holds, which is always one
// a signed map of the space listed; anything else gets statusNotHere,
// whether the hash is unknown or merely not held, so the service is no
// oracle beyond the availability set the peer already has. Only the
// current plan's peers are served, by overlay address: a connection from
// any other source is closed unanswered, and a transfer stops as soon as
// a new plan no longer has its peer. The length is the blob's size less
// the offset; the client knows the size from its own map and refuses any
// other. offset lets a client resume a transfer that broke (up to three
// times from the same peer); the whole blob is checked once it is
// complete.
//
// # Fetching
//
// A node fetches the blobs its map asks for in the map's order, from its
// section's WireGuard peers in order (each at its overlay addresses, IPv4
// first, IPv6 only while the overlay carries it). It uses a blob only once
// its size and SHA-256 match the map, and a GeoIP list decodes. A peer that
// doesn't hold the blob, is busy, sends anything else, or trickles below
// [Limits].MinRate on average (a transfer of n bytes gets DialTimeout plus
// n/MinRate in all) is skipped for the next. A good copy in the node's
// [Store] is used before any peer is asked. A blob that matches its
// reference but doesn't decode is the map's fault, not a peer's: it is not
// fetched again until the map changes. A new map abandons a transfer under
// way. While something is missing the rounds repeat with a backoff, and wait for a link
// where none is up ([Plan].Linked): they aren't what opens one that is suspended.
//
// A list in use is replaced only once its successor is verified: the
// previous map's blobs stay held only until every blob the current map
// asks for is held. On a device that holds across restarts too: the
// [Store] keeps the blobs the node uses, and its index is where the
// previous version of a list comes from while the current map's isn't held
// yet. A fetched blob the store keeps is saved before the node logs it
// fetched; the line's stored field says whether the save succeeded (a
// failed one is warned first, with the blob's kind and name).
//
// # Bounds
//
// A blob is at most [Limits].MaxBlob bytes ([MaxBlobSize], 16 MiB) and the
// blobs the current map asks for at most [Limits].MaxHeld together:
// [MaxHeldSize] (64 MiB) on a device, [ServerMaxHeldSize] (16 MiB) on a
// server, where the header's whole set is held in a worker's memory per
// space and the map builder keeps the header within it. More is skipped
// and reported. A server serves at most [Limits].MaxConns connections at
// once (16), [Limits].MaxConnsPerPeer per peer address (2), past which a
// request is answered busy, at [Limits].ServeRate bytes per second for all
// of them together ([DefaultServeRate], 2 MiB/s); a client fetches one
// blob at a time, one peer at a time.
//
// The records a server keeps are in memory only, at most 64 KiB and 15 minutes old
// together, but for the newest. An asker takes at most that, one record of 64 KiB and the
// places' requests in an answer.
//
// # Maps
//
// Nodes tell their neighbors the version of the map they run in every probe
// (path.Node.SetVersion). A difference makes a device ask: it opens the connection, to
// the port of a server or of a device with ingress on, and whichever end has the newer map
// sends it whole. A server asks only those a map leaves out (below). A device that answers asks as well, since a space
// may have no server. The request is as long as a blob's:
//
// Versions here and in probes are [netmap.Header.Order], so after a recovery a
// map of the new signing key is newer than any of the old one.
//
//	request:  "TPM" | version 1 | newest map taken [8] | version run [8] | its envelope's length [8] | zeros
//	response: status [1]
//	  statusOK    the server's map is newer:   length [8] | envelope
//	  statusSend  the device's is: it sends the envelope, and the server answers
//	              statusSame (taken) or statusBadRequest (refused)
//	  statusSame  neither is
//
// Access is a blob's: the plan's peers, others closed unanswered, and a peer
// the plan drops during a transfer gets nothing more and hands in nothing.
//
// An envelope is taken only through [netmap.Map.Next] on the plan's map (signed
// by the space, newer), and goes to [Options].TakeMap; the service itself never
// runs it. The owner puts it where the node looks for maps, and the next plan
// has it. A version is taken once whatever TakeMap says: a node that can't
// write its map file doesn't fetch the same map again.
//
// Whom a device asks:
//
//   - a peer that tells another version;
//   - every peer, once its map was replaced, or once a neighbor tells an older
//     version than the map it started with: servers it has no link to tell it
//     nothing;
//   - every peer, when a server on the way that is no peer tells a newer
//     version: that one can't hand it over, those behind it may.
//
// It asks one at a time, the first time after a wait of 0.2 to 1 s, drawn, so that
// devices that heard at once don't ask at once. The next question to a peer waits
// 15 s, each further one twice as long as the one before, without a limit, until the device's own
// map changes. That is the retry and the bound on a neighbor that lies about its
// version: in a day it costs about a dozen questions. A neighbor that was away,
// having told nothing between two failed questions, starts over at 0.2 to 1 s
// with the first version it tells. A server behind another tells nothing, so it
// gets the map no later after its return than it was away; and not at all if
// every device that knew it lacks the map restarted or reconnected meanwhile,
// since none asks at its start whom it can't hear.
//
// A server takes a map from at most two peers at once, one each, of at most
// [netmap.MaxEnvelopeSize]; past that it is busy. What it sends counts against
// [Limits].ServeRate, and both ways [Limits].MinRate and IdleTimeout end a
// transfer that trickles or stalls.
//
// # Those a map leaves out
//
// Once a node has applied a map that ends its link with a neighbor, as of a removed one, it
// accepts nothing of it. So before that it hands the map to each such neighbor, if the link is up
// ([Service.HandToLeftOut]), in the exchange above from both sides at once: it asks the neighbor,
// a server too, and has it hear the new version, since one that doesn't listen can only ask.
// The map is applied when all of them have it, and [HandWithin] later at the latest:
// whatever one sends, or doesn't, costs the others no more, and it is out then. It isn't
// tried again. The other neighbors may take the new map meanwhile.
//
// # A server's news
//
// The admin app wants to know which map each server runs, which machines wait
// there to join (package join), and how the server does: its telemetry (package
// telemetry). Its device asks ([Service.WatchServer]):
//
//	request:  "TPW" | version 1 | sum of the map version and places the asker has [16] | its newest record [16] | now [1] | zeros
//	response: statusOK | length [8] | map version [8] | count [1] | for each place: its id [8], the sealed request [512]
//	          | the record made for now: length [4] (0: none), sealed | for each record: length [4], sealed
//
// A record is all there is to say of the server at one moment, sealed to the app's key
// before this package gets it ([Service.KeepRecord]): the newest is from the latest
// change of a link or a problem, those before it from earlier ones. The answer has those newer than the asker's newest, or all if
// that one isn't here: the asker was away for long, or the server restarted. A record is
// known by its first 16 bytes, of a key drawn for it alone.
//
// While somebody looks, the device asks with now set, every 10 s, and is answered at once
// with a record that has figures too. That one isn't kept.
//
// The server answers once its news differs from what the asker has, at once or
// weeks later, and nothing goes over the connection meanwhile, not even TCP's
// keepalives: an open question adds nothing to the link's rhythm. The asker asks
// again after each answer. It can't tell a question the far end has forgotten (the
// server restarted, this device slept) from one that is still open, so it asks anew
// when a neighbor's link comes up ([Service.AskAgain]) and with each new plan, never by the
// clock. A question that failed goes again after 5 to 10 s, then after twice as long
// each time, up to 10 to 20 min. A server behind another one that restarts is so
// asked again only at the next of these.
//
// An open question takes none of the transfers' places. A peer has at most two; one
// more ends its oldest, which is likely one its asker lost. Any peer of the plan may
// ask: only the admin app can open a join request or a record.
//
// # P2P links
//
// A machine that wants a p2p link to a peer (transport p2p) asks it here
// ([Service.AskP2P]):
//
//	request:  "TPD" | version 1 | the attempt's secret [32] | zeros | addresses
//	response: statusOK | addresses, or another status: refused
//	addresses: how many [1], at most 8 | for each: IPv4 [4], port [2]
//
// The peer is who WireGuard says it is; whether it may have a p2p link, and which
// addresses may be sent to, is for the function given to [AnswerP2P]. An answer takes
// one of the transfers' places.
//
// # What it shows
//
// The header's hashes are visible to every node holding the envelope. For
// public lists that tells a node only that the space uses, say, some
// country's GeoIP list: an accepted leak (RESIDUAL-RISKS.md RR45).
package blobs
