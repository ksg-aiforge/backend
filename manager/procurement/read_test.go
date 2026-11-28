package procurement

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
)

type tenderReadStore struct {
	procedures   []entities.ProcurementReadProcedure
	sources      []entities.ProcurementSourceReadState
	matches      map[entities.MatchKey][]entities.MatchState
	generation   string
	page         *entities.TenderListPage
	request      entities.TenderListPageRequest
	listSettings *entities.ProcurementFixtureSettings
	listScope    string
	count        int64
	countRequest entities.TenderListPageRequest
}

func (s *tenderReadStore) CountTenderList(
	_ context.Context,
	request entities.TenderListPageRequest,
) (int64, error) {

	s.countRequest = request
	return s.count, nil
}

func (*tenderReadStore) ReadTenderFiles(
	context.Context,
	entities.ProcurementKey,
	string,
	string,
) ([]entities.TenderReadFile, error) {

	return nil, nil
}

func (s *tenderReadStore) RunInTx(ctx context.Context, fn func(context.Context) error) error {
	return fn(ctx)
}

func (*tenderReadStore) CountTenderComments(
	context.Context, []entities.TenderListPageKey,
) (map[entities.TenderListPageKey]int, error) {

	return map[entities.TenderListPageKey]int{}, nil
}

func (*tenderReadStore) InsertTenderComment(
	context.Context, entities.TenderListPageKey, string, string,
) error {

	panic("unexpected comment insertion")
}

func (*tenderReadStore) ListTenderComments(
	context.Context, entities.TenderListPageKey,
) ([]entities.TenderComment, error) {

	panic("unexpected comment read")
}

func (s *tenderReadStore) RunInReadTx(ctx context.Context, fn func(context.Context) error) error {
	return fn(ctx)
}

func (s *tenderReadStore) ReadTenderProcedures(
	context.Context,
	entities.ProcurementFixtureSettings,
	time.Time,
) ([]entities.ProcurementReadProcedure, error) {

	return s.procedures, nil
}

func (s *tenderReadStore) ReadTenderProcedure(
	_ context.Context,
	key entities.ProcurementKey,
	_ entities.ProcurementFixtureSettings,
	_ time.Time,
) (entities.ProcurementReadProcedure, bool, error) {

	for _, procedure := range s.procedures {
		if procedure.Key == key {
			return procedure, true, nil
		}
	}
	return entities.ProcurementReadProcedure{}, false, nil
}

func (s *tenderReadStore) ReadTenderFileAccess(
	ctx context.Context, key entities.ProcurementKey, settings entities.ProcurementFixtureSettings,
) (entities.ProcurementReadProcedure, bool, error) {

	return s.ReadTenderProcedure(ctx, key, settings, time.Time{})
}

func (s *tenderReadStore) ReadTenderListPage(
	_ context.Context,
	request entities.TenderListPageRequest,
) (entities.TenderListPage, error) {

	s.request = request
	if s.page != nil {
		return *s.page, nil
	}
	result := entities.TenderListPage{}
	for i := range s.procedures {
		procedure := &s.procedures[i]
		lot := ""
		if len(procedure.Admissions) > 0 {
			lot = procedure.Admissions[0].LotID
		}
		result.Keys = append(result.Keys, entities.TenderListPageKey{
			ProcurementKey: procedure.Key, Lot: lot,
		})
		if procedure.LastSeen.After(result.UpdatedAt) {
			result.UpdatedAt = procedure.LastSeen
		}
	}
	return result, nil
}

func (s *tenderReadStore) ReadTenderListSettings(
	context.Context,
) (entities.ProcurementFixtureSettings, string, error) {

	version := "qualification-v1"
	if s.listSettings != nil {
		return *s.listSettings, s.listScope, nil
	}
	if len(s.procedures) > 0 && s.procedures[0].QualificationVersion != "" {
		version = s.procedures[0].QualificationVersion
	}
	return entities.ProcurementFixtureSettings{QualificationVersion: version}, "", nil
}

func (s *tenderReadStore) ReadTenderExportKeys(
	ctx context.Context,
	request entities.TenderListPageRequest,
) ([]entities.TenderListPageKey, error) {

	page, err := s.ReadTenderListPage(ctx, request)
	return page.Keys, err
}

func TestTenderReadManagerUsesPublishedQualificationVersionForHydration(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	procedure := readProcedure("stale-list", now.Add(4*time.Hour), admission("", entities.QualificationAdmitted))
	procedure.QualificationVersion = "stale-version"
	current := entities.ProcurementFixtureSettings{QualificationVersion: "current-version"}
	store := &tenderReadStore{
		procedures: []entities.ProcurementReadProcedure{procedure},
		page:       tenderReadPage(procedure.Key, ""), listSettings: &current,
	}
	manager := NewTenderReadManager(
		store,
		entities.ProcurementFixtureSettings{QualificationVersion: "configured-version"},
	)
	result, err := manager.List(t.Context(), now, TenderReadQuery{Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Len(t, result.Items, 1)
	require.Equal(t, "processing", result.Items[0].Status)
}

func TestTenderReadManagerCountsWithPublishedSettingsAndListDateBounds(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	settings := entities.ProcurementFixtureSettings{QualificationVersion: "qualification-v2"}
	store := &tenderReadStore{count: 37, listSettings: &settings, listScope: "matching-v2"}
	manager := NewTenderReadManager(store, entities.ProcurementFixtureSettings{QualificationVersion: "configured"})
	from, to := "2026-11-28", "2026-11-30"
	total, err := manager.Count(t.Context(), now, TenderReadQuery{
		Text: "license", Sources: []string{"tektorg"}, DeadlineFrom: &from, DeadlineTo: &to,
		Page: 99, PageSize: 1, PageToken: "ignored", Sort: TenderSort{Key: "title", Direction: "desc"},
	})
	require.NoError(t, err)
	require.Equal(t, int32(37), total)
	require.Equal(t, "license", store.countRequest.Text)
	require.Equal(t, []string{"tektorg"}, store.countRequest.Sources)
	require.Equal(t, now, store.countRequest.Now)
	require.Equal(t, time.Date(2026, 11, 27, 21, 0, 0, 0, time.UTC), *store.countRequest.DeadlineFrom)
	require.Equal(t, time.Date(2026, 11, 30, 20, 59, 59, 999999999, time.UTC), *store.countRequest.DeadlineTo)
	require.Equal(t, settings.QualificationVersion, store.countRequest.QualificationVersion)
	require.Equal(t, "matching-v2", store.countRequest.MatchingScope)
	require.Zero(t, store.countRequest.Page)
	require.Zero(t, store.countRequest.PageSize)
	require.Empty(t, store.countRequest.PageToken)
	require.Empty(t, store.countRequest.Sort)
}

func (s *tenderReadStore) ReadTenderListPageProcedures(
	_ context.Context,
	_ entities.ProcurementFixtureSettings,
	_ time.Time,
	keys []entities.ProcurementKey,
) ([]entities.ProcurementReadProcedure, error) {

	requested := make(map[entities.ProcurementKey]struct{}, len(keys))
	for _, key := range keys {
		requested[key] = struct{}{}
	}
	result := make([]entities.ProcurementReadProcedure, 0, len(keys))
	for _, procedure := range s.procedures {
		if _, ok := requested[procedure.Key]; ok {
			result = append(result, procedure)
		}
	}
	return result, nil
}

func (s *tenderReadStore) ReadTenderSourceStates(context.Context) ([]entities.ProcurementSourceReadState, error) {
	return s.sources, nil
}

func (s *tenderReadStore) IndexGeneration(context.Context, string) (string, error) {
	return s.generation, nil
}

func (s *tenderReadStore) MatchRows(_ context.Context, key entities.MatchKey) ([]entities.MatchState, error) {
	return s.matches[key], nil
}

func TestTenderReadManagerUsesCurrentQualificationUnitsWhilePending(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	procedure := readProcedure(
		"multi",
		now.Add(6*time.Hour),
		admission("old-lot", entities.QualificationExcluded),
	)
	procedure.QualificationPending = true
	procedure.Card.Lots = []entities.ProcurementLot{
		{ID: "lot-a", Number: "1", Subject: "A"},
		{ID: "lot-b", Number: "2", Subject: "B"},
	}
	procedure.SeparateLots = true
	store := &tenderReadStore{
		procedures: []entities.ProcurementReadProcedure{procedure},
		page:       tenderReadPage(procedure.Key, "lot-a", "lot-b"),
	}
	manager := NewTenderReadManager(
		store,
		entities.ProcurementFixtureSettings{QualificationVersion: "qualification-v1"},
	)

	result, err := manager.List(t.Context(), now, TenderReadQuery{Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, []string{"lot-a", "lot-b"}, tenderLots(t, result.Items))

	procedure.Card.Lots = procedure.Card.Lots[:1]
	store.procedures = []entities.ProcurementReadProcedure{procedure}
	store.page = tenderReadPage(procedure.Key, "lot-a")
	result, err = manager.List(t.Context(), now, TenderReadQuery{Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, []string{"lot-a"}, tenderLots(t, result.Items))

	procedure.Card.Lots = append(procedure.Card.Lots, entities.ProcurementLot{ID: "lot-b", Number: "2", Subject: "B"})
	procedure.SeparateLots = false
	store.procedures = []entities.ProcurementReadProcedure{procedure}
	store.page = tenderReadPage(procedure.Key, "")
	result, err = manager.List(t.Context(), now, TenderReadQuery{Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, []string{""}, tenderLots(t, result.Items))
}

func TestTenderReadManagerUsesMoscowDateBounds(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	store := &tenderReadStore{page: &entities.TenderListPage{}}
	manager := NewTenderReadManager(store, entities.ProcurementFixtureSettings{})

	_, err := manager.List(t.Context(), now, TenderReadQuery{
		DeadlineFrom: stringPtr("2026-12-01"), DeadlineTo: stringPtr("2026-12-01"), Page: 1, PageSize: 100,
	})
	require.NoError(t, err)
	require.Equal(t, time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC), *store.request.DeadlineFrom)
	require.Equal(t, time.Date(2026, 12, 1, 20, 59, 59, 999_999_999, time.UTC), *store.request.DeadlineTo)
}

func TestTenderReadManagerDerivesScoreAndListQuotePrepFromCurrentFacts(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	procedure := readProcedure("scored", now.Add(4*time.Hour), admission("", entities.QualificationAdmitted))
	procedure.Key.Source = "clickmarket"
	procedure.Card.Key = procedure.Key
	procedure.Card.InitialPrice = stringPtr("1000")
	procedure.Card.Currency = "RUB"
	procedure.Match = map[string]entities.ProcurementReadMatch{
		"": {Present: true, Ready: true, DraftTotal: "900.00"},
	}
	confirmed := 3
	procedure.Facts = map[string]entities.ProcurementReadFacts{
		"": {
			PaymentKind: "prepay", ContractFormat: "by_invoice", HasTechSpec: boolPtr(false),
			RequiredDeliveryDays: intPtr(5), DeliveryDaysConfirmed: &confirmed,
		},
	}
	manager := NewTenderReadManager(&tenderReadStore{procedures: []entities.ProcurementReadProcedure{procedure}},
		entities.ProcurementFixtureSettings{QualificationVersion: "qualification-v1"})

	result, err := manager.List(t.Context(), now, TenderReadQuery{Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Len(t, result.Items, 1)
	item := result.Items[0]
	require.Equal(t, intPtr(4), item.Score)
	require.Equal(t, "draft", item.QuotePrep)
	require.Equal(t, "prepay", item.Payment.Kind)
	require.Equal(t, "by_invoice", item.ContractFormat)
	require.False(t, item.DeadlineTZVerified)
	require.Equal(t, []string{"yes", "yes", "yes", "unknown", "yes"}, scoreVerdicts(item.ScoreConditions))

	procedure.QualificationPending = true
	manager = NewTenderReadManager(&tenderReadStore{procedures: []entities.ProcurementReadProcedure{procedure}},
		entities.ProcurementFixtureSettings{QualificationVersion: "qualification-v1"})
	result, err = manager.List(t.Context(), now, TenderReadQuery{Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, "processing", result.Items[0].Status)
	require.Nil(t, result.Items[0].Score)
}

func TestTenderReadManagerReportsCatalogVATOnlyForAnApplicableSystemProposal(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	procedure := readProcedure("vat-risk", now.Add(4*time.Hour), admission("", entities.QualificationAdmitted))
	procedure.Card.InitialPrice = stringPtr("1000")
	procedure.Card.Currency = "RUB"
	procedure.Match = map[string]entities.ProcurementReadMatch{
		"": {Present: true, Ready: true, DraftTotal: "1100.00", CatalogVATUnconfirmed: true},
	}
	manager := NewTenderReadManager(&tenderReadStore{procedures: []entities.ProcurementReadProcedure{procedure}},
		entities.ProcurementFixtureSettings{QualificationVersion: "qualification-v1"})

	result, err := manager.List(t.Context(), now, TenderReadQuery{Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, "needs_data", result.Items[0].QuotePrep)
	require.NotContains(t, result.Items[0].Risks, "НДС цены каталога не подтверждён")

	procedure.Match[""] = entities.ProcurementReadMatch{
		Present: true, Ready: true, DraftTotal: "900.00", CatalogVATUnconfirmed: true,
	}
	manager = NewTenderReadManager(&tenderReadStore{procedures: []entities.ProcurementReadProcedure{procedure}},
		entities.ProcurementFixtureSettings{QualificationVersion: "qualification-v1"})
	result, err = manager.List(t.Context(), now, TenderReadQuery{Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, "draft", result.Items[0].QuotePrep)
	require.Contains(t, result.Items[0].Risks, "НДС цены каталога не подтверждён")
}

func TestTenderRisksReportsTightVerifiedDeadline(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	item := TenderSummary{
		DeadlineAt: now.Add(2 * time.Hour), DeadlineTZVerified: true,
		NMC:             TenderNMC{State: "known"},
		Admission:       TenderAdmission{State: "admitted"},
		Payment:         TenderPayment{Kind: "unknown"},
		ScoreConditions: []TenderScoreCondition{{Code: "time_to_submit", Verdict: "no"}},
	}

	require.Contains(t, tenderRisks(item, now), "Сжатый срок подачи")
}

func TestTenderReadManagerBuildsDetailFromCurrentSavedMatching(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	procedure := readProcedure("detail", now.Add(-time.Second), admission("lot-1", entities.QualificationAdmitted))
	procedure.InputVersion = "input-v1"
	procedure.Card.Lots = []entities.ProcurementLot{{
		ID: "lot-1", Number: "1", Subject: "Lot", Items: []entities.ProcurementItem{{Name: "Fallback"}},
	}}
	generation := "generation-v1"
	settings := entities.ProcurementFixtureSettings{
		QualificationVersion: "qualification-v1",
		Index:                "catalog",
		MatchingPipeline:     "matching-v1",
	}
	version := matching.Digest(
		procedure.InputVersion,
		settings.QualificationVersion,
		generation,
		settings.MatchingPipeline,
	)
	scope := matching.Digest(settings.MatchingPipeline, settings.QualificationVersion, generation)
	key := entities.MatchKey{ProcurementKey: procedure.Key, Lot: "lot-1", Version: version, Scope: scope}
	store := &tenderReadStore{
		procedures: []entities.ProcurementReadProcedure{procedure},
		generation: generation,
		matches: map[entities.MatchKey][]entities.MatchState{
			key: {
				{Done: true, Output: marshalRead(t, matching.RequirementSet{Complete: true})},
				{
					Unit: "row-1", Done: true,
					Input: marshalRead(t, matching.Line{Ref: "source-1", Raw: "License", Facts: []matching.Fact{
						{Field: "order_qty", Value: "2"}, {Field: "order_unit", Value: "pcs"},
					}}),
					Output: marshalRead(t, matching.LineMatch{State: "matched", Quote: &matching.Quote{
						Total: "240", Components: []matching.Component{{
							SKU: "SKU-1", Name: "License", Quantity: 2, Price: stringPtr("120"), Sum: "240",
						}},
					}}),
				},
			},
		},
	}
	manager := NewTenderReadManager(store, settings)

	detail, found, err := manager.Get(t.Context(), now, fixtureID(procedure.Key, "lot-1"))
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, now, detail.Now)
	require.Equal(t, "draft", detail.QuotePrep)
	require.Len(t, detail.Items, 1)
	require.Equal(t, "SKU-1", detail.Items[0].CatalogMatch.SKU)
	require.Len(t, detail.Proposal.System.Rows, 1)
	require.Equal(t, "source-1", detail.Proposal.System.Rows[0].ID)
	require.Nil(t, detail.Proposal.Saved)
	require.Empty(t, detail.Comments)
	require.Empty(t, detail.DecisionHistory)

	_, found, err = manager.Get(t.Context(), now, "not-base64")
	require.NoError(t, err)
	require.False(t, found)
}

func TestTenderReadManagerDoesNotRestoreStaleMatchingWhileQualificationIsPending(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	procedure := readProcedure("stale-detail", now.Add(4*time.Hour), admission("", entities.QualificationAdmitted))
	procedure.InputVersion = "input-v1"
	procedure.QualificationPending = true
	procedure.Match = map[string]entities.ProcurementReadMatch{
		"": {Present: true, Ready: true, DraftTotal: "120.00", Version: "match-v1"},
	}
	price := "120"
	store := &tenderReadStore{
		procedures: []entities.ProcurementReadProcedure{procedure},
		matches: map[entities.MatchKey][]entities.MatchState{{
			ProcurementKey: procedure.Key, Version: "match-v1",
		}: {
			{Done: true, Output: marshalRead(t, matching.RequirementSet{Complete: true})},
			{
				Unit: "row-1", Done: true,
				Input: marshalRead(t, matching.Line{Ref: "source-1", Raw: "License"}),
				Output: marshalRead(t, matching.LineMatch{State: "matched", Quote: &matching.Quote{
					Total: price, Components: []matching.Component{{
						SKU: "STALE-SKU", Name: "Stale price", Quantity: 1, Price: &price, Sum: price,
					}},
				}}),
			},
		},
		},
	}
	manager := NewTenderReadManager(store, entities.ProcurementFixtureSettings{})

	detail, found, err := manager.Get(t.Context(), now, fixtureID(procedure.Key, ""))
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "processing", detail.Status)
	require.Equal(t, "not_started", detail.QuotePrep)
	require.Empty(t, detail.Proposal.System.Rows)
	for _, item := range detail.Items {
		require.Nil(t, item.CatalogMatch)
	}
}

func TestTenderQuotePrepUsesQualificationEvidenceCeiling(t *testing.T) {
	lowCardPrice := "1"
	card := entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{InitialPrice: &lowCardPrice},
		Currency:           "RUB",
	}
	admission := entities.QualificationAdmission{Conditions: []entities.QualificationCheck{{
		Code: entities.QualificationNMC, Verdict: entities.QualificationYes,
		Evidence: []entities.QualificationEvidence{{Source: "card", Quote: "НМЦ 900 000,00 руб."}},
	}}}

	require.Equal(t, "draft", tenderQuotePrep(entities.ProcurementReadMatch{
		Present: true, Ready: true, DraftTotal: "241.00",
	}, card, admission))
}

func TestTenderContractFormatUsesDeterministicPriority(t *testing.T) {
	tests := []struct {
		name       string
		properties map[string]string
		want       string
	}{
		{name: "unknown", properties: nil, want: "unknown"},
		{name: "invoice normalizes yo", properties: map[string]string{"Оплата": "Работа по счёту"}, want: "by_invoice"},
		{
			name: "supplier beats invoice",
			properties: map[string]string{
				"Оплата": "по счету", "Договор": "используется наш шаблон поставщика",
			},
			want: "supplier_template",
		},
		{
			name: "customer beats all",
			properties: map[string]string{
				"Оплата": "по счету", "Поставщик": "договор по нашему шаблону",
				"Заказчик": "договор по шаблону покупателя",
			},
			want: "customer_template",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			for range 100 {
				require.Equal(t, test.want, tenderContractFormat(entities.ProcurementCard{Properties: test.properties}))
			}
		})
	}
}

func readProcedure(
	number string,
	deadline time.Time,
	admissions ...entities.QualificationAdmission,
) entities.ProcurementReadProcedure {

	published := deadline.Add(-24 * time.Hour)
	return entities.ProcurementReadProcedure{
		Key: entities.ProcurementKey{Source: "tektorg", ExternalID: number},
		Card: entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{
			Number:       number,
			URL:          "https://example.test/" + number,
			Title:        number,
			Status:       entities.ProcurementStatusOpen,
			PublishedAt:  &published,
			Deadline:     &deadline,
			CustomerName: "Customer " + number,
		}},
		Admissions:           admissions,
		QualificationVersion: "qualification-v1",
		LastSeen:             published.Add(time.Hour),
	}
}

func tenderReadPage(key entities.ProcurementKey, lots ...string) *entities.TenderListPage {
	page := &entities.TenderListPage{}
	for _, lot := range lots {
		page.Keys = append(page.Keys, entities.TenderListPageKey{ProcurementKey: key, Lot: lot})
	}
	return page
}

func admission(lot string, state entities.QualificationState) entities.QualificationAdmission {
	return entities.QualificationAdmission{
		LotID: lot, State: state, Reason: "saved " + string(state),
		EvaluationState: entities.QualificationEvaluationCurrent,
		Conditions: []entities.QualificationCheck{
			{Code: entities.QualificationSoftware, Verdict: entities.QualificationYes, Note: "software"},
			{Code: entities.QualificationNMC, Verdict: entities.QualificationYes, Note: "nmc"},
			{Code: entities.QualificationSubmission, Verdict: entities.QualificationYes, Note: "submission"},
			{Code: entities.QualificationSMB, Verdict: entities.QualificationYes, Note: "smb"},
		},
	}
}

func tenderLots(t *testing.T, items []TenderSummary) []string {
	t.Helper()
	lots := make([]string, 0, len(items))
	for _, item := range items {
		_, lot, err := tenderID(item.ID)
		require.NoError(t, err)
		lots = append(lots, lot)
	}
	return lots
}

func marshalRead(t *testing.T, value any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return data
}

func intPtr(value int) *int { return &value }

func boolPtr(value bool) *bool { return &value }

func scoreVerdicts(conditions []TenderScoreCondition) []string {
	result := make([]string, len(conditions))
	for i := range conditions {
		result[i] = conditions[i].Verdict
	}
	return result
}
