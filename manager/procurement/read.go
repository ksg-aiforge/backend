//nolint:goconst // Frontend wire values intentionally stay visible beside their mapping rules.
package procurement

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
)

const (
	defaultTenderPageSize = 50
	maxTenderPageSize     = 10_000
	archiveAge            = 30 * 24 * time.Hour
)

var errInvalidTenderID = errors.New("invalid tender ID")

// TenderReadStore exposes the batch projections needed by the public read API.
type TenderReadStore interface {
	RunInReadTx(context.Context, func(context.Context) error) error
	ReadTenderProcedures(
		context.Context,
		entities.ProcurementFixtureSettings,
		time.Time,
	) ([]entities.ProcurementReadProcedure, error)
	ReadTenderProcedure(
		context.Context,
		entities.ProcurementKey,
		entities.ProcurementFixtureSettings,
		time.Time,
	) (entities.ProcurementReadProcedure, bool, error)
	ReadTenderListProcedures(
		context.Context,
		entities.ProcurementFixtureSettings,
		time.Time,
	) ([]entities.ProcurementReadProcedure, error)
	ReadTenderSourceStates(context.Context) ([]entities.ProcurementSourceReadState, error)
	IndexGeneration(context.Context, string) (string, error)
	MatchRows(context.Context, entities.MatchKey) ([]entities.MatchState, error)
}

type TenderSort struct {
	Key       string
	Direction string
}

// TenderReadQuery is the validated list query owned by the manager layer.
type TenderReadQuery struct {
	Text            string
	Sources         []string
	Statuses        []string
	Scores          []string
	Vendors         []string
	DeadlineFrom    *string
	DeadlineTo      *string
	NMCMin          *float64
	NMCMax          *float64
	IncludeArchived bool
	Sort            TenderSort
	Page            int
	PageSize        int
}

type TenderReadResult struct {
	Items     []TenderSummary
	Total     int
	UpdatedAt time.Time
	Sources   []TenderSourceStatus
	Now       time.Time
}

type TenderSourceStatus struct {
	Source string  `json:"source"`
	OK     bool    `json:"ok"`
	Error  *string `json:"error,omitempty"`
}

type TenderListing struct {
	Source string `json:"source"`
	Number string `json:"number"`
	URL    string `json:"url"`
}

type TenderCustomer struct {
	Name   string  `json:"name"`
	INN    *string `json:"inn,omitempty"`
	Region *string `json:"region,omitempty"`
}

type TenderNMC struct {
	AmountRub *float64 `json:"amountRub"`
	State     string   `json:"state"`
	VAT       string   `json:"vat"`
}

type TenderDecision struct {
	Value  string    `json:"value"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
	By     string    `json:"by"`
}

type TenderAdmission struct {
	State      string                     `json:"state"`
	Reason     string                     `json:"reason"`
	Conditions []TenderAdmissionCondition `json:"conditions"`
}

type TenderAdmissionCondition struct {
	Code    string `json:"code"`
	Verdict string `json:"verdict"`
	Note    string `json:"note,omitempty"`
}

type TenderScoreCondition struct {
	Code    string `json:"code"`
	Verdict string `json:"verdict"`
	Note    string `json:"note,omitempty"`
}

type TenderPayment struct {
	Kind  string  `json:"kind"`
	Days  *int    `json:"days"`
	Basis *string `json:"basis,omitempty"`
}

type TenderSummary struct {
	ID                   string                 `json:"id"`
	Listings             []TenderListing        `json:"listings"`
	Title                string                 `json:"title"`
	Customer             TenderCustomer         `json:"customer"`
	NMC                  TenderNMC              `json:"nmc"`
	PublishedAt          time.Time              `json:"publishedAt"`
	DeadlineAt           time.Time              `json:"deadlineAt"`
	DeadlineTZVerified   bool                   `json:"deadlineTzVerified"`
	MayExtend            bool                   `json:"mayExtend"`
	Status               string                 `json:"status"`
	Archived             bool                   `json:"archived"`
	Decision             *TenderDecision        `json:"decision"`
	Admission            TenderAdmission        `json:"admission"`
	Score                *int                   `json:"score"`
	ScoreConditions      []TenderScoreCondition `json:"scoreConditions"`
	ScoreExplanation     string                 `json:"scoreExplanation"`
	Payment              TenderPayment          `json:"payment"`
	LotNumber            *string                `json:"lotNumber"`
	OfferValidityDays    *int                   `json:"offerValidityDays"`
	RequiredDeliveryDays *int                   `json:"requiredDeliveryDays"`
	QuotePrep            string                 `json:"quotePrep"`
	Recommendation       string                 `json:"recommendation"`
	Risks                []string               `json:"risks"`
	Vendors              []string               `json:"vendors"`
	PaymentTerms         *string                `json:"paymentTerms"`
	ContractFormat       string                 `json:"contractFormat"`
	HasTechSpec          *bool                  `json:"hasTechSpec"`
	SMBOnly              *bool                  `json:"smbOnly"`
	SimplifiedSubmission *bool                  `json:"simplifiedSubmission"`
	CommentsCount        int                    `json:"commentsCount"`
	OfferRub             *float64               `json:"offerRub"`
}

type TenderItem struct {
	Name         string              `json:"name"`
	Qty          float64             `json:"qty"`
	Unit         string              `json:"unit"`
	CatalogMatch *TenderCatalogMatch `json:"catalogMatch,omitempty"`
}

type TenderCatalogMatch struct {
	SKU      string  `json:"sku"`
	Name     string  `json:"name"`
	PriceRub float64 `json:"priceRub"`
}

type TenderFile struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type TenderProposalRow struct {
	ID       string  `json:"id"`
	SKU      string  `json:"sku"`
	Name     string  `json:"name"`
	Qty      float64 `json:"qty"`
	PriceRub float64 `json:"priceRub"`
	VATRate  int     `json:"vatRate"`
}

type TenderProposalDraft struct {
	Rows         []TenderProposalRow `json:"rows"`
	Payment      *string             `json:"payment"`
	DeliveryDate *string             `json:"deliveryDate"`
	ValidUntil   *string             `json:"validUntil"`
}

type TenderSavedProposal struct {
	TenderProposalDraft

	SavedAt time.Time `json:"savedAt"`
}

type TenderProposal struct {
	System TenderProposalDraft  `json:"system"`
	Saved  *TenderSavedProposal `json:"saved"`
}

type TenderFeedEntry struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	AuthorName string     `json:"authorName"`
	CreatedAt  time.Time  `json:"createdAt"`
	EditedAt   *time.Time `json:"editedAt,omitempty"`
	Text       string     `json:"text"`
	FromStatus *string    `json:"fromStatus,omitempty"`
	ToStatus   *string    `json:"toStatus,omitempty"`
}

type TenderDetail struct {
	TenderSummary

	Items           []TenderItem      `json:"items"`
	Files           []TenderFile      `json:"files"`
	Proposal        TenderProposal    `json:"proposal"`
	Comments        []TenderFeedEntry `json:"comments"`
	DecisionHistory []TenderDecision  `json:"decisionHistory"`
	Now             time.Time         `json:"now"`
}

type TenderReadManager struct {
	store    TenderReadStore
	settings entities.ProcurementFixtureSettings
}

func NewTenderReadManager(
	store TenderReadStore,
	settings entities.ProcurementFixtureSettings,
) *TenderReadManager {

	return &TenderReadManager{store: store, settings: settings}
}

//nolint:gocognit // The list pipeline deliberately keeps snapshot, filter, sort, and page sequencing together.
func (m *TenderReadManager) List(
	ctx context.Context,
	now time.Time,
	query TenderReadQuery,
) (TenderReadResult, error) {

	now = now.UTC()
	query.normalize()
	from, to, err := tenderDateBounds(query.DeadlineFrom, query.DeadlineTo)
	if err != nil {
		return TenderReadResult{}, err
	}
	var procedures []entities.ProcurementReadProcedure
	var states []entities.ProcurementSourceReadState
	err = m.store.RunInReadTx(ctx, func(txCtx context.Context) error {
		procedures, err = m.store.ReadTenderListProcedures(txCtx, m.settings, now)
		if err != nil {
			return fmt.Errorf("reading tender procedures: %w", err)
		}
		states, err = m.store.ReadTenderSourceStates(txCtx)
		if err != nil {
			return fmt.Errorf("reading tender source states: %w", err)
		}
		return nil
	})
	if err != nil {
		return TenderReadResult{}, err
	}

	items := make([]TenderSummary, 0, len(procedures))
	updatedAt := time.Time{}
	for _, procedure := range procedures {
		if procedure.LastSeen.After(updatedAt) {
			updatedAt = procedure.LastSeen
		}
		for _, item := range tenderSummaries(procedure, m.settings.QualificationVersion, now) {
			if tenderMatches(item, query, from, to) {
				items = append(items, item)
			}
		}
	}
	tenderSort(items, query.Sort, now)
	total := len(items)
	start := (query.Page - 1) * query.PageSize
	if start >= total {
		items = []TenderSummary{}
	} else {
		items = items[start:min(start+query.PageSize, total)]
	}
	sources := make([]TenderSourceStatus, 0, len(states))
	for _, state := range states {
		status := TenderSourceStatus{Source: fixtureSource(state.Source), OK: state.Error == ""}
		if state.Error != "" {
			status.Error = &state.Error
		}
		sources = append(sources, status)
		if state.UpdatedAt.After(updatedAt) {
			updatedAt = state.UpdatedAt
		}
	}
	return TenderReadResult{
		Items: items, Total: total, UpdatedAt: updatedAt.UTC(), Sources: sources, Now: now,
	}, nil
}

//nolint:gocognit // A detail read keeps version selection and matching in one read transaction.
func (m *TenderReadManager) Get(
	ctx context.Context,
	now time.Time,
	id string,
) (TenderDetail, bool, error) {

	key, lot, err := tenderID(id)
	if err != nil {
		//nolint:nilerr // Malformed public identifiers are indistinguishable from missing resources.
		return TenderDetail{}, false, nil
	}
	now = now.UTC()
	var procedure entities.ProcurementReadProcedure
	var found bool
	var rows []entities.MatchState
	err = m.store.RunInReadTx(ctx, func(txCtx context.Context) error {
		procedure, found, err = m.store.ReadTenderProcedure(txCtx, key, m.settings, now)
		if err != nil || !found {
			return err
		}
		version, scope := "", ""
		if m.settings.Index != "" && m.settings.MatchingPipeline != "" &&
			m.settings.QualificationVersion != "" && procedure.InputVersion != "" {

			generation, generationErr := m.store.IndexGeneration(txCtx, m.settings.Index)
			if generationErr != nil {
				return fmt.Errorf("reading matching index generation: %w", generationErr)
			}
			if generation != "" {
				version = matching.Digest(
					procedure.InputVersion,
					m.settings.QualificationVersion,
					generation,
					m.settings.MatchingPipeline,
				)
				scope = matching.Digest(m.settings.MatchingPipeline, m.settings.QualificationVersion, generation)
			}
		} else {
			projection := procedure.Match[lot]
			version, scope = projection.Version, projection.Scope
		}
		if version == "" {
			return nil
		}
		rows, err = m.store.MatchRows(txCtx, entities.MatchKey{
			ProcurementKey: key, Lot: lot, Version: version, Scope: scope,
		})
		return err
	})
	if err != nil {
		return TenderDetail{}, false, fmt.Errorf("reading tender detail: %w", err)
	}
	if !found {
		return TenderDetail{}, false, nil
	}

	summary, ok := tenderSummaryForLot(procedure, m.settings.QualificationVersion, lot, now)
	if !ok {
		return TenderDetail{}, false, nil
	}
	match := MatchingResult{State: "not_started", Items: []MatchedItem{}}
	if summary.Status != "processing" && len(rows) > 0 {
		admission := admissionForLot(procedure.Admissions, lot)
		match, err = assembleMatch(rows, qualification.MatchingCeiling(fixtureUnit(procedure.Card, lot), admission))
		if err != nil {
			return TenderDetail{}, false, fmt.Errorf("assembling saved matching result: %w", err)
		}
	}
	if summary.Status != "processing" && len(rows) > 0 {
		summary.QuotePrep = match.State
	}
	items := tenderItems(fixtureUnit(procedure.Card, lot), lot, match)
	proposal, err := tenderProposal(id, summary.Payment, match)
	if err != nil {
		return TenderDetail{}, false, err
	}
	return TenderDetail{
		TenderSummary:   summary,
		Items:           items,
		Files:           tenderFiles(procedure.Card, lot),
		Proposal:        proposal,
		Comments:        []TenderFeedEntry{},
		DecisionHistory: []TenderDecision{},
		Now:             now,
	}, true, nil
}

func (q *TenderReadQuery) normalize() {
	if q.Page < 1 {
		q.Page = 1
	}
	if q.PageSize < 1 {
		q.PageSize = defaultTenderPageSize
	}
	if q.PageSize > maxTenderPageSize {
		q.PageSize = maxTenderPageSize
	}
}

func tenderSummaries(
	procedure entities.ProcurementReadProcedure,
	qualificationVersion string,
	now time.Time,
) []TenderSummary {

	if procedure.Card.Status != entities.ProcurementStatusOpen &&
		procedure.Card.Status != entities.ProcurementStatusUnknown {

		return nil
	}
	if procedure.Card.Deadline == nil {
		return nil
	}
	admissions := procedure.Admissions
	if tenderProcedurePending(procedure, qualificationVersion) {
		admissions = tenderPendingAdmissions(procedure)
	} else if len(admissions) == 0 {
		admissions = []entities.QualificationAdmission{{
			State: entities.QualificationReview, Reason: "Анализ ещё выполняется",
			EvaluationState: entities.QualificationEvaluationPending,
			Conditions:      pendingAdmissionConditions(),
		}}
	}
	items := make([]TenderSummary, 0, len(admissions))
	for _, admission := range admissions {
		pending := procedure.QualificationPending || procedure.CardChanged || procedure.CardUnavailable ||
			(qualificationVersion != "" && procedure.QualificationVersion != qualificationVersion) ||
			admission.EvaluationState == entities.QualificationEvaluationPending
		if admission.State == entities.QualificationExcluded && !pending {
			continue
		}
		item, ok := makeTenderSummary(procedure, qualificationVersion, admission, now)
		if ok {
			items = append(items, item)
		}
	}
	return items
}

func tenderSummaryForLot(
	procedure entities.ProcurementReadProcedure,
	qualificationVersion string,
	lot string,
	now time.Time,
) (TenderSummary, bool) {

	for _, item := range tenderSummaries(procedure, qualificationVersion, now) {
		key, itemLot, err := tenderID(item.ID)
		if err == nil && key == procedure.Key && itemLot == lot {
			return item, true
		}
	}
	return TenderSummary{}, false
}

func makeTenderSummary(
	procedure entities.ProcurementReadProcedure,
	qualificationVersion string,
	admission entities.QualificationAdmission,
	now time.Time,
) (TenderSummary, bool) {

	card := fixtureUnit(procedure.Card, admission.LotID)
	if card.Deadline == nil {
		return TenderSummary{}, false
	}
	pending := tenderQualificationPending(procedure, qualificationVersion, admission)
	effectiveAdmission := admission
	status := "new"
	if pending {
		status = "processing"
		effectiveAdmission = entities.QualificationAdmission{
			State:      entities.QualificationReview,
			Reason:     "Анализ ещё выполняется",
			Conditions: pendingAdmissionConditions(),
		}
	}
	viewAdmission := tenderAdmission(effectiveAdmission)
	nmc := fixtureNMC(card, effectiveAdmission)
	facts := procedure.Facts[admission.LotID]
	if facts.PaymentKind == "" {
		facts.PaymentKind = "unknown"
	}
	if facts.ContractFormat == "" || facts.ContractFormat == "unknown" {
		facts.ContractFormat = tenderContractFormat(card)
	}
	deadlineTZVerified := tenderDeadlineTZVerified(procedure.Key.Source)
	conditions := tenderScoreConditions(facts, deadlineTZVerified, *card.Deadline, now)
	var score *int
	if !pending && admission.State == entities.QualificationAdmitted {
		value := 0
		for _, condition := range conditions {
			if condition.Verdict == "yes" {
				value++
			}
		}
		score = &value
	}
	recommendation := "check"
	if score != nil && *score >= 4 {
		recommendation = "submit"
	}
	customer := fixtureCustomer(procedure.Card, admission.LotID)
	var inn *string
	if customer.INN != "" {
		inn = &customer.INN
	}
	deadline := card.Deadline.UTC()
	item := TenderSummary{
		ID: fixtureID(procedure.Key, admission.LotID),
		Listings: []TenderListing{{
			Source: fixtureSource(procedure.Key.Source), Number: card.Number, URL: fixtureURL(card),
		}},
		Title:              fixtureTitle(procedure.Card, admission.LotID),
		Customer:           TenderCustomer{Name: customer.Name, INN: inn},
		NMC:                TenderNMC(nmc),
		PublishedAt:        fixturePublishedAt(card, procedure.LastSeen),
		DeadlineAt:         deadline,
		DeadlineTZVerified: deadlineTZVerified,
		MayExtend:          false,
		Status:             status,
		Archived:           !deadline.Add(archiveAge).After(now),
		Decision:           nil,
		Admission:          viewAdmission,
		Score:              score,
		ScoreConditions:    conditions,
		Payment: TenderPayment{
			Kind: facts.PaymentKind, Days: facts.PaymentDays, Basis: facts.PaymentTerms,
		},
		LotNumber:            fixtureLotNumber(procedure.Card, admission.LotID),
		OfferValidityDays:    facts.OfferValidityDays,
		RequiredDeliveryDays: facts.RequiredDeliveryDays,
		QuotePrep:            tenderQuotePrepForAdmission(procedure, effectiveAdmission, pending, card),
		Recommendation:       recommendation,
		Vendors:              tenderVendors(procedure.Vendors[admission.LotID]),
		PaymentTerms:         facts.PaymentTerms,
		ContractFormat:       facts.ContractFormat,
		HasTechSpec:          facts.HasTechSpec,
		SMBOnly:              fixtureSMBOnly(card),
		SimplifiedSubmission: admissionConditionBool(effectiveAdmission, entities.QualificationSubmission),
		CommentsCount:        0,
		OfferRub:             nil,
	}
	item.ScoreExplanation = tenderScoreExplanation(item, now)
	item.Risks = tenderRisks(item, now)
	if !pending && item.QuotePrep == "draft" && procedure.Match[admission.LotID].CatalogVATUnconfirmed {
		item.Risks = append(item.Risks, "НДС цены каталога не подтверждён")
	}
	return item, true
}

func pendingAdmissionConditions() []entities.QualificationCheck {
	conditions := make([]entities.QualificationCheck, 0, 4)
	for _, code := range []string{
		entities.QualificationSoftware,
		entities.QualificationNMC,
		entities.QualificationSubmission,
		entities.QualificationSMB,
	} {
		conditions = append(conditions, entities.QualificationCheck{
			Code: code, Verdict: entities.QualificationUnknown, Note: "Проверка ещё выполняется",
		})
	}
	return conditions
}

func tenderQualificationPending(
	procedure entities.ProcurementReadProcedure,
	qualificationVersion string,
	admission entities.QualificationAdmission,
) bool {

	return tenderProcedurePending(procedure, qualificationVersion) ||
		admission.EvaluationState == entities.QualificationEvaluationPending
}

func tenderProcedurePending(
	procedure entities.ProcurementReadProcedure,
	qualificationVersion string,
) bool {

	return procedure.QualificationPending || procedure.CardChanged || procedure.CardUnavailable ||
		(qualificationVersion != "" && procedure.QualificationVersion != qualificationVersion)
}

func tenderPendingAdmissions(procedure entities.ProcurementReadProcedure) []entities.QualificationAdmission {
	newAdmission := func(lot string) entities.QualificationAdmission {
		return entities.QualificationAdmission{
			LotID: lot, State: entities.QualificationReview, Reason: "Анализ ещё выполняется",
			EvaluationState: entities.QualificationEvaluationPending,
			Conditions:      pendingAdmissionConditions(),
		}
	}
	units := qualification.AdmissionLotIDs(procedure.Card, procedure.SeparateLots)
	result := make([]entities.QualificationAdmission, 0, len(units))
	for _, lot := range units {
		result = append(result, newAdmission(lot))
	}
	return result
}

func tenderQuotePrepForAdmission(
	procedure entities.ProcurementReadProcedure,
	admission entities.QualificationAdmission,
	pending bool,
	card entities.ProcurementCard,
) string {

	if pending {
		return "not_started"
	}
	return tenderQuotePrep(procedure.Match[admission.LotID], card, admission)
}

func tenderAdmission(admission entities.QualificationAdmission) TenderAdmission {
	conditions := make([]TenderAdmissionCondition, 0, len(admission.Conditions))
	for _, condition := range admission.Conditions {
		conditions = append(conditions, TenderAdmissionCondition{
			Code: condition.Code, Verdict: string(condition.Verdict), Note: condition.Note,
		})
	}
	return TenderAdmission{State: string(admission.State), Reason: admission.Reason, Conditions: conditions}
}

func admissionConditionBool(admission entities.QualificationAdmission, code string) *bool {
	for _, condition := range admission.Conditions {
		if condition.Code != code {
			continue
		}
		switch condition.Verdict {
		case entities.QualificationYes:
			value := true
			return &value
		case entities.QualificationNo:
			value := false
			return &value
		case entities.QualificationUnknown:
			return nil
		}
	}
	return nil
}

func tenderScoreConditions(
	facts entities.ProcurementReadFacts,
	deadlineTZVerified bool,
	deadline time.Time,
	now time.Time,
) []TenderScoreCondition {

	paymentVerdict := "unknown"
	switch facts.PaymentKind {
	case "prepay":
		paymentVerdict = "yes"
	case "postpay":
		paymentVerdict = "no"
	}
	paymentNote := "Условия оплаты не определены"
	switch facts.PaymentKind {
	case "prepay":
		paymentNote = "Предоплата"
	case "postpay":
		paymentNote = "Постоплата"
	case "mixed":
		paymentNote = "Смешанная оплата"
	}
	if facts.PaymentDays != nil && (facts.PaymentKind == "prepay" || facts.PaymentKind == "postpay") {
		paymentNote += fmt.Sprintf(", срок %d дн.", *facts.PaymentDays)
	}
	contractVerdict := "unknown"
	contractNote := "Формат договора не определён"
	switch facts.ContractFormat {
	case "by_invoice":
		contractVerdict, contractNote = "yes", "Можно работать по счёту"
	case "supplier_template":
		contractVerdict, contractNote = "no", "Договор по нашему шаблону"
	case "customer_template":
		contractVerdict, contractNote = "no", "Договор по шаблону заказчика"
	}
	specVerdict, specNote := "unknown", "Документы не проверены"
	if facts.HasTechSpec != nil {
		if *facts.HasTechSpec {
			specVerdict, specNote = "no", "К закупке приложено ТЗ"
		} else {
			specVerdict, specNote = "yes", "Вложенного ТЗ нет"
		}
	}
	submitVerdict, submitNote := tenderSubmitScore(deadlineTZVerified, deadline, now)
	deliveryVerdict, deliveryNote := "unknown", "Срок поставки не подтверждён"
	if facts.RequiredDeliveryDays != nil && facts.DeliveryDaysConfirmed != nil {
		if *facts.DeliveryDaysConfirmed <= *facts.RequiredDeliveryDays {
			deliveryVerdict = "yes"
			deliveryNote = fmt.Sprintf(
				"Поставим за %d дн., требуется до %d",
				*facts.DeliveryDaysConfirmed,
				*facts.RequiredDeliveryDays,
			)
		} else {
			deliveryVerdict = "no"
			deliveryNote = fmt.Sprintf(
				"Поставка за %d дн. не укладывается в %d",
				*facts.DeliveryDaysConfirmed,
				*facts.RequiredDeliveryDays,
			)
		}
	}
	return []TenderScoreCondition{
		{Code: "prepayment", Verdict: paymentVerdict, Note: paymentNote},
		{Code: "by_invoice", Verdict: contractVerdict, Note: contractNote},
		{Code: "no_attached_spec", Verdict: specVerdict, Note: specNote},
		{Code: "time_to_submit", Verdict: submitVerdict, Note: submitNote},
		{Code: "time_to_deliver", Verdict: deliveryVerdict, Note: deliveryNote},
	}
}

func tenderSubmitScore(verified bool, deadline, now time.Time) (string, string) {
	if !verified {
		return "unknown", "Часовой пояс срока не подтверждён"
	}
	if deadline.Sub(now) >= 3*time.Hour {
		return "yes", "На подготовку хватает времени"
	}
	if deadline.Before(now) {
		return "no", "Срок подачи истёк"
	}
	return "no", "Запаса на подготовку и проверку не хватает"
}

func tenderScoreExplanation(item TenderSummary, now time.Time) string {
	if item.Score == nil {
		return "Балл не считается. " + item.Admission.Reason + "."
	}
	payment := "Условия оплаты не определены."
	switch item.Payment.Kind {
	case "prepay":
		payment = "Предоплата"
	case "postpay":
		payment = "Постоплата"
	case "mixed":
		payment = "Смешанная оплата."
	}
	if item.Payment.Days != nil && (item.Payment.Kind == "prepay" || item.Payment.Kind == "postpay") {
		payment += ", срок " + tenderDaysWord(*item.Payment.Days) + "."
	} else if !strings.HasSuffix(payment, ".") {
		payment += "."
	}
	when := tenderDeadlineWord(item.DeadlineAt, now) + " в " + tenderMoscowClock(item.DeadlineAt) + " МСК"
	submit := "Подача " + when + ", пояс срока не подтверждён."
	switch tenderConditionVerdict(item.ScoreConditions, "time_to_submit") {
	case "yes":
		submit = "Подача " + when + ", на подготовку хватает времени."
	case "no":
		submit = "Подача " + when + ", на подготовку времени не хватает."
	}
	parts := []string{"формат договора не определён", "ТЗ не проверено", "срок поставки не подтверждён"}
	switch tenderConditionVerdict(item.ScoreConditions, "by_invoice") {
	case "yes":
		parts[0] = "по счёту"
	case "no":
		parts[0] = "нужен договор"
	}
	switch tenderConditionVerdict(item.ScoreConditions, "no_attached_spec") {
	case "yes":
		parts[1] = "без вложенного ТЗ"
	case "no":
		parts[1] = "есть вложенное ТЗ"
	}
	switch tenderConditionVerdict(item.ScoreConditions, "time_to_deliver") {
	case "yes":
		parts[2] = "срок поставки подтверждён"
	case "no":
		parts[2] = "срок поставки не укладывается"
	}
	return fmt.Sprintf("%d/5. %s %s %s.", *item.Score, payment, submit, strings.Join(parts, ", "))
}

func tenderRisks(item TenderSummary, now time.Time) []string {
	risks := []string{}
	if item.DeadlineAt.Before(now) {
		risks = append(risks, "Срок подачи истёк")
	} else if tenderConditionVerdict(item.ScoreConditions, "time_to_submit") == "no" {
		risks = append(risks, "Сжатый срок подачи")
	}
	if !item.DeadlineTZVerified {
		risks = append(risks, "Часовой пояс срока не подтверждён")
	}
	if item.NMC.State == "absent" {
		risks = append(risks, "НМЦ не указана")
	}
	if item.NMC.State == "unverified" {
		risks = append(risks, "НМЦ не подтверждена")
	}
	if item.Payment.Kind == "postpay" && item.Payment.Days != nil && *item.Payment.Days > 7 {
		risks = append(risks, fmt.Sprintf("Отсрочка платежа %d дн.", *item.Payment.Days))
	}
	if item.HasTechSpec != nil && *item.HasTechSpec {
		risks = append(risks, "Вложенное ТЗ")
	}
	if item.ContractFormat == "customer_template" {
		risks = append(risks, "Договор по шаблону заказчика")
	}
	if tenderConditionVerdict(item.ScoreConditions, "time_to_deliver") == "no" {
		risks = append(risks, "Срок поставки не укладывается в требование")
	}
	if item.LotNumber != nil {
		risks = append(risks, "Лот "+*item.LotNumber+": допуск и КП считаются по лоту")
	}
	if item.Admission.State == "review" {
		risks = append(risks, "Допуск требует проверки менеджера")
	}
	return risks
}

func tenderDeadlineTZVerified(source string) bool {
	_ = source
	return false
}

func tenderContractFormat(card entities.ProcurementCard) string {
	customerTemplate, supplierTemplate, byInvoice := false, false, false
	for key, value := range card.Properties {
		text := strings.ToLower(strings.ReplaceAll(key+" "+value, "ё", "е"))
		customerTemplate = customerTemplate || strings.Contains(text, "договор") &&
			(strings.Contains(text, "заказчик") || strings.Contains(text, "покупател"))
		supplierTemplate = supplierTemplate || strings.Contains(text, "договор") &&
			(strings.Contains(text, "поставщик") || strings.Contains(text, "наш шаблон"))
		byInvoice = byInvoice || strings.Contains(text, "по счет") ||
			(strings.Contains(text, "счет") && strings.Contains(text, "без договор"))
	}
	switch {
	case customerTemplate:
		return "customer_template"
	case supplierTemplate:
		return "supplier_template"
	case byInvoice:
		return "by_invoice"
	default:
		return "unknown"
	}
}

func tenderQuotePrep(
	match entities.ProcurementReadMatch,
	card entities.ProcurementCard,
	admission entities.QualificationAdmission,
) string {

	if !match.Present {
		return "not_started"
	}
	if !match.Ready {
		return "needs_data"
	}
	total, ok := new(big.Rat).SetString(match.DraftTotal)
	if !ok {
		return "needs_data"
	}
	ceiling := qualification.MatchingCeiling(card, admission)
	if ceiling == nil {
		return "draft"
	}
	nmc, ok := new(big.Rat).SetString(strings.ReplaceAll(strings.Join(strings.Fields(*ceiling), ""), ",", "."))
	if !ok || total.Cmp(nmc) > 0 {
		return "needs_data"
	}
	return "draft"
}

func tenderVendors(values []string) []string {
	known := map[string]struct{}{
		"astra_rusbitech": {}, "contentai": {}, "cryptopro": {}, "cyberprotect": {}, "drweb": {},
		"kaspersky": {}, "pro32": {}, "usergate": {}, "yandex": {}, "basalt_spo": {},
		"positive_technologies": {}, "redsoft": {}, "other": {},
	}
	result := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := known[value]; !ok {
			value = "other"
		}
		if !containsString(result, value) {
			result = append(result, value)
		}
	}
	return result
}

func tenderConditionVerdict(conditions []TenderScoreCondition, code string) string {
	for _, condition := range conditions {
		if condition.Code == code {
			return condition.Verdict
		}
	}
	return "unknown"
}

func tenderDaysWord(days int) string {
	last, lastTwo := days%10, days%100
	word := "дней"
	if last == 1 && lastTwo != 11 {
		word = "день"
	} else if last >= 2 && last <= 4 && (lastTwo < 12 || lastTwo > 14) {
		word = "дня"
	}
	return fmt.Sprintf("%d %s", days, word)
}

func tenderDeadlineWord(deadline, now time.Time) string {
	moscow := time.FixedZone("MSK", 3*60*60)
	deadlineDate := deadline.In(moscow).Format("2006-01-02")
	today := now.In(moscow).Format("2006-01-02")
	tomorrow := now.Add(24 * time.Hour).In(moscow).Format("2006-01-02")
	if deadlineDate == today {
		return "сегодня"
	}
	if deadlineDate == tomorrow {
		return "завтра"
	}
	return deadline.In(moscow).Format("02.01.2006")
}

func tenderMoscowClock(value time.Time) string {
	return value.In(time.FixedZone("MSK", 3*60*60)).Format("15:04")
}

//nolint:gocognit // The predicate mirrors the frontend's flat filter contract field by field.
func tenderMatches(
	item TenderSummary,
	query TenderReadQuery,
	deadlineFrom *time.Time,
	deadlineTo *time.Time,
) bool {

	needle := strings.ToLower(strings.TrimSpace(query.Text))
	if needle != "" {
		haystack := []string{item.Title, item.Customer.Name}
		for _, listing := range item.Listings {
			haystack = append(haystack, listing.Number)
		}
		if !strings.Contains(strings.ToLower(strings.Join(haystack, " ")), needle) {
			return false
		}
	}
	if len(query.Sources) > 0 && !containsListingSource(item.Listings, query.Sources) {
		return false
	}
	if len(query.Statuses) > 0 && !containsString(query.Statuses, item.Status) {
		return false
	}
	if item.Archived && !query.IncludeArchived {
		return false
	}
	if deadlineFrom != nil && item.DeadlineAt.Before(*deadlineFrom) {
		return false
	}
	if deadlineTo != nil && item.DeadlineAt.After(*deadlineTo) {
		return false
	}
	if query.NMCMin != nil && (item.NMC.AmountRub == nil || *item.NMC.AmountRub < *query.NMCMin) {
		return false
	}
	if query.NMCMax != nil && (item.NMC.AmountRub == nil || *item.NMC.AmountRub > *query.NMCMax) {
		return false
	}
	if len(query.Vendors) > 0 && !intersects(item.Vendors, query.Vendors) {
		return false
	}
	if len(query.Scores) > 0 {
		value := "none"
		if item.Score != nil {
			value = strconv.Itoa(*item.Score)
		}
		if !containsString(query.Scores, value) {
			return false
		}
	}
	return true
}

func tenderDateBounds(from, to *string) (*time.Time, *time.Time, error) {
	location := time.FixedZone("MSK", 3*60*60)
	parse := func(value *string, end bool) (*time.Time, error) {
		if value == nil || *value == "" {
			//nolint:nilnil // A missing optional bound is represented by a nil time and no error.
			return nil, nil
		}
		if len(*value) == len("2006-01-02") {
			date, err := time.ParseInLocation("2006-01-02", *value, location)
			if err != nil {
				return nil, fmt.Errorf("parsing deadline date %q: %w", *value, err)
			}
			if end {
				date = date.Add(24*time.Hour - time.Nanosecond)
			}
			date = date.UTC()
			return &date, nil
		}
		date, err := time.Parse(time.RFC3339Nano, *value)
		if err != nil {
			return nil, fmt.Errorf("parsing deadline time %q: %w", *value, err)
		}
		date = date.UTC()
		return &date, nil
	}
	fromTime, err := parse(from, false)
	if err != nil {
		return nil, nil, err
	}
	toTime, err := parse(to, true)
	return fromTime, toTime, err
}

func tenderSort(items []TenderSummary, requested TenderSort, now time.Time) {
	collator := collate.New(language.Russian, collate.Loose, collate.Numeric)
	sort.SliceStable(items, func(i, j int) bool {
		if requested.Key == "" {
			return compareTenderQueue(items[i], items[j], now) < 0
		}
		comparison, nullOrder := compareTenderKey(collator, items[i], items[j], requested.Key)
		if nullOrder != 0 {
			return nullOrder < 0
		}
		if requested.Direction == "desc" {
			comparison = -comparison
		}
		if comparison == 0 {
			comparison = compareTenderQueue(items[i], items[j], now)
		}
		return comparison < 0
	})
}

func compareTenderKey(collator *collate.Collator, a, b TenderSummary, key string) (int, int) {
	switch key {
	case "score":
		return compareNullableInt(a.Score, b.Score)
	case "deadline":
		return compareTime(a.DeadlineAt, b.DeadlineAt), 0
	case "nmc":
		return compareNullableFloat(a.NMC.AmountRub, b.NMC.AmountRub)
	case "offer":
		return compareNullableFloat(a.OfferRub, b.OfferRub)
	case "published":
		return compareTime(a.PublishedAt, b.PublishedAt), 0
	case "title":
		return compareRussian(collator, a.Title, b.Title), 0
	case "vendor":
		return compareNullableString(
			collator,
			tenderVendorLabel(firstString(a.Vendors)),
			tenderVendorLabel(firstString(b.Vendors)),
		)
	case "customer":
		return compareRussian(collator, a.Customer.Name, b.Customer.Name), 0
	case "source":
		return compareRussian(
			collator,
			tenderSourceLabel(a.Listings[0].Source),
			tenderSourceLabel(b.Listings[0].Source),
		), 0
	case "status":
		return compareInt(statusRank(a.Status), statusRank(b.Status)), 0
	default:
		return 0, 0
	}
}

func compareTenderQueue(a, b TenderSummary, now time.Time) int {
	if comparison := compareInt(scoreValue(b.Score), scoreValue(a.Score)); comparison != 0 {
		return comparison
	}
	if comparison := compareInt(submitTier(a, now), submitTier(b, now)); comparison != 0 {
		return comparison
	}
	if comparison := compareInt(paymentRisk(a), paymentRisk(b)); comparison != 0 {
		return comparison
	}
	if comparison := compareInt(keyVendorRisk(a), keyVendorRisk(b)); comparison != 0 {
		return comparison
	}
	if comparison := compareFloat(nmcValue(b.NMC.AmountRub), nmcValue(a.NMC.AmountRub)); comparison != 0 {
		return comparison
	}
	if comparison := compareTime(a.DeadlineAt, b.DeadlineAt); comparison != 0 {
		return comparison
	}
	if comparison := strings.Compare(a.Listings[0].Source, b.Listings[0].Source); comparison != 0 {
		return comparison
	}
	if comparison := strings.Compare(a.Listings[0].Number, b.Listings[0].Number); comparison != 0 {
		return comparison
	}
	return strings.Compare(valueOrEmpty(a.LotNumber), valueOrEmpty(b.LotNumber))
}

func submitTier(item TenderSummary, now time.Time) int {
	for _, condition := range item.ScoreConditions {
		if condition.Code != "time_to_submit" || condition.Verdict != "yes" {
			continue
		}
		left := item.DeadlineAt.Sub(now)
		if left >= 0 && left <= 24*time.Hour {
			return 0
		}
		return 1
	}
	return 2
}

func paymentRisk(item TenderSummary) int {
	if item.Payment.Kind == "prepay" {
		return 0
	}
	if item.Payment.Kind == "postpay" && item.Payment.Days != nil {
		if *item.Payment.Days <= 7 {
			return 1
		}
		return 2
	}
	return 3
}

func keyVendorRisk(item TenderSummary) int {
	if len(item.Vendors) == 0 {
		return 1
	}
	for _, vendor := range item.Vendors {
		if vendor == "other" {
			return 1
		}
	}
	return 0
}

func tenderItems(card entities.ProcurementCard, lot string, result MatchingResult) []TenderItem {
	fixture := fixtureItems(card, lot, result)
	items := make([]TenderItem, 0, len(fixture))
	for _, item := range fixture {
		view := TenderItem{Name: item.Name, Qty: item.Qty, Unit: item.Unit}
		if item.CatalogMatch != nil {
			view.CatalogMatch = &TenderCatalogMatch{
				SKU: item.CatalogMatch.SKU, Name: item.CatalogMatch.Name, PriceRub: item.CatalogMatch.PriceRub,
			}
		}
		items = append(items, view)
	}
	return items
}

func tenderFiles(card entities.ProcurementCard, lot string) []TenderFile {
	fixture := fixtureFiles(card, lot)
	files := make([]TenderFile, 0, len(fixture))
	for _, file := range fixture {
		files = append(files, TenderFile(file))
	}
	return files
}

func tenderProposal(id string, payment TenderPayment, result MatchingResult) (TenderProposal, error) {
	draft := TenderProposalDraft{Rows: []TenderProposalRow{}, Payment: nil, DeliveryDate: nil, ValidUntil: nil}
	if payment.Kind == "prepay" || payment.Kind == "postpay" {
		draft.Payment = &payment.Kind
	}
	if result.QuoteDraft != nil {
		for i, line := range result.QuoteDraft.Lines {
			price, err := line.Price.Float64()
			if err != nil {
				return TenderProposal{}, fmt.Errorf("parsing proposal price: %w", err)
			}
			rowID := line.SourceRow
			if rowID == "" {
				rowID = fmt.Sprintf("%s-%d", id, i)
			}
			draft.Rows = append(draft.Rows, TenderProposalRow{
				ID: rowID, SKU: line.SKU, Name: line.Name, Qty: float64(line.Qty), PriceRub: price, VATRate: 22,
			})
		}
	}
	return TenderProposal{System: draft, Saved: nil}, nil
}

func tenderID(value string) (entities.ProcurementKey, string, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return entities.ProcurementKey{}, "", errInvalidTenderID
	}
	parts := strings.Split(string(decoded), "\x1f")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" {
		return entities.ProcurementKey{}, "", errInvalidTenderID
	}
	return entities.ProcurementKey{Source: parts[0], ExternalID: parts[1]}, parts[2], nil
}

func admissionForLot(admissions []entities.QualificationAdmission, lot string) entities.QualificationAdmission {
	for _, admission := range admissions {
		if admission.LotID == lot {
			return admission
		}
	}
	return entities.QualificationAdmission{LotID: lot}
}

func containsListingSource(listings []TenderListing, sources []string) bool {
	for _, listing := range listings {
		if containsString(sources, listing.Source) {
			return true
		}
	}
	return false
}

func containsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

func intersects(left, right []string) bool {
	for _, value := range left {
		if containsString(right, value) {
			return true
		}
	}
	return false
}

func compareNullableInt(a, b *int) (int, int) {
	if a == nil && b == nil {
		return 0, 0
	}
	if a == nil {
		return 0, 1
	}
	if b == nil {
		return 0, -1
	}
	return compareInt(*a, *b), 0
}

func compareNullableFloat(a, b *float64) (int, int) {
	if a == nil && b == nil {
		return 0, 0
	}
	if a == nil {
		return 0, 1
	}
	if b == nil {
		return 0, -1
	}
	return compareFloat(*a, *b), 0
}

func compareNullableString(collator *collate.Collator, a, b *string) (int, int) {
	if a == nil && b == nil {
		return 0, 0
	}
	if a == nil {
		return 0, 1
	}
	if b == nil {
		return 0, -1
	}
	return compareRussian(collator, *a, *b), 0
}

func compareRussian(collator *collate.Collator, left, right string) int {
	leftRank, rightRank := russianScriptRank(left), russianScriptRank(right)
	if leftRank != rightRank {
		return compareInt(leftRank, rightRank)
	}
	return collator.CompareString(left, right)
}

func russianScriptRank(value string) int {
	for _, symbol := range value {
		switch {
		case unicode.IsDigit(symbol):
			return 0
		case unicode.Is(unicode.Cyrillic, symbol):
			return 1
		case unicode.Is(unicode.Latin, symbol):
			return 2
		}
	}
	return 3
}

func firstString(values []string) *string {
	if len(values) == 0 {
		return nil
	}
	return &values[0]
}

func tenderVendorLabel(value *string) *string {
	if value == nil {
		return nil
	}
	labels := map[string]string{
		"astra_rusbitech": "Astra / РусБИТех", "contentai": "ContentAI", "cryptopro": "КриптоПро",
		"cyberprotect": "Киберпротект", "drweb": "Dr.Web", "kaspersky": "Kaspersky", "pro32": "Pro32",
		"usergate": "UserGate", "yandex": "Яндекс", "basalt_spo": "Базальт СПО",
		"positive_technologies": "Positive Technologies", "redsoft": "Ред Софт", "other": "Другой",
	}
	label := labels[*value]
	if label == "" {
		label = labels["other"]
	}
	return &label
}

func tenderSourceLabel(value string) string {
	labels := map[string]string{
		"tektorg": "ТЭК-Торг", "click": "Click", "bidzaar": "Bidzaar", "rts": "РТС",
		"mosreg": "Мосрег", "sber": "Сбербанк", "roseltorg": "Росэлторг", "fabrikant": "Фабрикант",
	}
	if label := labels[value]; label != "" {
		return label
	}
	return value
}

func compareInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func compareFloat(a, b float64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func compareTime(a, b time.Time) int {
	if a.Before(b) {
		return -1
	}
	if a.After(b) {
		return 1
	}
	return 0
}

func scoreValue(value *int) int {
	if value == nil {
		return -1
	}
	return *value
}

func nmcValue(value *float64) float64 {
	if value == nil {
		return -1
	}
	return *value
}

func statusRank(status string) int {
	statuses := []string{"processing", "new", "excluded", "quote_ready", "submitted", "won", "lost", "declined"}
	for i, candidate := range statuses {
		if status == candidate {
			return i
		}
	}
	return len(statuses)
}

func valueOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
