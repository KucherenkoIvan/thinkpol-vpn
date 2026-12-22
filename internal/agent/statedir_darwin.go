package agent

// DefaultStateDir names the real directory: the trusted walk refuses symlinks, and
// /var is one (to private/var).
const DefaultStateDir = "/private/var/lib/thinkpol"
