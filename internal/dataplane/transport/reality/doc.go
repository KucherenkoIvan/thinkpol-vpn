// Package reality is the disguised transport for client → entry links: it
// speaks REALITY's handshake, so a listener borrows a real site's TLS (the
// target) and anyone without a valid short id is spliced to that site
// (docs/design/transports.md "Transports"). Links are TCP; packets travel
// as frames inside TLS 1.3 records.
//
// # The handshake
//
// The dialer sends a Chrome ClientHello (uTLS, HelloChrome_Auto) whose
// 32-byte session id is a seal:
//
//	session id = AES-256-GCM(key, nonce = Random[20:32],
//	    version [3] | 0 | Unix seconds [4] | short id [8],
//	    additional data = the ClientHello handshake message, session id zeroed)
//	key = HKDF-SHA256(X25519(client share, listener key), salt = Random[:20], info "REALITY")
//
// The client share is the hello's standalone X25519 share, else the X25519
// half of its X25519MLKEM768 share; a hello without X25519MLKEM768 before
// its X25519 share is refused, as REALITY's server refuses it. The short id
// (8 bytes, the link's credential and verifier) is a shared secret.
//
// The listener reads the first TLS record before answering anything. It
// must be one ClientHello for one of the listener's server names, offering
// TLS 1.3, whose seal opens under one of the listener's keys, names a short id in
// the table, was sealed within the time window (five minutes by default,
// transport.MaxClockSkew, never more) on the listener's clock
// (Options.Now), not before the second the listener started in (udp's
// start rule, transport.StartRule: its replay memory starts empty), and
// wasn't seen before. A listener has two keys, the current one and the one from
// before the space's secrets were last replaced (one nobody knows, if there is
// none), and always tries both, so its answer takes as long on every server. The
// handshake goes on with the key that opened the seal. The previous key stays
// until a map drops it: past its end no listed short id goes with it.
//
// Without an Admission.Camouflage, what fails is spliced to the target, raw
// and whole, so a prober completes a handshake with the real site and sees
// its certificate; the timing is the site's too. As REALITY's own server
// does, the listener dials the target when it accepts a connection, before
// reading anything, and passes each chunk of the hello on as it arrives:
// whatever the target answers, and its closing, reach the client as they
// happen, so a prober that stalls is closed when the site would close it.
// Only the last byte of a whole hello waits until the listener decided:
// on a hello that fails it follows at once; on one that authenticates
// REALITY sends it under its own lock, so the target can't answer before
// REALITY took the connection (a target answering first would have its
// real ServerHello spliced to the authenticated client). Each read from
// the client goes on in one write, so the target sees the client's
// segments as the site would (a record header forwarded on its own made
// the lab's nginx fail on it and reset the rest). A client whose read
// that completes the hello carries more bytes isn't a dialer (ours sends
// nothing more until the ServerHello): it is spliced as a stranger, its
// hello still checked, so a replay is counted as one. Bytes that come in a
// later read aren't seen in time, and that hello is decided alone: the
// rule is camouflage (looking like the real site would to such a client),
// not authentication, which rests on the replay cache and the start rule.
//
// A target that can't be reached closes the connection. The target's FIN,
// even before it sent anything, reaches the client as a half-close and
// what the client still sends goes on to the target, whose reset (a site
// that closed whole, or ended its lingering close) resets the client at
// once: the listener keeps watching the target after its FIN, so a
// prober writing after the FIN gets the reset at the write the site's own
// would draw, and a site still reading gets everything, where REALITY's
// server closes both (a difference the lab's prober caught under load).
// The target's reset at any time, or a write to it failing on one,
// resets the client, once what the target sent before it (its FIN
// included) was passed on; a client with no room for that is reset at
// once, as the site's kernel would. The client's FIN before its hello was
// whole closes both. Once spliced, each side's FIN is passed on as a
// half-close, and the other direction ends once it was idle for 5 s, which
// REALITY's server doesn't do (a client that stays silent after the site
// closed would hold both connections for good; an answer that keeps
// flowing isn't cut). A splice's write may wait 60 s without progress, nginx's
// send_timeout, which runs between two successive writes, each that makes
// progress starting it again: a client that stops reading is cut 60 s
// after its last progress, both connections closed, rather than holding
// its splice for good, and one that reads slowly isn't cut. A splice
// relays at most 8 KB at a time, so behind a slow reader the target's
// nginx progresses at least as often as it would serving that reader
// itself (each time about a third of its send buffer frees), and its own
// send_timeout cuts no reader the site alone would keep. Closing
// the listener ends its splices, cancels its dials to the target and
// waits for both. A standalone listener (a device-mode node's) gives the
// hello at most 10 s from accept, as the supervisor's routing deadline
// does behind a shared listener: what isn't whole by then stays spliced
// to the target. With an Admission.Camouflage, the hello is read whole
// (for at most 10 s) before anything is dialled, and what fails goes to
// the camouflage.
//
// A listener bounds what it holds before and instead of a link, each
// connection costing it two descriptors (the client's and the target's):
// at most 1024 connections whose hello is being decided (from before the
// target is dialled until the decision) and, apart from those, at most
// 1024 spliced to the target, each for as long as both ends keep it going
// (the write and idle bounds above). Past either, a new connection is
// closed, and the caller told so (StreamBoundClosed). Kept apart,
// strangers holding splices open (an HTTP keep-alive a minute, or
// readers stalled for up to the write bound) close only other strangers,
// never a member's hello; but a stranger closed right after its hello
// where the site would answer is a camouflage tell, so filling the splice
// bound is one, not only unfairness. What still starves members is a
// sustained flood of new connections each sending nothing until the
// hello deadline (RESIDUAL-RISKS.md RR38).
//
// Replays are remembered by sealed session id while their sealed time is
// in the window, in memory per listener, so the start rule above is what
// refuses a capture replayed after a restart (what it still lets in is
// RESIDUAL-RISKS.md RR34's). The memory is a cache per space: within a
// space each short id has a share of at most 1024 at once and the cache
// at most 65536 (past either, a new hello is spliced too), so a
// credential dialling faster than any device would fills its own share
// only, and a space's map listing enough credentials to fill its cache
// refuses its own hellos, never another space's, and learns nothing of
// another space's traffic. A hello is checked under its space's cache
// alone, so one space's full cache doesn't hold up another's hellos.
// Each entry is forgotten when its own sealed time leaves the window; a
// space's cache once it left the table and remembers nothing fresh. A
// replayed hello is spliced like any failed authentication.
//
// Two peer links sharing a short id are both rejected, not one guessed,
// with one exception for links of different spaces (a shared listener's
// merged table): one that was in the table before, alone in its space,
// stays and only the newcomers are rejected, so one space's map can't
// knock out another's link by listing its short id. With neither in the
// table before (both new, or a fresh start), both are rejected.
//
// The listener takes a table change in a goroutine of its own. Until it
// has, a short id the change added fails authentication like any other:
// spliced to the target (or given to the camouflage), so the client's
// REALITY handshake fails and it dials again. A short id the change removed
// between a hello's authentication and its admission is checked again at
// admission, so its connection closes instead of becoming a link.
//
// An authenticated connection's TLS handshake is REALITY's server
// (github.com/xtls/reality, an unmodified MPL-2.0 module dependency, see
// TP-087's Notes), given the ClientHello again and the target connection
// dialled at accept, which has all of the hello but its last byte
// (REALITY forwards the hello again; all of it but that byte is dropped):
// it imitates the target's ServerHello
// and post-handshake records, and answers with a certificate of its own,
// an Ed25519 key whose signature is HMAC-SHA512(auth key, public key), the
// auth key being the seal's key. It checks the seal again, with its time
// on the real clock, not Options.Now, and splices what it refuses to the
// target itself, whatever the Admission.Camouflage. Its handshake is
// bounded (15 s) once the hello authenticated; that bound stays on a
// connection REALITY refuses and splices, so a legitimate hello at the
// window's edge that REALITY refuses is cut after 15 s (known).
//
// Listen binds its address first, one address family only: "tcp4" for an
// IPv4 or IPv4-mapped address, "tcp6" (IPV6_V6ONLY) for an IPv6 one, as udp
// does. The map
// gives a dual-stack server one listener per family on a port (0.0.0.0:443
// and [::]:443), and on plain "tcp" Go would make the first wildcard a
// dual-stack socket, leaving the second unable to bind for good. Listen
// checks the target (below) only once its address bound, so a listener
// that can't bind never dials the target; it closes that socket at once
// and listens again after the check. Held through the check, the port
// would take connections and answer none of them for seconds, which a
// prober would see. (How a shared listener's first connections reach the
// workers is the supervisor's: TP-278.)
//
// A server's agent retries a listener that failed a random 3 to 7 s after
// each failed apply (uniform, 5 s on average: agent.RetryAfter). A target
// whose check failed is held for a wait drawn at random from the upper
// half of 10 s, doubling with each failure in a row up to 2 minutes, per
// target and server names for the transport's life; until then Listen
// fails at once with the last check's error, dialling nothing. So a
// failing target isn't dialled at every retry. The wait starts once the
// check ended, and a held check runs again only when a retry calls Listen
// after the wait ended, 0 to 7 s after it ends: 5 to 17 s after the first
// failure, then 10 to 27 s, 20 to 47 s, 40 to 87 s and, at the cap, 60 to
// 127 s apart, plus the check's own time, up to 10 s (20 s if detection
// stalls). Those gaps are not multiples of one period (a check time that
// stays the same adds a constant to a random gap, which brings none back),
// so folding the re-check times by any period doesn't line them up; a
// censor still sees the series itself, short hellos to one target (only
// SYNs, from a target that silently drops packets) whose gaps grow to 1 to
// 2 minutes and stay there while the target stays down (RESIDUAL-RISKS.md
// RR66). The cap is a trade-off: a server that started before its uplink
// (or its target) came up serves within about 2 minutes of the target
// becoming reachable, and a target that stays down is dialled about once
// every 1 to 2 minutes from the server's address for as long as it stays
// down. Each re-check sends one hello per server name, and after a check
// whose detection stalled it re-runs REALITY's detection for the stalled
// keys (up to 6 connections per server name, with ChangeCipherSpec
// records). A check that passed isn't repeated: the agent keeps a listener
// that opened across its retries, until the map changes it.
//
// Before checking the target, Listen has crypto/x509 read the system
// roots, which on Linux and the BSDs it does from disk once per process,
// on first use, with no bound: neither of the 10 s bounds below counts
// that read, which can take longer than that on a loaded disk. A Listen
// whose context ends during the read returns then; the read goes on.
//
// Listen then completes a TLS 1.3 handshake with the target for each
// server name, through Control, within 10 s, and fails, naming the target
// and the reason, unless the target's certificate verifies against the
// system roots: REALITY's detection of the target's records stores the
// same empty result for a certificate it can't verify as for a site that
// sends no records, and the target would be imitated without them. A
// target that doesn't speak TLS 1.3 fails too, the error saying so:
// REALITY imitates only a TLS 1.3 ServerHello, so every authenticated
// handshake would fail.
// Options.TrustTargetRoots replaces the system roots for tests and the lab
// only; REALITY's detection still uses the system roots, so a target
// trusted that way is imitated without post-handshake records.
//
// Then Listen has REALITY learn the target's post-handshake records and
// waits for that, up to 10 s; REALITY dials the target for that without the
// Control hook, and verifies it against the system roots. Besides the
// records, REALITY's detection learns how many ChangeCipherSpec records in a
// row the target tolerates: on one more connection per server name and ALPN
// it sends the target 2 of them, then, unless the target alerted within a
// second, 15, then 16. It runs once per process for each target, server name
// and ALPN, and again only when a Listen re-runs a stalled detection
// (below): not at every Listen, never for a handoff worker, and nothing a
// client or prober sends triggers it. A site that refuses the records, like
// nginx, gets only the first 2 and logs "unexpected ccs message" with the
// client's address, which is the server's: the site's operator learns the
// address of every server using it as camouflage, at each restart, and
// whoever watches the server's uplink sees the ChangeCipherSpec records in
// the clear and the detection's ClientHellos: of its 6 connections per
// server name, the 4 that don't offer h2 send Go's ClientHello and the 2
// that do send Chrome's (RR66). Stock REALITY does the same, so this marks a
// REALITY server, not thinkpol in particular. Listen fails if REALITY's
// detection didn't end (the target stalled): REALITY keeps what it learned
// per process, and would otherwise hold every authenticated handshake for
// good. REALITY's detection runs on after Listen gave up on it, with no
// deadline, and would store an empty result over a later detection's pending
// one, so detections of a target are serialized: a later Listen fails while
// the earlier detection still runs, then forgets every result it left and
// detects again. A result isn't that detection's last write (having stored
// the records it read, it closes its connection, then checks the key once
// more), so a result it left is forgotten only once it has stood for a
// second. A detection whose target accepted the connection and then stays
// silent never ends: its keys stay pending, and every later Listen for that
// target fails until the process restarts. A caller retrying Listen should
// know that a failure naming an earlier detection won't clear on retry while
// the target stays silent; the checks' backoff (above) spaces those
// retries out too.
//
// The dialer checks the certificate the same way. Anything else (a real
// certificate: the connection was spliced, or a man in the middle
// answered) fails the dial with ErrNotAuthenticated, but only after the
// handshake completes, as a browser's unused preconnect would end, rather
// than with an alert no browser sends to a valid site.
//
// What REALITY's own server still tells a censor (the upstream dial on
// every connection, its ServerHello against the target's) is RR31's.
//
// The dialer's TCP connect gets Options.ConnectTimeout (default 2 s, the
// option connect_timeout) per attempt: on a path that drops some 5-tuples'
// SYNs, the kernel's own retries reuse the 5-tuple and share its fate, so
// an attempt that times out is retried on a fresh socket, from a new
// source port, within the dial's context; a refusal isn't retried.
//
// Every link's TCP connection, dialled or accepted (a worker's included,
// on the descriptor its supervisor handed over), holds at most a bound of
// bytes not yet sent (TCP_NOTSENT_LOWAT: transport.SetTCPNotSentLowat),
// the option unsent_limit_bytes: past it the link's writer waits, and what
// the path layer sends meanwhile waits in the link's queue, where its
// WireGuard control lane and CoDel act (internal/dataplane/path, "Send
// queue"), rather than behind the kernel's own buffer. The bound adds at
// most its size at the path's rate to a packet's wait and doesn't limit
// the bytes in flight. Linux holds the write itself; macOS only stops
// reporting the socket writable, so there the link's writer asks before
// each record and waits for the kernel's notification, 250 ms at most
// (unsentGate): it holds up to the bound and a record. Windows has none.
//
// By default (Options.NotSentAuto, unsent_limit_bytes "auto") each link's bound
// is its own: 16 KiB from the start, then a quarter of its bandwidth-delay
// product from the path layer's view of it (link.ObservePath, NotSentFor),
// 16 KiB to 4 MiB, lowered with any drop and raised by half or more. The
// round trip the path layer measures includes the bound's own wait, and
// under a two-way load the far end's, so under a saturating load the bound settles near a
// third of the rate times the path's own round trip one way, a half both
// ways, or up to a third under it, and adds that much to a packet's
// wait; below about 0.5 Mbit/s at a 100 ms round trip the 16 KiB floor holds more. A
// fixed size either held too much at 2 Mbit/s or cost goodput at
// 100 Mbit/s and 100 ms (TP-305's numbers). A socket that refuses the
// option keeps the kernel's own bound under auto: the link is made, and
// its first view reports the refusal, which the path layer counts and
// logs; a fixed bound refused fails the dial, or closes the accepted
// connection, logged (Options.Log). The socket call is the only
// OS-specific part: the estimate is the path layer's, from its own frames.
// A link's Diag shows the bound in force as `unsent_bound` (0: the
// kernel's own).
//
// A listener keeps a credential's two newest links, so the path layer can
// replace a degraded one make before break: a third supersedes the oldest
// (ErrSuperseded).
//
// A link judges its own loss (Health, docs/design/link-health.md): each
// time it is asked it reads its TCP connection's send counters
// (transport.TCPResends: TCP_INFO on Linux, TCP_CONNECTION_INFO on macOS,
// SIO_TCP_INFO on Windows) into its loss windows (LossWindows: 512 KiB each, a
// window older than a minute starting over), and two in a row resending
// the option loss_threshold_percent or more (default 4 %) make it degraded
// for loss, until a window under it. Its Diag shows the latest window's
// share as `resent_share`. A link nobody asks (an accepted one) or that
// can't read its counters stays healthy and shows no share. It
// never reports down.
//
// # Frames
//
// A link's stream is frames inside TLS records: packet frames and, where
// shaping pads a record, a padding frame at its end:
//
//	packet:  length [2] (1 to 8192, top bit clear) | packet
//	padding: 0b11 | length [14 bits] | zeros [length]   or   0x80 (one byte)
//
// The receiver reads frames off the stream, never needing record
// boundaries, so it undoes padding from the wire alone, and a frame may
// straddle two records. Dynamic record sizing is off at both ends, so a
// record's size is what the writer and shaping made it.
//
// # Writes
//
// Unless the option coalesce is false, a link writes the frames the path
// layer already has queued as one stream of records, and nothing waits at
// the writer (docs/design/transports.md "Writing what is already queued").
// The path layer's writer hands it each frame it takes
// and says whether more still wait. The link sets its own record cap:
// full records, or below about 26 Mbit/s a number of whole frames (rate ×
// 5 ms, CoDel's target, over the largest frame, at least one), the rate
// being PathView.CurrentRate, the path layer's current half window; one
// frame until there is a rate. While frames wait, the link holds
// what is less than the cap and writes each record as it reaches it. A
// full record is 16384 bytes of plaintext, 16406 on the wire, and a frame
// that doesn't fit goes on in the next record; a record of whole frames
// never splits one, so its size is one a packet per record would sum to.
// When nothing waits, or the path layer ends a record early (before a lone
// handshake message or liveness frame), what is held
// goes at once as a last, partial record. A frame alone is one record, as
// before TP-304. Each record is one write on the TCP connection, which
// Go's TLS does for every record anyway. The far end reads a frame only
// once its whole record arrived: up to (record - frame) / rate later than
// alone: at most 5 ms below about 26 Mbit/s, where the cap binds, and
// 1.3 ms at 100 Mbit/s for a frame at the head of a full record.
//
// A link's Diag counts the records it wrote (`records_out`) and, only
// with coalescing on, those that reached the cap (`records_at_cap`). The
// rest are the ends of the writer's runs, and what a lone handshake
// message or liveness frame ended early.
//
// The unsent bound above meets the records at its 16 KiB floor, where a
// slow or LAN link's bound sits: a write is taken while the unsent bytes
// are under the bound, and on Linux a writer blocked on it is woken once
// they fall under half of it. So a coalescing link holds 8 to about 24
// KiB unsent, and has half the bound's drain time to bring the next
// record; on macOS it is woken at the bound, so it holds 16 to 32 KiB.
// While the writer waits, the next record's frames wait in the path layer's
// lanes.
//
// # Shaping
//
// Each end pads its records as its transport.Shaping says: to buckets
// (record sizes, header and tag included, up to 16406 bytes, one full
// record) or at random (at most MaxRandomPadding bytes, and never past a
// full record). Padding is per record, whatever the record carries: a
// record of several frames is padded once, as a record of its size, and a
// full record needs none. Under a map's buckets a record takes only the
// whole frames that the largest bucket holds, so that its size is always a
// bucket's; a frame longer than that is alone in its record. The map's batching window, jitter and cover
// traffic are refused (transport.ErrUnsupportedShaping); the writes above
// hold nothing back and are not a batching window. Overhead is 24 bytes
// per packet (record header, inner content type, AEAD tag and frame
// length), plus the largest random padding: a packet alone in its record,
// the worst case.
//
// A shaping that asks for no padding pads every record to at least
// MinRecord (512) bytes, a product default the lab set (TP-201): unpadded,
// a rekey's two records show in the sizes of WireGuard's handshake messages,
// and a censor that watched for them caught reality within two rekey
// periods. The cost is up to 488 bytes on each small record (a TCP ACK
// through the tunnel, a ping), once per record however many small frames
// it carries; a full record is unchanged. A map that pads to buckets or at
// random gets what it asks for instead; it can't ask for no padding at
// all. What the floor still shows (the rekeys' timing, and the floor
// itself) is RESIDUAL-RISKS.md RR65.
//
// # Settings
//
// The listener's settings are a RealityListenSettings (X25519 private key, the previous one,
// target IP:port, server names, time window); a dialer's a
// RealityDialSettings (server name, the listener's public key,
// fingerprint: only "chrome" so far); a peer link's a
// RealityInboundSettings, empty. The target is an IP literal: nodes never
// resolve names.
//
// # Options
//
// The node's own settings for reality are its options object
// (config.json's transports.reality.options), which core passes unread
// to Configure (transport.Transport): four keys, each bounded, a refusal
// a transport.OptionError naming it.
//
//   - connect_timeout: each TCP connect of a dial, from 500ms to under the
//     path layer's whole dial (path.DefaultDialTimeout, 6s); 2s by default
//     (DefaultConnectTimeout).
//   - unsent_limit_bytes: the unsent bound above: "auto" (the default), 0
//     for the kernel's, or MinNotSentLowat to MaxNotSentLowat bytes.
//   - loss_threshold_percent: the share of bytes resent, 0.5 to 50, that
//     makes a loss window lossy; 4 by default
//     (DefaultLossThreshold).
//   - coalesce: the writes above, true by default; false writes each packet
//     as a record of its own.
//
// Configure starts from the transport as New built it (Options), so a
// key it leaves out changes nothing, and a key it holds overrides what
// Options said.
//
// # Behind a shared listener
//
// On a server node the supervisor owns the public address
// (transport.StreamRoutable). One StreamRouter serves every reality
// listener of the supervisor, over the merged table of every space
// served: it holds the table and the replay cache (per space, remembered
// for five minutes whatever each listener's window) and the start rule,
// taken when it was made. ListenStream binds a public listener to it
// (another transport's router is an error), after the same checks as
// Listen (the target's certificate, then REALITY's detection of its
// records), and reads what REALITY learned of the records out of its
// per-process store into the listener's handoff settings (its settings
// and the records, JSON: the supervisor and its workers are one binary).
//
// The public listener's RouteStream decides each connection exactly as a
// standalone listener does up to the decision, with the same code (a
// gate, its bounds included): the target dialled at accept, the hello
// mirrored to it but its last byte, the seal opened with the listener's
// key, the short id found in the merged table, its space served (the
// supervisor's callback), the time within the listener's window and not
// before the router's start, the hello admitted once in its space's
// cache. It calls waiting once the mirror is up: from then on the
// connection only waits for its dialer, under the listener's bounds,
// and the supervisor's bound on routing work lets go of it. What fails
// is spliced to the target there, and the verdict says why (unknown, a
// space not served, stale, replayed), the space included where the hello
// authenticated. The supervisor's routing deadline (10 s) passing before
// the hello was whole ends the routing, not the connection: it stays
// spliced to the target, whose own timeouts end it, as a standalone
// listener's would. The listener's Camouflage, where the supervisor
// sends what it turns away before routing, is the same splice to the
// target, under the same splice bound. What authenticates is handed over
// with the target connection, which has all of the hello but its last
// byte, and anything the target sent before the mirror stopped (the
// supervisor passes both descriptors to the space's worker).
//
// The worker's Handoff first puts the records from the handoff settings
// into its own process's store, where REALITY's server reads them: the
// worker's sandbox has no CA bundle, so REALITY's detection there could
// never verify the target, and a guest space's worker can't reach the
// node owner's target at all. Then each connection is served as a
// standalone listener serves one that authenticated: the seal opened
// again and the short id looked up in the worker's own table (not the
// replay cache or the start rule: the router admitted the hello once),
// and REALITY's handshake run on the handed-over target connection (it
// never dials). A hello the worker's table doesn't list (its map changed
// in between) is spliced to the target, the held-back byte sent then.
// Every worker given the listener's handoff settings holds its private
// key, which REALITY's server needs (RESIDUAL-RISKS.md RR64).
package reality
