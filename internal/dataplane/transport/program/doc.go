// Package program is the transport whose links another program carries: a transport
// plugin. The contract is proto/thinkpol/plugin/v1/plugin.proto, and
// docs/writing-a-transport.md the guide for whoever writes one.
//
// [Program] runs the program: go-plugin's handshake on its standard output says which
// Unix socket it serves, and the program ends when its standard input does, which the
// kernel closes with thinkpol however thinkpol ends. A program that exits, or leaves a
// Describe unanswered, is started again, each pause twice the last one.
//
// [Transport] is the adapter core dials and listens with, over a connection of its own
// to the program. Core never trusts what comes over it: messages, queues and numbers are
// bounded here, a listener's table of who is let in is kept here too, and what a link
// carries is WireGuard's, which the program can lose or delay but not read or forge.
package program
