// Package telemetry is what a node with ingress, relay or egress on tells the admin app: how
// its links are and what is wrong with it (PRD S3, S4; docs/design/security.md "Node safety").
//
// A [Record] is the whole of it at one moment, so the newest says how things are and the
// ones before it what happened. Each is sealed as it is made, to the key that the map gives
// the node ([netmap.Section].TelemetryKey): neither the node nor whoever passes a record on
// can open it again. How records travel is package blobs's ("A server's news").
//
// A record says which node made it, and [Open] takes it only from that one, so a node can't
// speak for another, not even with a record it got from it. Anybody who has the key's public
// half can make one up, a node about its own links included: what a record says of a link is
// one end's word.
//
//archcheck:ports-only tpol-admin imports it too
//archcheck:domain-may-import what a node says of its links is in words of the map
package telemetry
