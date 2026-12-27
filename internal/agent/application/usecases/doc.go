// Package usecases is what a node is asked for: to connect, to disconnect, to quit, to
// follow a choice, to take a map and, while it is in no space yet, to join one.
//
// A member's request takes a turn on the goroutine that runs the node ([ports.Turns]), so
// a choice is checked, stored and followed as one step. Its caller hears the outcome once
// the kill switch and the status have followed too. A request that didn't get its turn
// changed nothing, but that a Quit keeps the kill switch off.
//
// The kill switch is told of every move before the status shows it.
package usecases
