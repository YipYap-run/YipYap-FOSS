package handlers

import (
	"context"
	"fmt"
	"slices"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

type MetaExtension struct {
	Name   string
	Fields func(ctx context.Context, org *domain.Org) map[string]any
}

func (x *Extensions) RegisterMeta(ext MetaExtension) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, existing := range x.meta {
		if existing.Name == ext.Name {
			return fmt.Errorf("%w: meta extension %q", ErrExtensionRegistered, ext.Name)
		}
	}
	x.meta = append(x.meta, ext)
	return nil
}

func (x *Extensions) metaExtensions() []MetaExtension {
	if x == nil {
		return nil
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	return slices.Clone(x.meta)
}

func (x *Extensions) addMetaFields(ctx context.Context, org *domain.Org, resp map[string]any) {
	for _, ext := range x.metaExtensions() {
		if ext.Fields == nil {
			continue
		}
		for k, v := range ext.Fields(ctx, org) {
			if _, taken := resp[k]; !taken {
				resp[k] = v
			}
		}
	}
}
