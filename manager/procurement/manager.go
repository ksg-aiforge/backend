package procurement

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

type Settings struct {
	Connector         source.Connector
	Overlap           time.Duration
	RefreshInterval   time.Duration
	ReconcileInterval time.Duration
}

type ObjectStorage interface {
	Store(context.Context, []byte, string) (entities.ProcurementObject, error)
}

type Manager struct {
	store       storage.Procurement
	objects     ObjectStorage
	sources     map[string]Settings
	metrics     *Metrics
	pdfRenderer AttachmentPDFRenderer

	sourceIDs      []string
	cardSlot       atomic.Uint64
	attachmentSlot atomic.Uint64
}

func New(store storage.Procurement, objects ObjectStorage, sources map[string]Settings) *Manager {
	return &Manager{store: store, objects: objects, sources: sources, sourceIDs: slices.Sorted(maps.Keys(sources))}
}

func (m *Manager) ScheduleDue(ctx context.Context, id string) error {
	if err := m.store.EnqueueDueProcurementCards(ctx, id, time.Now().UTC()); err != nil {
		return fmt.Errorf("scheduling %s procurement cards: %w", id, err)
	}

	return nil
}

func (m *Manager) ProcessNext(ctx context.Context, stage entities.ProcurementStage) (bool, error) {
	slot := &m.cardSlot
	switch stage {
	case entities.ProcurementStageCard:
	case entities.ProcurementStageAttachment:
		slot = &m.attachmentSlot
	case entities.ProcurementStageAttachmentPDF:
		return m.processNextAttachmentPDF(ctx)
	case entities.ProcurementStageQualification:
		return false, errors.New("qualification work has a separate manager")
	default:
		return false, fmt.Errorf("unknown procurement stage %q", stage)
	}
	if len(m.sourceIDs) == 0 {
		return false, nil
	}
	preferred := m.sourceIDs[(slot.Add(1)-1)%uint64(len(m.sourceIDs))]
	claims, err := m.store.ClaimProcurementWork(ctx, stage, 1, m.sourceIDs, preferred)
	if err != nil || len(claims) == 0 {
		return false, err
	}
	claim := claims[0]
	settings, ok := m.sources[claim.Key.Source]
	if !ok {
		return true, m.fail(ctx, claim, errors.New("source is disabled"), nil)
	}

	started := time.Now()
	switch stage {
	case entities.ProcurementStageCard:
		err = m.processCard(ctx, claim, settings)
	case entities.ProcurementStageAttachment:
		err = m.processAttachment(ctx, claim, settings.Connector)
	case entities.ProcurementStageQualification, entities.ProcurementStageAttachmentPDF:
		err = errors.New("qualification work has a separate manager")
	}
	if errors.Is(err, storage.ErrStaleLease) {
		return true, nil
	}
	m.observeWork(claim, started, err)
	if err != nil {
		return true, fmt.Errorf("processing %s for %s/%s: %w", stage, claim.Key.Source, claim.Key.ExternalID, err)
	}

	return true, nil
}

func (m *Manager) storeRaw(ctx context.Context, raws []source.RawResponse) ([]entities.ProcurementObject, error) {
	var objects []entities.ProcurementObject
	for _, raw := range raws {
		if len(raw.Data) == 0 {
			continue
		}

		object, err := m.saveObject(ctx, raw.Data, raw.MediaType)
		if err != nil {
			return nil, err
		}
		objects = append(objects, object)
	}

	return objects, nil
}

func (m *Manager) saveObject(ctx context.Context, data []byte, mediaType string) (entities.ProcurementObject, error) {
	uploadCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	object, err := m.objects.Store(uploadCtx, data, mediaType)
	if err != nil {
		return entities.ProcurementObject{}, fmt.Errorf("putting source data in object storage: %w", err)
	}

	return object, nil
}
