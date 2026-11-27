package procurement

import (
	"context"
	"errors"
	"fmt"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

const maxAttachmentBytes = 64 << 20

func (m *Manager) processAttachment(
	ctx context.Context, claim entities.ProcurementClaim, connector source.Connector,
) error {

	result, err := connector.Attachment(ctx, source.AttachmentRequest{
		File: claim.File, ETag: claim.ETag, LastModified: claim.LastModified,
	})
	if err != nil {
		return m.fail(ctx, claim, err, nil)
	}

	attachment := entities.ProcurementAttachment{ETag: result.ETag, LastModified: result.LastModified}
	if !result.NotModified {
		object, loadErr := m.readAttachment(ctx, result)
		if loadErr != nil {
			return m.fail(ctx, claim, loadErr, nil)
		}
		object.DownloadName = entities.ResolveProcurementDownloadName(
			claim.File.Name,
			result.ContentDisposition,
			result.MediaType,
			"",
		)
		attachment.Object = &object
	}

	if err = m.store.SaveProcurementAttachment(ctx, claim, attachment); err != nil {
		if errors.Is(err, storage.ErrAttachmentNotModifiedWithoutVersion) {
			return m.fail(ctx, claim, err, nil)
		}
		return fmt.Errorf("saving procurement attachment: %w", err)
	}

	return nil
}

func (m *Manager) readAttachment(
	ctx context.Context, result source.AttachmentResult,
) (entities.ProcurementObject, error) {

	if result.Body == nil {
		return entities.ProcurementObject{}, errors.New("attachment response has no body")
	}
	defer func() { _ = result.Body.Close() }()

	data, err := source.ReadBody(result.Body, maxAttachmentBytes)
	if err != nil {
		return entities.ProcurementObject{}, err
	}

	return m.saveObject(ctx, data, result.MediaType)
}
