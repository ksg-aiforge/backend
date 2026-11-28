package procurement

import (
	"context"
	"fmt"
	"slices"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

const tenderExportBatchSize = 500

// TenderExportRow contains only the fields rendered in the workbook.
type TenderExportRow struct {
	Score        *int
	Number       string
	Title        string
	Vendors      []string
	Customer     string
	Source       string
	Deadline     time.Time
	NMC          TenderNMC
	OfferRub     *float64
	Status       string
	ProductState entities.TenderProductState
}

func (m *TenderReadManager) ExportRows(
	ctx context.Context, now time.Time, query TenderReadQuery,
) ([]TenderExportRow, error) {

	now = now.UTC()
	request, requestErr := m.tenderListRequest(now, query)
	if requestErr != nil {
		return nil, requestErr
	}
	var rows []TenderExportRow
	txErr := m.store.RunInReadTx(ctx, func(txCtx context.Context) error {
		listSettings, matchingScope, settingsErr := m.store.ReadTenderListSettings(txCtx)
		if settingsErr != nil {
			return fmt.Errorf("reading tender list settings: %w", settingsErr)
		}
		request.QualificationVersion, request.MatchingScope = listSettings.QualificationVersion, matchingScope
		page, keyErr := m.store.ReadTenderExportPage(txCtx, request)
		if keyErr != nil {
			return keyErr
		}
		attempt := make([]TenderExportRow, 0, len(page.Keys))
		for batch := range slices.Chunk(page.Keys, tenderExportBatchSize) {
			procedures, err := m.readTenderListProcedures(txCtx, now, batch, listSettings)
			if err != nil {
				return err
			}
			batchPage := page
			batchPage.Keys = batch
			items, err := m.materializeTenderList(
				txCtx, now, batchPage, procedures, listSettings.QualificationVersion,
			)
			if err != nil {
				return err
			}
			for i, item := range items {
				item.ProductState = page.ProductStates[batch[i].ProcurementKey]
				attempt = append(attempt, tenderExportRow(item))
			}
		}
		rows = attempt
		return txCtx.Err()
	})
	if txErr != nil {
		return nil, txErr
	}
	return rows, nil
}

func tenderExportRow(item TenderSummary) TenderExportRow {
	listing := item.Listings[0]
	return TenderExportRow{
		Score:        item.Score,
		Number:       listing.Number,
		Title:        item.Title,
		Vendors:      item.Vendors,
		Customer:     item.Customer.Name,
		Source:       listing.Source,
		Deadline:     item.DeadlineAt,
		NMC:          item.NMC,
		OfferRub:     item.OfferRub,
		Status:       item.Status,
		ProductState: item.ProductState,
	}
}
