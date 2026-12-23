// Package lab runs thinkpol nodes as sets of Linux namespaces inside one
// Docker container, on networks that delay, lose and limit, and lets Go
// tests drive them: run a command in a node, wait for a condition, capture
// packets where a censor would sit. See lab/README.md.
//
// The helpers build without tags, so lint and unit tests cover them; the
// tests that need the lab carry the lab build tag and run through make
// lab-test.
package lab
