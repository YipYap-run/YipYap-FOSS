package checker

import (
	"testing"
	"time"
)

func TestCheckTimeoutCaps(t *testing.T) {
	cases := []struct {
		seconds int
		want    time.Duration
	}{
		{0, 10 * time.Second},
		{5, 5 * time.Second},
		{30, 30 * time.Second},
		{31, 30 * time.Second},
		{3600, 30 * time.Second},
	}
	for _, tc := range cases {
		if got := CheckTimeout(tc.seconds); got != tc.want {
			t.Errorf("CheckTimeout(%d) = %s, want %s", tc.seconds, got, tc.want)
		}
	}
}
