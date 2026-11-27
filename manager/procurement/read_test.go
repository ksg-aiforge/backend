package procurement

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
)

type tenderReadStore struct {
	procedures []entities.ProcurementReadProcedure
	sources    []entities.ProcurementSourceReadState
	matches    map[entities.MatchKey][]entities.MatchState
	generation string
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

func (s *tenderReadStore) ReadTenderListProcedures(
	context.Context,
	entities.ProcurementFixtureSettings,
	time.Time,
) ([]entities.ProcurementReadProcedure, error) {

	return s.procedures, nil
}

func (s *tenderReadStore) ReadTenderListPage(
	_ context.Context,
	request entities.TenderListPageRequest,
) (entities.TenderListPage, error) {

	query := TenderReadQuery{
		Text: request.Text, Sources: request.Sources, Statuses: request.Statuses, Scores: request.Scores,
		Vendors: request.Vendors, NMCMin: request.NMCMin, NMCMax: request.NMCMax,
		IncludeArchived: request.IncludeArchived,
		Sort:            TenderSort{Key: request.Sort.Key, Direction: request.Sort.Direction},
		Page:            request.Page, PageSize: request.PageSize,
	}
	candidates := make([]tenderListCandidate, 0, len(s.procedures))
	for i := range s.procedures {
		candidates = appendTenderListCandidates(
			candidates, &s.procedures[i], request.QualificationVersion, request.Now, query,
			request.DeadlineFrom, request.DeadlineTo,
		)
	}
	tenderListSort(candidates, query.Sort, request.Now)
	result := entities.TenderListPage{Total: len(candidates)}
	start := (request.Page - 1) * request.PageSize
	if start >= len(candidates) {
		return result, nil
	}
	for _, candidate := range candidates[start:min(start+request.PageSize, len(candidates))] {
		result.Keys = append(result.Keys, entities.TenderListPageKey{
			ProcurementKey: candidate.procedure.Key, Lot: candidate.admission.LotID,
		})
		if candidate.procedure.LastSeen.After(result.UpdatedAt) {
			result.UpdatedAt = candidate.procedure.LastSeen
		}
	}
	return result, nil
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

func TestTenderReadManagerAppliesVisibilityArchiveAndSavedVerdicts(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	store := &tenderReadStore{
		procedures: []entities.ProcurementReadProcedure{
			readProcedure("admitted", now.Add(6*time.Hour), admission("", entities.QualificationAdmitted)),
			readProcedure("review", now.Add(5*time.Hour), admission("", entities.QualificationReview)),
			readProcedure("excluded", now.Add(4*time.Hour), admission("", entities.QualificationExcluded)),
			readProcedure("pending", now.Add(3*time.Hour)),
			func() entities.ProcurementReadProcedure {
				stale := readProcedure(
					"stale",
					now.Add(2*time.Hour),
					admission("lot-2", entities.QualificationExcluded),
				)
				stale.QualificationPending = true
				return stale
			}(),
			readProcedure("archived", now.Add(-30*24*time.Hour), admission("", entities.QualificationAdmitted)),
		},
		sources: []entities.ProcurementSourceReadState{
			{Source: "tektorg", UpdatedAt: now.Add(-time.Minute)},
			{Source: "clickmarket", UpdatedAt: now.Add(-2 * time.Minute), Error: "http_503"},
		},
	}
	manager := NewTenderReadManager(store, entities.ProcurementFixtureSettings{
		QualificationVersion: "qualification-v1",
		Index:                "catalog",
		MatchingPipeline:     "matching-v1",
	})

	result, err := manager.List(t.Context(), now, TenderReadQuery{Page: 1, PageSize: 100})
	require.NoError(t, err)
	require.Equal(t, 4, result.Total)
	require.ElementsMatch(t, []string{"admitted", "review", "pending", "stale"}, tenderNumbers(result.Items))
	require.Equal(t, now.Add(-time.Minute), result.UpdatedAt)
	require.Equal(t, []TenderSourceStatus{
		{Source: "tektorg", OK: true},
		{Source: "click", OK: false, Error: stringPtr("http_503")},
	}, result.Sources)

	byNumber := indexTenders(result.Items)
	require.Equal(t, intPtr(0), byNumber["admitted"].Score)
	require.Nil(t, byNumber["review"].Score)
	require.Nil(t, byNumber["pending"].Score)
	require.Equal(t, "new", byNumber["admitted"].Status)
	require.Equal(t, "new", byNumber["review"].Status)
	require.Equal(t, "processing", byNumber["pending"].Status)
	require.Equal(t, "processing", byNumber["stale"].Status)
	require.Equal(t, "review", byNumber["stale"].Admission.State)
	_, staleLot, err := tenderID(byNumber["stale"].ID)
	require.NoError(t, err)
	require.Empty(t, staleLot)
	require.Len(t, byNumber["admitted"].ScoreConditions, 5)

	withArchive, err := manager.List(t.Context(), now, TenderReadQuery{
		IncludeArchived: true,
		Page:            1,
		PageSize:        100,
	})
	require.NoError(t, err)
	require.Equal(t, 5, withArchive.Total)
	require.True(t, indexTenders(withArchive.Items)["archived"].Archived)
}

func TestTenderReadManagerFiltersThenSortsThenPages(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	first := readProcedure("2", now.Add(3*time.Hour), admission("", entities.QualificationAdmitted))
	first.Card.Title = "Бета 2"
	first.Vendors = map[string][]string{"": {"kaspersky"}}
	first.Card.InitialPrice = stringPtr("200")
	first.Card.Currency = "RUB"
	second := readProcedure("10", now.Add(2*time.Hour), admission("", entities.QualificationAdmitted))
	second.Card.Title = "Альфа 10"
	second.Vendors = map[string][]string{"": {"drweb"}}
	second.Card.InitialPrice = stringPtr("100")
	second.Card.Currency = "RUB"
	missing := readProcedure("missing", now.Add(time.Hour), admission("", entities.QualificationReview))
	missing.Card.Title = "Альфа без цены"
	store := &tenderReadStore{procedures: []entities.ProcurementReadProcedure{first, second, missing}}
	manager := NewTenderReadManager(store, entities.ProcurementFixtureSettings{})

	filtered, err := manager.List(t.Context(), now, TenderReadQuery{
		Text:     "альфа",
		Vendors:  []string{"drweb", "kaspersky"},
		Sort:     TenderSort{Key: "nmc", Direction: "desc"},
		Page:     1,
		PageSize: 1,
	})
	require.NoError(t, err)
	require.Equal(t, 1, filtered.Total)
	require.Equal(t, "10", filtered.Items[0].Listings[0].Number)

	for _, direction := range []string{"asc", "desc"} {
		sorted, sortErr := manager.List(t.Context(), now, TenderReadQuery{
			Sort: TenderSort{Key: "nmc", Direction: direction}, Page: 1, PageSize: 100,
		})
		require.NoError(t, sortErr)
		require.Equal(t, "missing", sorted.Items[len(sorted.Items)-1].Listings[0].Number)
	}

	all, err := manager.List(t.Context(), now, TenderReadQuery{
		Sort: TenderSort{Key: "title", Direction: "asc"}, Page: 1, PageSize: 10_000,
	})
	require.NoError(t, err)
	require.Equal(t, []string{"10", "missing", "2"}, tenderNumbers(all.Items))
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
	store := &tenderReadStore{procedures: []entities.ProcurementReadProcedure{procedure}}
	manager := NewTenderReadManager(
		store,
		entities.ProcurementFixtureSettings{QualificationVersion: "qualification-v1"},
	)

	result, err := manager.List(t.Context(), now, TenderReadQuery{Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, []string{"lot-a", "lot-b"}, tenderLots(t, result.Items))

	procedure.Card.Lots = procedure.Card.Lots[:1]
	store.procedures = []entities.ProcurementReadProcedure{procedure}
	result, err = manager.List(t.Context(), now, TenderReadQuery{Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, []string{"lot-a"}, tenderLots(t, result.Items))

	procedure.Card.Lots = append(procedure.Card.Lots, entities.ProcurementLot{ID: "lot-b", Number: "2", Subject: "B"})
	procedure.SeparateLots = false
	store.procedures = []entities.ProcurementReadProcedure{procedure}
	result, err = manager.List(t.Context(), now, TenderReadQuery{Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, []string{""}, tenderLots(t, result.Items))
}

func TestTenderStringSortMatchesRussianIntlOrdering(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	cyrillic := readProcedure("cyrillic", now.Add(time.Hour), admission("", entities.QualificationAdmitted))
	cyrillic.Card.Title = "Общий софт"
	latin := readProcedure("latin", now.Add(time.Hour), admission("", entities.QualificationAdmitted))
	latin.Card.Title = "Shared software"
	manager := NewTenderReadManager(&tenderReadStore{procedures: []entities.ProcurementReadProcedure{latin, cyrillic}},
		entities.ProcurementFixtureSettings{QualificationVersion: "qualification-v1"})

	ascending, err := manager.List(t.Context(), now, TenderReadQuery{
		Sort: TenderSort{Key: "title", Direction: "asc"}, Page: 1, PageSize: 10,
	})
	require.NoError(t, err)
	require.Equal(t, []string{"cyrillic", "latin"}, tenderNumbers(ascending.Items))
	descending, err := manager.List(t.Context(), now, TenderReadQuery{
		Sort: TenderSort{Key: "title", Direction: "desc"}, Page: 1, PageSize: 10,
	})
	require.NoError(t, err)
	require.Equal(t, []string{"latin", "cyrillic"}, tenderNumbers(descending.Items))

	collator := collate.New(language.Russian, collate.Loose, collate.Numeric)
	require.Negative(t, compareRussian(collator, "2 Альфа", "10 Альфа"))
	require.Zero(t, compareRussian(collator, "Елка 2", "Ёлка 2"))
	require.Negative(t, compareRussian(collator, "Ёлка 2", "Елка 10"))
}

func TestTenderReadManagerUsesMoscowDateBounds(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	store := &tenderReadStore{procedures: []entities.ProcurementReadProcedure{
		readProcedure(
			"before",
			time.Date(2026, 11, 30, 20, 59, 59, 0, time.UTC),
			admission("", entities.QualificationAdmitted),
		),
		readProcedure(
			"start",
			time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC),
			admission("", entities.QualificationAdmitted),
		),
		readProcedure(
			"end",
			time.Date(2026, 12, 1, 20, 59, 59, 999_000_000, time.UTC),
			admission("", entities.QualificationAdmitted),
		),
		readProcedure(
			"after",
			time.Date(2026, 12, 1, 21, 0, 0, 0, time.UTC),
			admission("", entities.QualificationAdmitted),
		),
	}}
	manager := NewTenderReadManager(store, entities.ProcurementFixtureSettings{})

	result, err := manager.List(t.Context(), now, TenderReadQuery{
		DeadlineFrom: stringPtr("2026-12-01"), DeadlineTo: stringPtr("2026-12-01"), Page: 1, PageSize: 100,
	})
	require.NoError(t, err)
	require.Equal(t, []string{"start", "end"}, tenderNumbers(result.Items))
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

func TestTenderReadManagerPagesTenThousandAfterFullSort(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	procedures := make([]entities.ProcurementReadProcedure, 10_001)
	for i := range procedures {
		procedures[i] = readProcedure(
			fmt.Sprintf("%05d", 10_000-i),
			now.Add(24*time.Hour),
			admission("", entities.QualificationAdmitted),
		)
	}
	manager := NewTenderReadManager(&tenderReadStore{procedures: procedures},
		entities.ProcurementFixtureSettings{QualificationVersion: "qualification-v1"})

	result, err := manager.List(t.Context(), now, TenderReadQuery{
		Sort: managerSort("title", "asc"), Page: 1, PageSize: 10_000,
	})
	require.NoError(t, err)
	require.Equal(t, 10_001, result.Total)
	require.Len(t, result.Items, 10_000)
	require.Equal(t, "00000", result.Items[0].Listings[0].Number)
	require.Equal(t, "09999", result.Items[len(result.Items)-1].Listings[0].Number)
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

func tenderNumbers(items []TenderSummary) []string {
	numbers := make([]string, len(items))
	for i := range items {
		numbers[i] = items[i].Listings[0].Number
	}
	return numbers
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

func indexTenders(items []TenderSummary) map[string]TenderSummary {
	result := make(map[string]TenderSummary, len(items))
	for _, item := range items {
		result[item.Listings[0].Number] = item
	}
	return result
}

func marshalRead(t *testing.T, value any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return data
}

func intPtr(value int) *int { return &value }

func managerSort(key, direction string) TenderSort {
	return TenderSort{Key: key, Direction: direction}
}

func boolPtr(value bool) *bool { return &value }

func scoreVerdicts(conditions []TenderScoreCondition) []string {
	result := make([]string, len(conditions))
	for i := range conditions {
		result[i] = conditions[i].Verdict
	}
	return result
}
