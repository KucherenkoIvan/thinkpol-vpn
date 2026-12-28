// Package linksettings is what the map says about a udp, reality or p2p
// link, for both who writes it (a map builder) and who reads it (the
// transports): the sizes of its secrets, the checks of its settings, and the MTU
// it leaves the overlay. It imports neither the map nor the data plane.
//
//archcheck:ports-only tpol-admin imports it too
//archcheck:domain-may-import a transport's name is how the map tells a p2p link from another
package linksettings
