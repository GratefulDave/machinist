package protocol

import "time"

// NoLimit is the length of a time limit that is set to none. It is a real,
// very long duration and not zero, which means the default. Every runner
// version compares it as a duration, so an older one also never reaches it.
const NoLimit = 100 * 365 * 24 * time.Hour

// NoLimitName is how configuration files and messages write NoLimit.
const NoLimitName = "none"

// LimitText is a time limit for a person to read.
func LimitText(limit time.Duration) string {
	if limit >= NoLimit {
		return NoLimitName
	}
	return limit.String()
}
