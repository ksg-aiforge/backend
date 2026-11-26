package catalog

import (
	"context"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

type ObjectStorage interface {
	Store(ctx context.Context, data []byte, mediaType string) (entities.ProcurementObject, error)
}

type Manager struct {
	store   storage.Catalog
	objects ObjectStorage
}

func New(store storage.Catalog, objects ObjectStorage) *Manager {
	return &Manager{store: store, objects: objects}
}
