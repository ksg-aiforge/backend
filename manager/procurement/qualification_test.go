package procurement

import (
	"context"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
)

type qualificationDocumentExtractor func(context.Context, entities.QualificationDocument) (qualification.DocumentText, error)

func (f qualificationDocumentExtractor) Extract(
	ctx context.Context, doc entities.QualificationDocument,
) (qualification.DocumentText, error) {

	return f(ctx, doc)
}

func TestQualificationReadsDocumentsBeforeAdmitting(t *testing.T) {
	price := "900000"
	smbOnly := false
	doc := entities.QualificationDocument{
		File:   entities.ProcurementFile{Name: "notice.docx"},
		State:  "ready",
		Object: &entities.ProcurementObject{SHA256: "test"},
	}
	input := entities.QualificationInput{
		CardVersion: "v1",
		Card: entities.ProcurementCard{
			ProcurementSummary: entities.ProcurementSummary{
				Title:  "Поставка программного обеспечения для резервного копирования",
				Status: entities.ProcurementStatusOpen, InitialPrice: &price,
			},
			Currency: "RUB", SmallFirms: &smbOnly,
			Properties: map[string]string{"Состав заявки": "Только коммерческое предложение"},
		},
		Documents: []entities.QualificationDocument{doc},
	}
	for _, tc := range []struct {
		name, text string
		limited    bool
		want       entities.QualificationState
	}{
		{"consistent attachment", "НМЦ: 900 000 руб.", false, entities.QualificationAdmitted},
		{"conflict in attachment", "НМЦ: 1 200 000 руб.", false, entities.QualificationReview},
		{"incomplete attachment", "", true, entities.QualificationReview},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			extractor := qualificationDocumentExtractor(func(
				_ context.Context, file entities.QualificationDocument,
			) (qualification.DocumentText, error) {

				calls++
				return qualification.DocumentText{File: file, Text: tc.text, Limited: tc.limited}, nil
			})
			log := slog.New(slog.DiscardHandler)
			manager := NewQualificationManager(nil, extractor, nil, "test", log)
			result, retry := manager.qualifyUnit(t.Context(), input, make(map[string]qualification.DocumentText))
			require.Equal(t, 1, calls)
			require.False(t, retry)
			require.Equal(t, tc.want, result.State)
		})
	}
}
