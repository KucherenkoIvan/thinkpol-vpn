// Package domain holds the rules of what a node is in its space, how it is
// connected, what its member may choose, how a machine joins, and what it keeps of a crash. It knows no file, network,
// clock or log: callers bring it maps and tell it what happened, it says what to do
// ([Step]) and records what is worth telling ([Event]).
//
// # Membership
//
// The newest map of the space makes of the node one of three things ([Membership]):
//
//   - it has a section that the node runs, cut to what the node's config.json allows
//     (what is cut is rejected);
//   - it has a section that asks for what the node doesn't do as it runs, a mismatch
//     ([Fits]): a member's machine would open the map's public listeners or let others'
//     traffic out. How a node runs is its own, and no map changes it;
//   - it has no section for the node: it is removed.
//
// In the last two the node is out: it runs nothing of the map, idles, and follows the
// space's maps until one has a place for it again. No older map brings it back.
//
// A node that is out still keeps its machine's network as it means it, the kill switch
// first. The one exception is a member's machine that starts on a mismatch: it leaves
// what a crashed run left, the kill switch too, as found until a map says otherwise.
//
// # The connection
//
// One table for every node. A device moves by all of it; a closed off node is always
// meant to be up, is never asked to connect or disconnect, and serves instead of runs.
// "Refused" is a bug in the caller ([InvalidMoveError]); "-" changes nothing. A closed
// off node whose retry is due applies its map in place, and stays retrying until it serves.
//
//	             stopped    starting   running    removed    retrying   serving
//	connect      starting   refused    -          -          starting   refused
//	 while out   removed    refused    -          -          removed    refused
//	disconnect   -          refused    stopped    stopped    stopped    refused
//	map fits     -          refused    apply      starting   starting   apply
//	map is out   -          removed    removed    removed    removed    removed
//	retry due    -          -          apply      -          starting   -
//	mode changed -          -          starting   -          starting   -
//	started      refused    running    refused    refused    refused    refused
//	start failed refused    see below  refused    refused    refused    refused
//	served       refused    serving    refused    -          serving    serving
//	 nothing     refused    retrying   refused    -          retrying   retrying
//	quit, leave  -          refused    refused    refused    refused    refused
//	node ends    stopped    stopped    stopped    stopped    stopped    stopped
//
// A failed start is retried, unless it is the member's own Connect from stopped: that one
// is told, and leaves the device stopped. The node's first start ends the node.
//
// Every state but stopped is meant up. A stop is no disconnect: the node ends meant up,
// and a restart in the same boot connects again ([StartsConnected]). A quit is a
// disconnect whose end is final, and leaving the space is a quit after which the machine is
// no node.
//
// # What may leave
//
// The kill switch holds ([Connection.Holds]) while its toggle is on, connected or not;
// with the toggle off, on a device whose split tunnel isn't the space's, while the
// connection is meant up (the crash posture), unless config.json opts out; and, whatever
// was chosen, from a change of mode until its start ended. Otherwise a device in mode
// lan has none: it would refuse everything outside the overlay, which the OS routes.
// After a quit nothing holds.
//
// What goes past it is [Connection.MayLeave].
//
// # What a member chooses
//
// Each of a node's [Settings] is the member's choice, else the owner's in config.json,
// else the space's in the map ([SpaceChoices]), else the built-in one ([Settle]), a
// member's "off" over an owner's "on" too. The space's are those of the last section the
// node could run, so one that is out keeps them, and its kill switch, until it restarts. A
// choice is checked against the map when it is made ([PickMode], [PickExit],
// [TransportChoices.PickTransports]) and stays when a later map no longer has what it
// names, which then counts as not chosen. config.json's word on what a map may use is no
// default: nothing goes past it ([Allowed.Narrow]).
//
// # Joining
//
// A [Joining] is over at one of the final states of [JoinState]. A dead link can't be told
// from a wrong clock: a server answers both as somebody else, or not at all ([JoinEnded]).
// Three such refusals in a row end it, but not while the server has the join request and
// the link hasn't ended, for then the server may only be starting.
//
// Until the server has the request, asking ends with the link. While the request waits,
// it goes on for 10 minutes more, for an answer lost with a connection. A machine that was
// off, and whose request was kept, asks until 7 days after the link's end: it may have been
// approved meanwhile, and its place stays that long after an approval.
//
// # The last run
//
// A node that runs closed off keeps no trace of a crash on its disk, for whoever takes it to find, and neither
// does one that isn't known to be a member's ([KeepsCrashTrace]). Of a [LastRun] the head is
// kept, as text.
//
// # Plugins
//
// A plugin is the transport that it is installed as: what its machine's administrator calls
// it, or itself, but never one that thinkpol has already ([Plugin.InstalledAs]).
package domain
