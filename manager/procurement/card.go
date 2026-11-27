package procurement

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

func (m *Manager) processCard(
	ctx context.Context,
	claim entities.ProcurementClaim,
	settings Settings,
) error {

	result, sourceErr := settings.Connector.Card(ctx, source.CardQuery{
		Key: claim.Key, URL: claim.URL, CardURL: claim.CardURL, Summary: claim.Summary,
	})
	raw, err := m.storeRaw(ctx, result.Raw)
	if err != nil {
		return m.fail(ctx, claim, err, nil)
	}
	if sourceErr != nil {
		return m.fail(ctx, claim, sourceErr, raw)
	}
	if result.Record.Key != claim.Key ||
		(result.Partial && (claim.Key.Source != sourceClickmarket || strings.TrimSpace(result.Record.Title) == "")) {

		return m.fail(ctx, claim, errors.New("incomplete procurement card"), raw)
	}

	card := result.Record
	card.Partial = result.Partial
	card.AttachmentsComplete = card.AttachmentsComplete && !card.Partial
	card.Raw = raw
	now := time.Now().UTC()
	if claim.CurrentStatus == entities.ProcurementStatusAwaitingOpen &&
		(card.Status == entities.ProcurementStatusUnknown ||
			card.Status == entities.ProcurementStatusOpen && card.SubmissionClosed(now)) {

		card.Status = entities.ProcurementStatusAwaitingOpen
	}
	setRefresh(&card, settings, now)

	if err = m.store.SaveProcurementCard(ctx, claim, card); err != nil {
		return fmt.Errorf("saving procurement card: %w", err)
	}

	return nil
}

func setRefresh(card *entities.ProcurementCard, settings Settings, now time.Time) {
	card.Status = card.StatusForImport(now)
	if card.Status == entities.ProcurementStatusClosed {
		return
	}
	if card.Deadline != nil {
		if !card.Deadline.After(now) {
			if card.Status == entities.ProcurementStatusAwaitingOpen {
				card.RefreshAt = nil
			} else {
				card.Status = entities.ProcurementStatusUnconfirmed
			}
			return
		}

		card.RefreshAt = card.Deadline
	}
	if card.Partial || !settings.Connector.Capabilities().UpdatesKnownRecords ||
		card.Status == entities.ProcurementStatusUnknown || card.Status == entities.ProcurementStatusAwaitingOpen ||
		len(card.Files) > 0 {

		recheck := now.Add(settings.RefreshInterval)
		if card.RefreshAt == nil || card.RefreshAt.After(recheck) {
			card.RefreshAt = &recheck
		}
	}
}

func (m *Manager) fail(
	ctx context.Context,
	claim entities.ProcurementClaim,
	cause error,
	raw []entities.ProcurementObject,
) error {

	retry := time.Now().UTC().Add(time.Minute * time.Duration(1<<min(claim.Attempt-1, 6)))
	failure := entities.ProcurementWorkFailure{
		Reason:  "source_or_storage_error",
		RetryAt: &retry,
		Raw:     raw,
	}

	var httpErr *source.HTTPError
	switch {
	case errors.As(cause, &httpErr):
		failure.Reason = fmt.Sprintf("http_%d", httpErr.Status)
		switch httpErr.Status {
		case http.StatusTooManyRequests:
			deferUntil := time.Now().UTC().Add(httpErr.RetryAfter)
			if deferUntil.After(retry) {
				failure.RetryAt = &deferUntil
			}
		case http.StatusForbidden, http.StatusNotFound, http.StatusGone:
			if claim.Attempt >= 2 {
				failure.RetryAt = nil
			} else if claim.Stage == entities.ProcurementStageAttachment {
				failure.RefreshCard = true
			}
		}
	case errors.Is(cause, storage.ErrAttachmentNotModifiedWithoutVersion):
		failure.Reason = "attachment_304_without_version"
	case errors.Is(cause, source.ErrInvalidAttachmentContent):
		failure.Reason = "attachment_invalid_content"
		failure.RetryAt = nil
	case errors.Is(cause, source.ErrAttachmentURLUnavailable):
		failure.Reason = "attachment_url_unavailable"
		failure.RetryAt = nil
	case errors.Is(cause, source.ErrBodyTooLarge):
		failure.Reason = "size_limit"
		failure.RetryAt = nil
	}

	if err := m.store.FailProcurementWork(ctx, claim, failure); err != nil {
		return fmt.Errorf("recording %s failure: %w", claim.Stage, err)
	}

	return cause
}
