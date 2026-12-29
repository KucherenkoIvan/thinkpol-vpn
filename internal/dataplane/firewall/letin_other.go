//go:build !windows

package firewall

// LetIn is nil where thinkpol leaves the machine's own firewall to its owner.
var LetIn func(*MayEnter) error
