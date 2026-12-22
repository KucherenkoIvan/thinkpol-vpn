//go:build !darwin && (!linux || android)

package firewall

// KillSwitchPlace: no kill switch on this OS yet.
const KillSwitchPlace = "none on this OS"
