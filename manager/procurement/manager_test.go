package procurement

import (
	"context"
	"errors"
	"io"
	"strings"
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
	cutoff       time.Time
	outcome      entities.ProcurementPollResult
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
	s.cutoff = page.PublishedSince
	return nil
}

func (s *pollStore) FinishProcurementPoll(
	_ context.Context, _ entities.ProcurementPoll, outcome entities.ProcurementPollResult,
) error {

	s.finishCalled, s.outcome = true, outcome
	return nil
}

type sourceStub struct {
	source.Connector

	queries []source.ListQuery
	pages   []source.ListPage
	pageErr error
	caps    source.Capabilities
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

func (c *sourceStub) Capabilities() source.Capabilities {
	return c.caps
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
					{
						Key:         entities.ProcurementKey{Source: "tektorg", ExternalID: "1"},
						PublishedAt: &fake.started.StartedAt,
					},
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
	require.False(t, fake.outcome.Complete)
	require.Equal(t, "source_or_storage_error", fake.outcome.ErrorCode)
	require.Len(t, fake.records, 1)
	require.Equal(t, "2", c.queries[1].Cursor)
}

func TestPollShutdownDoesNotReportAListFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	fake := &pollStore{started: entities.ProcurementPoll{
		Source: "tektorg", Mode: entities.ProcurementPollIncremental, StartedAt: time.Now().UTC(),
	}}
	connector := &sourceStub{pageErr: context.Canceled}
	manager := New(fake, nil, map[string]Settings{"tektorg": {Connector: connector}})

	performed, err := manager.Poll(ctx, "tektorg", entities.ProcurementPollIncremental)
	require.ErrorIs(t, err, context.Canceled)
	require.True(t, performed)
	require.True(t, fake.finishCalled)
	require.True(t, fake.outcome.Interrupted)
	require.Empty(t, fake.outcome.ErrorCode)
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
	require.True(t, fake.outcome.Complete)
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

func TestPollPassesCutoffAndLeavesUndatedPageIncomplete(t *testing.T) {
	now := time.Now().UTC()
	recent := now.Add(-24 * time.Hour)
	old := now.Add(-45 * 24 * time.Hour)
	fake := &pollStore{started: entities.ProcurementPoll{
		Source: "bidzaar", Mode: entities.ProcurementPollBootstrap, StartedAt: now,
	}}
	c := &sourceStub{pages: []source.ListPage{{
		Observations: []entities.ProcurementSummary{
			{Number: "recent", PublishedAt: &recent},
			{Number: "old", PublishedAt: &old},
			{Number: "undated"},
		},
		End: true,
	}}}
	manager := New(fake, nil, map[string]Settings{"bidzaar": {Connector: c}})

	_, err := manager.Poll(t.Context(), "bidzaar", entities.ProcurementPollBootstrap)
	require.ErrorContains(t, err, "without publication dates")
	require.False(t, fake.outcome.Complete)
	require.Len(t, fake.records, 3)
	require.Equal(t, c.queries[0].PublishedSince, fake.cutoff)
	require.WithinDuration(t, publicationCutoff(now), fake.cutoff, time.Second)
}

func TestPublicationCutoffClampsMonthEndInMoscow(t *testing.T) {
	now := time.Date(2026, 3, 30, 22, 10, 0, 0, time.UTC)

	require.Equal(t, time.Date(2026, 2, 27, 22, 10, 0, 0, time.UTC), publicationCutoff(now))
}

func TestBootstrapStopsAtVerifiedOldTail(t *testing.T) {
	now := time.Now().UTC()
	fresh := now.Add(-time.Hour)
	newer := fresh.Add(time.Minute)
	old := now.Add(-45 * 24 * time.Hour)
	older := old.Add(-time.Hour)
	for _, scenario := range []struct {
		name      string
		sorted    bool
		first     []entities.ProcurementSummary
		second    []entities.ProcurementSummary
		wantPages int
	}{
		{
			name: "mixed old tail", sorted: true, wantPages: 1,
			first: []entities.ProcurementSummary{{PublishedAt: &fresh}, {PublishedAt: &old}},
		},
		{
			name: "unordered source", wantPages: 2,
			first: []entities.ProcurementSummary{{PublishedAt: &old}},
		},
		{
			name: "inconsistent page order", sorted: true, wantPages: 2,
			first: []entities.ProcurementSummary{{PublishedAt: &older}, {PublishedAt: &old}},
		},
		{
			name: "inconsistent order across pages", sorted: true, wantPages: 3,
			first:  []entities.ProcurementSummary{{PublishedAt: &fresh}},
			second: []entities.ProcurementSummary{{PublishedAt: &newer}, {PublishedAt: &old}},
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			fake := &pollStore{started: entities.ProcurementPoll{
				Source: "bidzaar", Mode: entities.ProcurementPollBootstrap, StartedAt: now,
			}}
			connector := &sourceStub{
				caps:  source.Capabilities{PublishedNewestFirst: scenario.sorted},
				pages: []source.ListPage{{Observations: scenario.first, NextCursor: "2"}},
			}
			if scenario.second != nil {
				connector.pages = append(
					connector.pages,
					source.ListPage{Observations: scenario.second, NextCursor: "3"},
				)
			}
			connector.pages = append(connector.pages, source.ListPage{
				Observations: []entities.ProcurementSummary{{PublishedAt: &fresh}}, End: true,
			})
			manager := New(fake, nil, map[string]Settings{"bidzaar": {Connector: connector}})

			_, err := manager.Poll(t.Context(), "bidzaar", entities.ProcurementPollBootstrap)
			require.NoError(t, err)
			require.True(t, fake.outcome.Complete)
			require.Len(t, connector.queries, scenario.wantPages)
		})
	}
}

type cardStore struct {
	storage.Procurement

	claim   entities.ProcurementClaim
	saved   bool
	failed  bool
	failure entities.ProcurementWorkFailure

	attachment    entities.ProcurementAttachment
	attachmentErr error
}

func (s *cardStore) ClaimProcurementWork(
	context.Context, entities.ProcurementStage, int, []string, string,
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
	_ context.Context, _ entities.ProcurementClaim, failure entities.ProcurementWorkFailure,
) error {

	s.failed = true
	s.failure = failure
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

type invalidAttachmentSource struct {
	source.Connector
}

func (invalidAttachmentSource) Attachment(context.Context, source.AttachmentRequest) (source.AttachmentResult, error) {
	return source.AttachmentResult{}, source.ErrInvalidAttachmentContent
}

func TestInvalidAttachmentIsTerminal(t *testing.T) {
	store := &cardStore{}
	m := New(store, nil, nil)
	err := m.processAttachment(t.Context(), entities.ProcurementClaim{
		Key:     entities.ProcurementKey{Source: "bidzaar", ExternalID: "bad"},
		Stage:   entities.ProcurementStageAttachment,
		Attempt: 1,
	}, invalidAttachmentSource{})
	require.ErrorIs(t, err, source.ErrInvalidAttachmentContent)
	require.True(t, store.failed)
	require.Equal(t, "attachment_invalid_content", store.failure.Reason)
	require.Nil(t, store.failure.RetryAt)
	require.False(t, store.failure.RefreshCard)
}

func (s *cardStore) SaveProcurementAttachment(
	_ context.Context, _ entities.ProcurementClaim, attachment entities.ProcurementAttachment,
) error {

	s.attachment = attachment
	return s.attachmentErr
}

type attachmentSource struct {
	source.Connector

	result source.AttachmentResult
}

func (s attachmentSource) Attachment(context.Context, source.AttachmentRequest) (source.AttachmentResult, error) {
	return s.result, nil
}

type attachmentStorage struct {
	stored bool
}

func (s *attachmentStorage) Store(_ context.Context, b []byte, media string) (entities.ProcurementObject, error) {
	s.stored = true
	return entities.ProcurementObject{Size: int64(len(b)), MediaType: media}, nil
}

func TestAttachmentStoresResolvedDownloadName(t *testing.T) {
	for _, tc := range []struct {
		name, sourceName, disposition, mediaType, want string
	}{
		{
			name: "encoded attachment name takes precedence", sourceName: "Source.pdf",
			disposition: "attachment; filename=fallback.pdf; filename*=UTF-8''%D0%A2%D0%97.pdf",
			mediaType:   "application/pdf", want: "ТЗ.pdf",
		},
		{
			name: "uses source extension", sourceName: "source.xlsx",
			disposition: "attachment; filename=description", mediaType: "application/octet-stream", want: "source.xlsx",
		},
		{name: "MIME extension", sourceName: "Извещение 27.11.2026", mediaType: "application/pdf", want: "Извещение 27.11.2026.pdf"},
		{
			name: "safe basename and extension", sourceName: "label",
			disposition: `attachment; filename="../../download.docx"`, want: "download.docx",
		},
		{name: "unknown format", sourceName: "label", mediaType: "application/octet-stream"},
		{name: "HTML requires an extension", sourceName: "label", mediaType: "text/html"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &cardStore{}
			objects := &attachmentStorage{}
			m := New(store, objects, nil)
			result := source.AttachmentResult{
				Body: io.NopCloser(
					strings.NewReader("body"),
				),
				ContentDisposition: tc.disposition,
				MediaType:          tc.mediaType,
			}
			require.NoError(t, m.processAttachment(t.Context(), entities.ProcurementClaim{
				File: entities.ProcurementFile{Name: tc.sourceName},
			}, attachmentSource{result: result}))
			require.True(t, objects.stored)
			require.NotNil(t, store.attachment.Object)
			require.Equal(t, tc.want, store.attachment.Object.DownloadName)
		})
	}
}

func TestAttachmentRetriesNotModifiedWithoutVersion(t *testing.T) {
	store := &cardStore{attachmentErr: storage.ErrAttachmentNotModifiedWithoutVersion}
	objects := &attachmentStorage{}
	m := New(store, objects, nil)
	require.ErrorIs(t, m.processAttachment(t.Context(), entities.ProcurementClaim{
		Stage: entities.ProcurementStageAttachment, Attempt: 1,
	}, attachmentSource{result: source.AttachmentResult{NotModified: true}}), store.attachmentErr)
	require.False(t, objects.stored)
	require.Equal(t, "attachment_304_without_version", store.failure.Reason)
	require.NotNil(t, store.failure.RetryAt)
}

type emptyWorkStore struct {
	storage.Procurement

	preferences []string
	sources     []string
}

func (s *emptyWorkStore) ClaimProcurementWork(
	_ context.Context, _ entities.ProcurementStage, _ int, sources []string, preferred string,
) ([]entities.ProcurementClaim, error) {

	s.preferences = append(s.preferences, preferred)
	s.sources = sources
	return nil, nil
}

func TestWorkPreferenceRotatesIndependentlyAfterEmptyClaims(t *testing.T) {
	store := &emptyWorkStore{}
	m := New(store, nil, map[string]Settings{"sberb2b": {}, "mosreg": {}, "bidzaar": {}})
	card, attachment := entities.ProcurementStageCard, entities.ProcurementStageAttachment

	for _, stage := range []entities.ProcurementStage{card, card, attachment, card, attachment, card} {
		done, err := m.ProcessNext(t.Context(), stage)
		require.NoError(t, err)
		require.False(t, done)
	}

	require.Equal(t, []string{"bidzaar", "mosreg", "sberb2b"}, store.sources)
	require.Equal(t, []string{"bidzaar", "mosreg", "bidzaar", "sberb2b", "mosreg", "bidzaar"}, store.preferences)
	m = New(store, nil, nil)
	done, err := m.ProcessNext(t.Context(), card)
	require.NoError(t, err)
	require.False(t, done)
	require.Len(t, store.preferences, 6)
}

type truncatedAttachmentBody struct {
	io.Reader
}

func (b truncatedAttachmentBody) Read(dst []byte) (int, error) {
	n, err := b.Reader.Read(dst)
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

func (truncatedAttachmentBody) Close() error { return nil }

func TestTruncatedAttachmentIsNeverStored(t *testing.T) {
	store := &cardStore{}
	objects := &attachmentStorage{}
	m := New(store, objects, nil)
	err := m.processAttachment(t.Context(), entities.ProcurementClaim{
		Stage: entities.ProcurementStageAttachment, Attempt: 1,
	}, attachmentSource{result: source.AttachmentResult{
		Body: truncatedAttachmentBody{Reader: strings.NewReader("%PDF-")},
	}})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.False(t, objects.stored)
	require.NotNil(t, store.failure.RetryAt)
}

func TestUnknownFutureCardAwaitsConfirmedOpening(t *testing.T) {
	now := time.Now().UTC()
	deadline := now.Add(4 * time.Hour)
	card := entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{
		Status: entities.ProcurementStatusUnknown, Deadline: &deadline,
	}}
	settings := Settings{Connector: &sourceStub{}, RefreshInterval: time.Hour}
	setRefresh(&card, settings, now)
	require.Equal(t, entities.ProcurementStatus("awaiting_open"), card.Status)
	require.Equal(t, now.Add(time.Hour), *card.RefreshAt)

	setRefresh(&card, settings, deadline)
	require.Equal(t, entities.ProcurementStatus("awaiting_open"), card.Status)
	require.Nil(t, card.RefreshAt)

	card.Status = entities.ProcurementStatusOpen
	setRefresh(&card, settings, now)
	require.Equal(t, entities.ProcurementStatusOpen, card.Status)
}
