package checker

import "time"

const (
	DefaultCheckTimeout = 10 * time.Second
	MaxCheckTimeout     = 30 * time.Second

	maxResponseBodyBytes = 65536
)

func CheckTimeout(seconds int) time.Duration {
	if seconds <= 0 {
		return DefaultCheckTimeout
	}
	return min(time.Duration(seconds)*time.Second, MaxCheckTimeout)
}
