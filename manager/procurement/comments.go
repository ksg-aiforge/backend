package procurement

import (
	"context"
	"fmt"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func (m *TenderReadManager) ListComments(
	ctx context.Context, now time.Time, id string,
) ([]TenderFeedEntry, bool, error) {

	key, lot, err := tenderID(id)
	if err != nil {
		//nolint:nilerr // Malformed public identifiers are treated as missing resources.
		return nil, false, nil
	}
	now = now.UTC()
	var comments []entities.TenderComment
	var found bool
	err = m.store.RunInReadTx(ctx, func(txCtx context.Context) error {
		procedure, exists, readErr := m.store.ReadTenderProcedure(txCtx, key, m.settings, now)
		found = false
		if readErr != nil || !exists {
			return readErr
		}
		_, found = tenderSummaryForLot(procedure, m.settings.QualificationVersion, lot, now)
		if !found {
			return nil
		}
		comments, readErr = m.store.ListTenderComments(txCtx, entities.TenderListPageKey{ProcurementKey: key, Lot: lot})
		return readErr
	})
	if err != nil {
		return nil, false, fmt.Errorf("listing tender comments: %w", err)
	}
	if !found {
		return nil, false, nil
	}
	entries := make([]TenderFeedEntry, len(comments))
	for i, comment := range comments {
		entries[i] = TenderFeedEntry{
			ID: comment.ID, Kind: "comment", AuthorName: comment.AuthorName,
			CreatedAt: comment.CreatedAt, Text: comment.Text,
		}
	}
	return entries, true, nil
}

func (m *TenderReadManager) AddComment(
	ctx context.Context, now time.Time, id, text, author string,
) (TenderDetail, bool, error) {

	key, lot, err := tenderID(id)
	if err != nil {
		//nolint:nilerr // Malformed public identifiers are treated as missing resources.
		return TenderDetail{}, false, nil
	}
	var detail TenderDetail
	var found bool
	err = m.store.RunInTx(ctx, func(txCtx context.Context) error {
		var readErr error
		detail, found, readErr = m.Get(txCtx, now, id)
		if readErr != nil || !found {
			return readErr
		}
		if insertErr := m.store.InsertTenderComment(
			txCtx, entities.TenderListPageKey{ProcurementKey: key, Lot: lot}, text, author,
		); insertErr != nil {
			return insertErr
		}
		detail.CommentsCount++
		return nil
	})
	if err != nil {
		return TenderDetail{}, false, fmt.Errorf("adding tender comment: %w", err)
	}
	return detail, found, nil
}
