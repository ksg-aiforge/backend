package procurement

import (
	"context"
	"errors"
	"fmt"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

func (m *Manager) Poll(ctx context.Context, id string, mode entities.ProcurementPollMode) (bool, error) {
	settings, exists := m.sources[id]
	if !exists {
		return false, fmt.Errorf("unknown procurement source %q", id)
	}
	poll, err := m.beginPoll(ctx, id, mode, settings.ReconcileInterval)
	if errors.Is(err, storage.ErrPollActive) ||
		(err == nil && poll.Token == "" && mode == entities.ProcurementPollReconcile) {

		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("starting %s procurement poll: %w", id, err)
	}

	complete, err := m.readPages(ctx, settings, poll)
	outcome := entities.ProcurementPollResult{Complete: complete && err == nil}
	outcome.Interrupted = errors.Is(ctx.Err(), context.Canceled) && errors.Is(err, context.Canceled)
	if err != nil && !outcome.Interrupted {
		outcome.ErrorCode = pollErrorCode(err)
	}

	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	finishErr := m.store.FinishProcurementPoll(closeCtx, poll, outcome)
	err = errors.Join(err, finishErr)
	m.observePoll(poll, err)
	if err != nil {
		return true, fmt.Errorf("polling %s: %w", id, err)
	}

	return true, nil
}

func pollErrorCode(err error) string {
	var response *source.HTTPError
	switch {
	case errors.As(err, &response):
		return fmt.Sprintf("http_%d", response.Status)
	case errors.Is(err, source.ErrBodyTooLarge):
		return "size_limit"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "source_or_storage_error"
	}
}

func (m *Manager) beginPoll(
	ctx context.Context, id string, mode entities.ProcurementPollMode, reconcileInterval time.Duration,
) (entities.ProcurementPoll, error) {

	if mode != entities.ProcurementPollReconcile {
		return m.store.BeginProcurementPoll(ctx, id, mode)
	}

	var poll entities.ProcurementPoll
	err := m.store.RunInTx(ctx, func(ctx context.Context) error {
		poll = entities.ProcurementPoll{}
		due, err := m.store.ProcurementReconciliationDue(ctx, id, time.Now().UTC().Add(-reconcileInterval))
		if err != nil || !due {
			return err
		}
		poll, err = m.store.BeginProcurementPoll(ctx, id, mode)

		return err
	})

	return poll, err
}

func (m *Manager) readPages(
	ctx context.Context, settings Settings, poll entities.ProcurementPoll,
) (bool, error) {

	capabilities := settings.Connector.Capabilities()
	quick := capabilities.UnorderedPublication && poll.Mode == entities.ProcurementPollIncremental
	query := source.ListQuery{
		Mode:           poll.Mode,
		To:             poll.StartedAt,
		PublishedSince: publicationCutoff(time.Now()),
	}
	if poll.Mode == entities.ProcurementPollIncremental && poll.CompletedThrough != nil {
		query.From = poll.CompletedThrough.Add(-settings.Overlap)
	}
	if capabilities.StableCursor {
		query.Cursor = poll.Cursor
	}
	order := publicationOrder{
		newestFirst: capabilities.PublishedNewestFirst &&
			(!capabilities.UpdatesKnownRecords || poll.Mode != entities.ProcurementPollIncremental),
	}

	for pages := 1; ; pages++ {
		if err := m.store.RenewProcurementPoll(ctx, poll); err != nil {
			return false, err
		}
		page, pageErr := m.readPage(ctx, settings.Connector, poll, query, &order)
		if pageErr != nil || page.End {
			return page.End && pageErr == nil, pageErr
		}
		if quick && pages >= 3 {
			return false, nil
		}

		query.Cursor = page.NextCursor
	}
}

func (m *Manager) readPage(
	ctx context.Context,
	connector source.Connector,
	poll entities.ProcurementPoll,
	query source.ListQuery,
	order *publicationOrder,
) (source.ListPage, error) {

	page, pageErr := connector.List(ctx, query)
	if pageErr == nil && !page.End && (page.NextCursor == "" || page.NextCursor == query.Cursor) {
		pageErr = errors.New("source returned an invalid next cursor")
	}
	if pageErr == nil {
		now := time.Now()
		for i := range page.Observations {
			page.Observations[i].Status = page.Observations[i].StatusForImport(now)
		}
		cutoff := query.PublishedSince
		if query.From.After(cutoff) {
			cutoff = query.From
		}
		if order.reached(page.Observations, cutoff) {
			page.End, page.NextCursor = true, ""
		}
	}
	if err := m.savePage(ctx, poll, query, page, pageErr); err != nil {
		return page, err
	}
	if pageErr == nil {
		m.observeDiscovery(poll, page.Observations)
		if page.End && order.undated {
			return page, errors.New("source returned procurements without publication dates")
		}
	}

	return page, pageErr
}

func (m *Manager) savePage(
	ctx context.Context, poll entities.ProcurementPoll, query source.ListQuery, page source.ListPage, pageErr error,
) error {

	observation := entities.ProcurementListObservation{
		Records: page.Observations, NextCursor: page.NextCursor, PublishedSince: query.PublishedSince,
	}
	if pageErr != nil {
		observation.Records = nil
		observation.NextCursor = query.Cursor
	}
	if len(page.Raw) > 0 {
		object, err := m.saveObject(ctx, page.Raw, page.MediaType)
		if err != nil {
			return err
		}
		observation.Raw = &object
	}
	if pageErr != nil && observation.Raw == nil {
		return pageErr
	}
	if err := m.store.SaveProcurementListPage(ctx, poll, observation); err != nil {
		return fmt.Errorf("saving procurement list page: %w", err)
	}

	return nil
}

func publicationCutoff(now time.Time) time.Time {
	local := now.In(time.FixedZone("MSK", 3*60*60))
	previous := time.Date(local.Year(), local.Month(), 0, 0, 0, 0, 0, local.Location())
	return time.Date(previous.Year(), previous.Month(), min(local.Day(), previous.Day()),
		local.Hour(), local.Minute(), local.Second(), local.Nanosecond(), local.Location()).UTC()
}

type publicationOrder struct {
	newestFirst bool
	undated     bool
	previous    *time.Time
}

func (o *publicationOrder) reached(records []entities.ProcurementSummary, cutoff time.Time) bool {
	for _, record := range records {
		published := record.PublishedAt
		if published == nil {
			o.newestFirst, o.undated = false, true
			continue
		}
		if o.previous != nil && published.After(*o.previous) {
			o.newestFirst = false
		}
		o.previous = published
	}
	return o.newestFirst && len(records) > 0 && o.previous.Before(cutoff)
}
