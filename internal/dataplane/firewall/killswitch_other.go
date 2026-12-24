//go:build !darwin && !windows && (!linux || android)

package firewall

// KillSwitchPlace: no kill switch on this OS yet.
const KillSwitchPlace = "none on this OS"
