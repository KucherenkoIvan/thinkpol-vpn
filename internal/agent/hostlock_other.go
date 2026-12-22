//go:build !linux && !darwin

package agent

// HostLock takes nothing: there is no data plane on this OS yet.
func HostLock() (func(), error) { return func() {}, nil }
