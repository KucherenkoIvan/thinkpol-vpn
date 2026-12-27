// Package winhost is what the Windows files of several packages need: errors
// that name the call and Windows' number, the system's own tools by their full
// path, whether this process may use them, and the ProgramData folder as Windows knows it rather than as the
// environment says. It is empty on every other OS.
package winhost
