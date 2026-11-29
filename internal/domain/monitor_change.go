package domain

type MonitorChangeKind int

const (
	MonitorCreated MonitorChangeKind = iota
	MonitorUpdated
	MonitorDeleted
)
