package procurement

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

type pollStore struct {
	storage.Procurement

	started      entities.ProcurementPoll
	records      []entities.ProcurementSummary
	complete     bool
	finishCalled bool
}

func (s *pollStore) BeginProcurementPoll(
	context.Context, string, entities.ProcurementPollMode,
) (entities.ProcurementPoll, error) {

	return s.started, nil
}

func (*pollStore) RenewProcurementPoll(context.Context, entities.ProcurementPoll) error {
	return nil
}

func (s *pollStore) SaveProcurementListPage(
	_ context.Context, _ entities.ProcurementPoll, page entities.ProcurementListObservation,
) error {

	s.records = append(s.records, page.Records...)
	return nil
}

func (s *pollStore) FinishProcurementPoll(_ context.Context, _ entities.ProcurementPoll, complete bool) error {
	s.finishCalled, s.complete = true, complete
	return nil
}

type sourceStub struct {
	source.Connector

	queries []source.ListQuery
	pages   []source.ListPage
	pageErr error
}

func (c *sourceStub) List(_ context.Context, query source.ListQuery) (source.ListPage, error) {
	c.queries = append(c.queries, query)
	if len(c.pages) == 0 {
		return source.ListPage{}, c.pageErr
	}
	page := c.pages[0]
	c.pages = c.pages[1:]

	return page, nil
}

func (*sourceStub) Capabilities() source.Capabilities {
	return source.Capabilities{}
}

func TestPollKeepsWatermarkAfterPageError(t *testing.T) {
	pageErr := errors.New("network closed during page two")
	fake := &pollStore{started: entities.ProcurementPoll{
		Source: "tektorg", Mode: entities.ProcurementPollBootstrap, StartedAt: time.Now().UTC(),
	}}
	c := &sourceStub{
		pages: []source.ListPage{
			{
				Observations: []entities.ProcurementSummary{
					{Key: entities.ProcurementKey{Source: "tektorg", ExternalID: "1"}},
				},
				NextCursor: "2",
			},
		},
		pageErr: pageErr,
	}
	manager := New(fake, nil, map[string]Settings{"tektorg": {Connector: c, Overlap: time.Hour}})

	performed, err := manager.Poll(t.Context(), "tektorg", entities.ProcurementPollIncremental)
	require.ErrorIs(t, err, pageErr)
	require.True(t, performed)
	require.True(t, fake.finishCalled)
	require.False(t, fake.complete)
	require.Len(t, fake.records, 1)
	require.Equal(t, "2", c.queries[1].Cursor)
}

func TestBootstrapPersistsFirstBoundary(t *testing.T) {
	started := time.Date(2026, 11, 26, 9, 10, 0, 0, time.UTC)
	fake := &pollStore{started: entities.ProcurementPoll{
		Source: "tektorg", Mode: entities.ProcurementPollBootstrap, StartedAt: started,
	}}
	c := &sourceStub{pages: []source.ListPage{{End: true}}}
	manager := New(fake, nil, map[string]Settings{"tektorg": {Connector: c, Overlap: time.Hour}})

	performed, err := manager.Poll(t.Context(), "tektorg", entities.ProcurementPollBootstrap)
	require.NoError(t, err)
	require.True(t, performed)
	require.True(t, fake.complete)
	require.True(t, c.queries[0].From.IsZero())
	require.Equal(t, started, c.queries[0].To)

	fake.started.Mode = entities.ProcurementPollIncremental
	fake.started.CompletedThrough = &started
	fake.started.StartedAt = started.Add(15 * time.Minute)
	c.pages = []source.ListPage{{End: true}}
	performed, err = manager.Poll(t.Context(), "tektorg", entities.ProcurementPollIncremental)
	require.NoError(t, err)
	require.True(t, performed)
	require.Equal(t, started.Add(-time.Hour), c.queries[1].From)
}

type cardStore struct {
	storage.Procurement

	claim  entities.ProcurementClaim
	saved  bool
	failed bool
}

func (s *cardStore) ClaimProcurementWork(
	context.Context, entities.ProcurementStage, int,
) ([]entities.ProcurementClaim, error) {

	return []entities.ProcurementClaim{s.claim}, nil
}

func (s *cardStore) SaveProcurementCard(
	context.Context, entities.ProcurementClaim, entities.ProcurementCard,
) error {

	s.saved = true
	return nil
}

func (s *cardStore) FailProcurementWork(
	context.Context, entities.ProcurementClaim, entities.ProcurementWorkFailure,
) error {

	s.failed = true
	return nil
}

type partialSource struct {
	source.Connector
}

func (partialSource) Card(_ context.Context, query source.CardQuery) (source.Card, error) {
	return source.Card{
		Record:  entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{Key: query.Key}},
		Partial: true,
	}, nil
}

func TestPartialCardPreservesCurrentVersion(t *testing.T) {
	fake := &cardStore{claim: entities.ProcurementClaim{
		Key:   entities.ProcurementKey{Source: "tektorg", ExternalID: "956493"},
		Stage: entities.ProcurementStageCard, Attempt: 1,
	}}
	manager := New(fake, nil, map[string]Settings{"tektorg": {Connector: partialSource{}}})

	worked, err := manager.ProcessNext(t.Context(), entities.ProcurementStageCard)
	require.True(t, worked)
	require.ErrorContains(t, err, "incomplete procurement card")
	require.True(t, fake.failed)
	require.False(t, fake.saved)
}

func TestPublicationOnlySourceRechecksKnownByID(t *testing.T) {
	now := time.Date(2026, 11, 26, 9, 10, 0, 0, time.UTC)
	deadline := now.Add(20 * time.Hour)
	published := now.Add(-3 * 24 * time.Hour)
	card := entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{
		Key:         entities.ProcurementKey{Source: "clickmarket", ExternalID: "old-item"},
		Status:      entities.ProcurementStatusOpen,
		PublishedAt: &published,
		Deadline:    &deadline,
	}}
	setRefresh(&card, Settings{Connector: &sourceStub{}, RefreshInterval: time.Hour}, now)
	require.NotNil(t, card.RefreshAt)
	require.Equal(t, now.Add(time.Hour), *card.RefreshAt)
}
