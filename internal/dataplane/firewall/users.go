package firewall

import "time"

// UsersPassFor is how long PassUsers holds unless it is called again.
const UsersPassFor = 30 * time.Second
