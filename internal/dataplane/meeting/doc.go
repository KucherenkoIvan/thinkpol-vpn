// Package meeting is p2p's courier for when no server of the space can be reached:
// two nodes leave notes for each other at public boards.
//
// # The notes
//
// A node that asks leaves a request at up to three boards at a time, others when
// one fails or nobody answers, and awaits the answer there ([Meeting.Ask]). A node that
// listens has connections to three boards ([Meeting.Listen]); it makes one answer, and
// leaves it at all three. So they meet if the one that asks reaches one of the three the
// other is at.
//
// Both ends have what they need from the map: their WireGuard keys. From the static
// X25519 of the two, HKDF makes, for each direction, a key that seals requests
// (XChaCha20-Poly1305) and one that names them: a request's name is an HMAC of the day,
// UTC. A listening node takes yesterday's and tomorrow's name too, within
// transport.MaxClockSkew of midnight. The answer's name and key are made from the
// request's one-time secret as well, so an answer fits one request.
//
// All notes are as long. Inside is what kind of note it is, its time, the attempt's
// secret and addresses.
//
// # What a board, or who reads all its notes, can do
//
//   - It sees that these are thinkpol's notes: their kind and length say so.
//   - It learns which addresses left and read notes, when, and that two of them belong
//     together. One node's notes to one other have the same name for a day. A node
//     that listens asks for the names of all its peers, and around midnight for those of
//     two days, on one connection. That ties the names to it, also from day to day, and
//     so does its address. With one peer both days' names are that peer's; with several
//     it stays open which is whose.
//   - It can't read a note or make one up. One that doesn't open is ignored, and so is
//     a request older than transport.MaxClockSkew, from before the process started, or
//     no newer than the last one taken from the same node. So a note given twice opens
//     nothing. One that comes late, or just after a restart as RR34 has it, is answered
//     only while the node that wrote it has no link here (package agent), and then costs
//     an attempt.
//   - It can lose notes, or bury them under others with the same name: the nodes
//     then find each other later or not at all.
//   - Who has recorded notes and later gets one of the two WireGuard keys can read them:
//     addresses of the past, and secrets nobody uses any more.
package meeting
