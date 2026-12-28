// Package redact keeps public addresses out of the logs, which may leave the device.
package redact

import "regexp"

// addrPattern errs on matching too much (a clock reading), never too little.
var addrPattern = regexp.MustCompile(`\[[0-9A-Za-z:.%_-]+\](:\d+)?|` +
	`(?i)::ffff:\d{1,3}(?:\.\d{1,3}){3}(?:%[0-9A-Za-z_-]+)?|` +
	`\b\d{1,3}(?:\.\d{1,3}){3}(:\d+)?\b|` +
	`[0-9A-Fa-f]{0,4}(?::[0-9A-Fa-f]{0,4}){2,7}(?:%[0-9A-Za-z_-]+)?`)

// Error is what err says without the addresses, which a *net.OpError quotes of both ends.
func Error(err error) string {
	if err == nil {
		return ""
	}
	return addrPattern.ReplaceAllString(err.Error(), "<addr>")
}
