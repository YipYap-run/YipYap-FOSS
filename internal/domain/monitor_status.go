package domain

import (
	"strconv"
	"time"
)

func CheckID(monitorID string, checkedAt time.Time) string {
	return monitorID + ":" + strconv.FormatInt(checkedAt.UnixNano(), 10)
}

type MonitorStatus struct {
	MonitorID     string      `json:"monitor_id"`
	OrgID         string      `json:"org_id"`
	Status        CheckStatus `json:"status"`
	LatencyMS     int         `json:"latency_ms"`
	StatusCode    int         `json:"status_code"`
	Error         string      `json:"error,omitempty"`
	LastCheckedAt time.Time   `json:"last_checked_at"`
	StatusSince   time.Time   `json:"status_since"`
	Recent        string      `json:"recent"`
	LastPingAt    *time.Time  `json:"last_ping_at,omitempty"`
	UpdatedAt     time.Time   `json:"updated_at"`
}
