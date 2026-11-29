package store

import (
	"encoding/base64"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

const cursorSeparator = "\x00"

const UnknownMonitorStatus domain.CheckStatus = "unknown"

var ErrInvalidCursor = errors.New("invalid cursor")

type MonitorCursor struct {
	Name string
	ID   string
}

func EncodeMonitorCursor(name, id string) string {
	return encodeCursor(name, id)
}

func DecodeMonitorCursor(cursor string) (MonitorCursor, error) {
	name, id, err := decodeCursor(cursor)
	if err != nil {
		return MonitorCursor{}, err
	}
	return MonitorCursor{Name: name, ID: id}, nil
}

func encodeCursor(key, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(key + cursorSeparator + id))
}

func decodeCursor(cursor string) (key, id string, err error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", "", ErrInvalidCursor
	}
	text := string(raw)
	if !utf8.ValidString(text) {
		return "", "", ErrInvalidCursor
	}
	key, id, found := strings.Cut(text, cursorSeparator)
	if !found || id == "" || strings.Contains(id, cursorSeparator) {
		return "", "", ErrInvalidCursor
	}
	return key, id, nil
}
