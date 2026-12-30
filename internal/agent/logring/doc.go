// Package logring keeps an agent's logs in memory only, so that no disk has them: a bounded
// ring of lines, oldest dropped first, gone when the process exits.
//
// A [Ring] is an io.Writer that splits what it gets into lines, so a slog
// handler or a child process's output can write to it directly; a line
// longer than [MaxLine] is cut there and goes on in the next one, so a
// writer without newlines can't grow the ring past its size. A reader
// following the log ([Ring.Since]) gets every line once and is told how
// many were dropped before it read them.
//
// The node agent writes its log here (agent.NewLogs), and
// the local API serves it whole to root only (TailLogs). Nothing of it is written
// to disk but by a person who saves a report.
//
//archcheck:ports-only a log in memory, with no rule of the agent's
package logring
