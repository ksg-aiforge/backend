package procurement

import (
	"context"
	"errors"
	"fmt"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/attachmentpdf"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

type AttachmentPDFRenderer interface {
	Render(context.Context, entities.ProcurementFile, entities.ProcurementObject) (entities.ProcurementObject, error)
}

func (m *Manager) SetAttachmentPDFRenderer(renderer AttachmentPDFRenderer) {
	m.pdfRenderer = renderer
}

func (m *Manager) ScheduleAttachmentPDFs(ctx context.Context) error {
	_, err := m.store.EnqueueMissingProcurementAttachmentPDFs(ctx, 100)
	return err
}

func (m *Manager) processNextAttachmentPDF(ctx context.Context) (bool, error) {
	if m.pdfRenderer == nil {
		return false, nil
	}
	claims, err := m.store.ClaimProcurementWork(ctx, entities.ProcurementStageAttachmentPDF, 1, nil, "")
	if err != nil || len(claims) == 0 {
		return false, err
	}
	claim := claims[0]
	started := time.Now()
	err = m.processAttachmentPDF(ctx, claim)
	if errors.Is(err, storage.ErrStaleLease) {
		return true, nil
	}
	m.observeWork(claim, started, err)
	return true, err
}

func (m *Manager) processAttachmentPDF(ctx context.Context, claim entities.ProcurementClaim) error {
	if claim.AttachmentPDF == nil {
		return errors.New("claimed attachment PDF has no original")
	}
	preview, err := m.pdfRenderer.Render(ctx, claim.File, claim.AttachmentPDF.Original)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		if err = m.store.SaveProcurementAttachmentPDF(ctx, claim, preview); err != nil {
			return fmt.Errorf("publishing attachment PDF: %w", err)
		}
		m.observeAttachmentPDFResult("ready", "")
		return nil
	}
	var failure *attachmentpdf.RenderError
	if !errors.As(err, &failure) {
		failure = &attachmentpdf.RenderError{Reason: "processing_pdf"}
	}
	record := entities.ProcurementWorkFailure{Reason: failure.Reason}
	if !failure.Terminal {
		backoff := time.Minute * time.Duration(1<<min(max(0, claim.Attempt-1), 6))
		retry := time.Now().UTC().Add(max(backoff, failure.RetryAfter))
		record.RetryAt = &retry
	}
	if storeErr := m.store.FailProcurementWork(ctx, claim, record); storeErr != nil {
		return fmt.Errorf("recording attachment PDF failure: %w", storeErr)
	}
	if failure.Terminal {
		m.observeAttachmentPDFResult("unavailable", failure.Reason)
	}
	return failure
}
