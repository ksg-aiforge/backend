package procurement

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

func TestAttachmentPDFRetryPreservesOriginal(t *testing.T) {
	original := entities.ProcurementObject{Key: "sha256/original", SHA256: "original"}
	preview := entities.ProcurementObject{Key: "sha256/preview", SHA256: "preview"}
	repo := &attachmentPDFWorkStore{original: original}
	m := New(repo, nil, nil)
	var rendered []entities.ProcurementObject
	m.SetAttachmentPDFRenderer(renderAttachmentPDFFunc(func(
		_ context.Context, _ entities.ProcurementFile, object entities.ProcurementObject,
	) (entities.ProcurementObject, error) {

		rendered = append(rendered, object)
		return preview, nil
	}))

	worked, err := m.ProcessNext(t.Context(), entities.ProcurementStageAttachmentPDF)
	require.True(t, worked)
	require.ErrorContains(t, err, "publishing attachment PDF")
	require.Empty(t, repo.published)
	worked, err = m.ProcessNext(t.Context(), entities.ProcurementStageAttachmentPDF)
	require.True(t, worked)
	require.NoError(t, err)
	require.Equal(t, []entities.ProcurementObject{original, original}, rendered)
	require.Equal(t, []entities.ProcurementObject{preview}, repo.published)
}

type renderAttachmentPDFFunc func(
	context.Context, entities.ProcurementFile, entities.ProcurementObject,
) (entities.ProcurementObject, error)

func (f renderAttachmentPDFFunc) Render(
	ctx context.Context, file entities.ProcurementFile, object entities.ProcurementObject,
) (entities.ProcurementObject, error) {

	return f(ctx, file, object)
}

type attachmentPDFWorkStore struct {
	storage.Procurement

	original  entities.ProcurementObject
	attempts  int
	published []entities.ProcurementObject
}

func (s *attachmentPDFWorkStore) ClaimProcurementWork(
	_ context.Context, stage entities.ProcurementStage, _ int, _ []string, _ string,
) ([]entities.ProcurementClaim, error) {

	s.attempts++
	return []entities.ProcurementClaim{{
		Stage: stage, Attempt: s.attempts,
		AttachmentPDF: &entities.ProcurementAttachmentPDFInput{Original: s.original},
	}}, nil
}

func (s *attachmentPDFWorkStore) SaveProcurementAttachmentPDF(
	_ context.Context, _ entities.ProcurementClaim, preview entities.ProcurementObject,
) error {

	if s.attempts == 1 {
		return errors.New("storage unavailable")
	}
	s.published = append(s.published, preview)
	return nil
}
