// Package apisocket connects a program to the thinkpol VPN service that runs on the same
// computer, over its local API: gRPC on a Unix socket, or on Windows on a named pipe.
//
// Use it in a desktop app or a tool that shows or changes what the installed service does.
// It only finds the service and opens the connection. The methods are those of LocalService,
// whose Go client is this module's package proto/gen/thinkpol/localapi/v1. Nothing here
// reaches a service on another computer.
//
// Who may connect is for the service to say. By default that is root and the members of the
// group thinkpol; on Windows, programs run as administrator and that group. Everybody
// else gets an error from [Dial] that errors.Is finds to be fs.ErrPermission. Without a service
// there, or while it is stopped, Dial fails with the system's error for a missing file or a
// refused connection.
//
// Both functions may be called from several goroutines. The package keeps no state.
//
//archcheck:ports-only tpol-admin imports it too
package apisocket
