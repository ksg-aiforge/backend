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

func (m *Manager) Poll(ctx context.Context, id string, mode entities.ProcurementPollMode) error {
	settings, exists := m.sources[id]
	if !exists {
		return fmt.Errorf("unknown procurement source %q", id)
	}
	poll, err := m.store.BeginProcurementPoll(ctx, id, mode)
	if errors.Is(err, storage.ErrPollActive) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("starting %s procurement poll: %w", id, err)
	}

	complete, err := m.readPages(ctx, settings, poll)

	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	finishErr := m.store.FinishProcurementPoll(closeCtx, poll, complete && err == nil)
	if err = errors.Join(err, finishErr); err != nil {
		return fmt.Errorf("polling %s: %w", id, err)
	}

	return nil
}

func (m *Manager) readPages(
	ctx context.Context, settings Settings, poll entities.ProcurementPoll,
) (bool, error) {

	capabilities := settings.Connector.Capabilities()
	quick := capabilities.UnorderedPublication && poll.Mode == entities.ProcurementPollIncremental
	query := source.ListQuery{Mode: poll.Mode, To: poll.StartedAt}
	if poll.Mode == entities.ProcurementPollIncremental && poll.CompletedThrough != nil {
		query.From = poll.CompletedThrough.Add(-settings.Overlap)
	}
	if capabilities.StableCursor {
		query.Cursor = poll.Cursor
	}

	for pages := 1; ; pages++ {
		if err := m.store.RenewProcurementPoll(ctx, poll); err != nil {
			return false, err
		}
		page, pageErr := settings.Connector.List(ctx, query)
		if pageErr == nil && !page.End && (page.NextCursor == "" || page.NextCursor == query.Cursor) {
			pageErr = errors.New("source returned an invalid next cursor")
		}

		if err := m.savePage(ctx, poll, query.Cursor, page, pageErr); err != nil {
			return false, err
		}
		if pageErr != nil || page.End {
			return page.End && pageErr == nil, pageErr
		}
		if quick && pages >= 3 {
			return false, nil
		}

		query.Cursor = page.NextCursor
	}
}

func (m *Manager) savePage(
	ctx context.Context, poll entities.ProcurementPoll, cursor string, page source.ListPage, pageErr error,
) error {

	observation := entities.ProcurementListObservation{Records: page.Observations, NextCursor: page.NextCursor}
	if pageErr != nil {
		observation.Records = nil
		observation.NextCursor = cursor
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
