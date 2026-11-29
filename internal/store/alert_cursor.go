package store

import "time"

type AlertCursor struct {
	StartedAt time.Time
	ID        string
}

func EncodeAlertCursor(startedAt time.Time, id string) string {
	return encodeCursor(startedAt.UTC().Format(time.RFC3339Nano), id)
}

func DecodeAlertCursor(cursor string) (AlertCursor, error) {
	started, id, err := decodeCursor(cursor)
	if err != nil {
		return AlertCursor{}, err
	}
	at, err := time.Parse(time.RFC3339Nano, started)
	if err != nil {
		return AlertCursor{}, ErrInvalidCursor
	}
	return AlertCursor{StartedAt: at, ID: id}, nil
}
