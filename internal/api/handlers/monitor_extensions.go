package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

type MonitorExtension struct {
	Name   string
	Decode func(ctx context.Context, orgID string, raw json.RawMessage) (any, error)
	Apply  func(ctx context.Context, m *domain.Monitor, org *domain.Org, v any) error
	Encode func(ctx context.Context, m *domain.Monitor) map[string]any

	Prepare      func(ctx context.Context, m *domain.Monitor, org *domain.Org, v any) (any, error)
	EncodeBatch  func(ctx context.Context, ms []*domain.Monitor) []map[string]any
	BatchContext func(ctx context.Context) context.Context
}

var ErrInvalidMonitorExtension = errors.New("invalid monitor field")

func writeMonitorExtensionError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrInvalidMonitorExtension) {
		errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Error("monitor extension", "error", err)
	errorResponse(w, http.StatusInternalServerError, "failed to read monitor settings")
}

type Extensions struct {
	mu       sync.RWMutex
	monitors []MonitorExtension
	meta     []MetaExtension
}

var ErrExtensionRegistered = errors.New("extension already registered")

func NewExtensions() *Extensions {
	return &Extensions{}
}

func (x *Extensions) RegisterMonitor(ext MonitorExtension) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, existing := range x.monitors {
		if existing.Name == ext.Name {
			return fmt.Errorf("%w: monitor extension %q", ErrExtensionRegistered, ext.Name)
		}
	}
	x.monitors = append(x.monitors, ext)
	return nil
}

func (x *Extensions) monitorExtensions() []MonitorExtension {
	if x == nil {
		return nil
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	return slices.Clone(x.monitors)
}

type monitorExtensionValues map[string]any

func (x *Extensions) decode(ctx context.Context, orgID string, raw json.RawMessage) (monitorExtensionValues, error) {
	exts := x.monitorExtensions()
	if len(exts) == 0 {
		return nil, nil
	}
	values := monitorExtensionValues{}
	for _, ext := range exts {
		if ext.Decode == nil {
			continue
		}
		v, err := ext.Decode(ctx, orgID, raw)
		if err != nil {
			return nil, err
		}
		values[ext.Name] = v
	}
	return values, nil
}

func (x *Extensions) prepare(ctx context.Context, m *domain.Monitor, org *domain.Org, values monitorExtensionValues) (monitorExtensionValues, error) {
	exts := x.monitorExtensions()
	if len(exts) == 0 {
		return values, nil
	}
	prepared := monitorExtensionValues{}
	for _, ext := range exts {
		v := values[ext.Name]
		if ext.Prepare != nil {
			var err error
			if v, err = ext.Prepare(ctx, m, org, v); err != nil {
				return nil, err
			}
		}
		prepared[ext.Name] = v
	}
	return prepared, nil
}

type monitorExtensionOrgKey struct{}

func withMonitorExtensionOrg(ctx context.Context, org *domain.Org) context.Context {
	if org == nil {
		return ctx
	}
	return context.WithValue(ctx, monitorExtensionOrgKey{}, org)
}

func (x *Extensions) batchContext(ctx context.Context, org *domain.Org) context.Context {
	ctx = withMonitorExtensionOrg(ctx, org)
	for _, ext := range x.monitorExtensions() {
		if ext.BatchContext != nil {
			ctx = ext.BatchContext(ctx)
		}
	}
	return ctx
}

func (x *Extensions) apply(ctx context.Context, m *domain.Monitor, org *domain.Org, values monitorExtensionValues) error {
	for _, ext := range x.monitorExtensions() {
		if ext.Apply == nil {
			continue
		}
		if err := ext.Apply(ctx, m, org, values[ext.Name]); err != nil {
			return err
		}
	}
	return nil
}

func (x *Extensions) hasMonitorExtensions() bool {
	return len(x.monitorExtensions()) > 0
}

func MonitorExtensionOrg(ctx context.Context, s store.Store, orgID string) (*domain.Org, error) {
	if org, ok := ctx.Value(monitorExtensionOrgKey{}).(*domain.Org); ok && org.ID == orgID {
		return org, nil
	}
	return s.Orgs().GetByID(ctx, orgID)
}

func (x *Extensions) orgFor(ctx context.Context, s store.Store, orgID string) (*domain.Org, error) {
	if !x.hasMonitorExtensions() {
		return nil, nil
	}
	return s.Orgs().GetByID(ctx, orgID)
}

func (x *Extensions) encode(ctx context.Context, m *domain.Monitor) map[string]any {
	var fields map[string]any
	for _, ext := range x.monitorExtensions() {
		if ext.Encode == nil {
			continue
		}
		for k, v := range ext.Encode(ctx, m) {
			if fields == nil {
				fields = map[string]any{}
			}
			fields[k] = v
		}
	}
	return fields
}

func (x *Extensions) encodeBatch(ctx context.Context, ms []*domain.Monitor) []map[string]any {
	exts := x.monitorExtensions()
	if len(exts) == 0 {
		return nil
	}
	out := make([]map[string]any, len(ms))
	for _, ext := range exts {
		for i, fields := range batchFields(ctx, ext, ms) {
			if len(fields) == 0 {
				continue
			}
			if out[i] == nil {
				out[i] = map[string]any{}
			}
			for k, v := range fields {
				out[i][k] = v
			}
		}
	}
	return out
}

func batchFields(ctx context.Context, ext MonitorExtension, ms []*domain.Monitor) []map[string]any {
	if ext.EncodeBatch != nil {
		fields := ext.EncodeBatch(ctx, ms)
		if len(fields) == len(ms) {
			return fields
		}
		return nil
	}
	if ext.Encode == nil {
		return nil
	}
	fields := make([]map[string]any, len(ms))
	for i, m := range ms {
		fields[i] = ext.Encode(ctx, m)
	}
	return fields
}

func (x *Extensions) withFields(ctx context.Context, m *domain.Monitor, body any) any {
	return withExtensionFields(m, body, x.encode(ctx, m))
}

func withExtensionFields(m *domain.Monitor, body any, fields map[string]any) any {
	if len(fields) == 0 {
		return body
	}
	base, err := json.Marshal(body)
	if err != nil {
		slog.Warn("encode monitor extension fields", "monitor_id", m.ID, "error", err)
		return body
	}
	merged, err := appendJSONObjectFields(base, fields)
	if err != nil {
		slog.Warn("encode monitor extension fields", "monitor_id", m.ID, "error", err)
		return body
	}
	return merged
}

func appendJSONObjectFields(object []byte, fields map[string]any) (json.RawMessage, error) {
	object = bytes.TrimSpace(object)
	var buf bytes.Buffer
	buf.Write(object[:len(object)-1])
	needComma := !bytes.Equal(bytes.TrimSpace(object[:len(object)-1]), []byte("{"))
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		key, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(fields[k])
		if err != nil {
			return nil, err
		}
		if needComma {
			buf.WriteByte(',')
		}
		needComma = true
		buf.Write(key)
		buf.WriteByte(':')
		buf.Write(value)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}
