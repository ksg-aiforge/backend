//nolint:goconst // Frontend wire values intentionally stay visible beside their mapping rules.
package procurement

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/url"
	"slices"
	"strings"
	"time"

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

// TenderReadStore provides tender projections and comment persistence.
type TenderReadStore interface {
	RunInTx(context.Context, func(context.Context) error) error
	InsertTenderComment(context.Context, entities.TenderListPageKey, string, string) error
	ListTenderComments(context.Context, entities.TenderListPageKey) ([]entities.TenderComment, error)
	CountTenderComments(context.Context, []entities.TenderListPageKey) (map[entities.TenderListPageKey]int, error)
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
	ReadTenderFileAccess(
		context.Context,
		entities.ProcurementKey,
		entities.ProcurementFixtureSettings,
	) (entities.ProcurementReadProcedure, bool, error)
	ReadTenderFiles(context.Context, entities.ProcurementKey, string, string) ([]entities.TenderReadFile, error)
	ReadTenderListPage(context.Context, entities.TenderListPageRequest) (entities.TenderListPage, error)
	CountTenderList(context.Context, entities.TenderListPageRequest) (int64, error)
	ReadTenderExportPage(context.Context, entities.TenderListPageRequest) (entities.TenderListPage, error)
	ReadTenderListPageProcedures(
		context.Context,
		entities.ProcurementFixtureSettings,
		time.Time,
		[]entities.ProcurementKey,
	) ([]entities.ProcurementReadProcedure, error)
	ReadTenderListSettings(context.Context) (entities.ProcurementFixtureSettings, string, error)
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
	Text                       string
	Sources                    []string
	Statuses                   []string
	Scores                     []string
	Vendors                    []string
	DeadlineFrom               *string
	DeadlineTo                 *string
	NMCMin                     *float64
	NMCMax                     *float64
	IncludeArchived            bool
	HideUnmatchedProducts      bool
	IncludeUnconfirmedSoftware bool
	Sort                       TenderSort
	Page                       int
	PageSize                   int
	PageToken                  string
}

type TenderReadResult struct {
	Items         []TenderSummary
	UpdatedAt     time.Time
	Sources       []TenderSourceStatus
	Now           time.Time
	NextPageToken string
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
	ID                   string                      `json:"id"`
	Listings             []TenderListing             `json:"listings"`
	Title                string                      `json:"title"`
	Customer             TenderCustomer              `json:"customer"`
	NMC                  TenderNMC                   `json:"nmc"`
	PublishedAt          time.Time                   `json:"publishedAt"`
	DeadlineAt           time.Time                   `json:"deadlineAt"`
	DeadlineTZVerified   bool                        `json:"deadlineTzVerified"`
	MayExtend            bool                        `json:"mayExtend"`
	Status               string                      `json:"status"`
	Archived             bool                        `json:"archived"`
	Decision             *TenderDecision             `json:"decision"`
	Admission            TenderAdmission             `json:"admission"`
	Score                *int                        `json:"score"`
	ScoreConditions      []TenderScoreCondition      `json:"scoreConditions"`
	ScoreExplanation     string                      `json:"scoreExplanation"`
	Payment              TenderPayment               `json:"payment"`
	LotNumber            *string                     `json:"lotNumber"`
	OfferValidityDays    *int                        `json:"offerValidityDays"`
	RequiredDeliveryDays *int                        `json:"requiredDeliveryDays"`
	QuotePrep            string                      `json:"quotePrep"`
	Recommendation       string                      `json:"recommendation"`
	Risks                []string                    `json:"risks"`
	Vendors              []string                    `json:"vendors"`
	PaymentTerms         *string                     `json:"paymentTerms"`
	ContractFormat       string                      `json:"contractFormat"`
	HasTechSpec          *bool                       `json:"hasTechSpec"`
	SMBOnly              *bool                       `json:"smbOnly"`
	SimplifiedSubmission *bool                       `json:"simplifiedSubmission"`
	CommentsCount        int                         `json:"commentsCount"`
	OfferRub             *float64                    `json:"offerRub"`
	ProductState         entities.TenderProductState `json:"productState,omitempty"`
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
	ID           string                      `json:"id,omitempty"`
	Name         string                      `json:"name"`
	URL          string                      `json:"url"`
	OriginalHash string                      `json:"-"`
	HasOriginal  bool                        `json:"-"`
	PreviewState entities.TenderPreviewState `json:"previewState,omitempty"`
}

type TenderProposalRow struct {
	ID       string  `json:"id"`
	SKU      string  `json:"sku"`
	Name     string  `json:"name"`
	Qty      float64 `json:"qty"`
	PriceRub float64 `json:"priceRub"`
	VATRate  int     `json:"vatRate"`
	// ManualCheck and its note tell a manager that customer conditions of the row were not
	// proven by the catalog; the note is present only when ManualCheck is true.
	ManualCheck     bool    `json:"manualCheck,omitempty"`
	ManualCheckNote *string `json:"manualCheckNote,omitempty"`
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

func (m *TenderReadManager) List(
	ctx context.Context,
	now time.Time,
	query TenderReadQuery,
) (TenderReadResult, error) {

	now = now.UTC()
	query.normalize()
	request, err := m.tenderListRequest(now, query)
	if err != nil {
		return TenderReadResult{}, err
	}
	var page entities.TenderListPage
	var procedures []entities.ProcurementReadProcedure
	var states []entities.ProcurementSourceReadState
	var listSettings entities.ProcurementFixtureSettings
	var commentCounts map[entities.TenderListPageKey]int
	err = m.store.RunInReadTx(ctx, func(txCtx context.Context) error {
		var matchingScope string
		var settingsErr error
		listSettings, matchingScope, settingsErr = m.store.ReadTenderListSettings(txCtx)
		if settingsErr != nil {
			return fmt.Errorf("reading tender list settings: %w", settingsErr)
		}
		request.QualificationVersion, request.MatchingScope = listSettings.QualificationVersion, matchingScope
		page, err = m.store.ReadTenderListPage(txCtx, request)
		if err != nil {
			return fmt.Errorf("reading tender list page: %w", err)
		}
		procedures, err = m.readTenderListProcedures(txCtx, now, page.Keys, listSettings)
		if err != nil {
			return err
		}
		states, err = m.store.ReadTenderSourceStates(txCtx)
		if err != nil {
			return fmt.Errorf("reading tender source states: %w", err)
		}
		commentCounts, err = m.store.CountTenderComments(txCtx, page.Keys)
		return err
	})
	if err != nil {
		return TenderReadResult{}, err
	}

	items, err := m.materializeTenderList(
		ctx, now, page, procedures, listSettings.QualificationVersion,
	)
	if err != nil {
		return TenderReadResult{}, err
	}
	for i, key := range page.Keys {
		items[i].CommentsCount = commentCounts[key]
		items[i].ProductState = page.ProductStates[key.ProcurementKey]
		if items[i].ProductState == "" {
			items[i].ProductState = entities.TenderProductsNotCalculated
		}
	}
	updatedAt := page.UpdatedAt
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
		Items: items, UpdatedAt: updatedAt.UTC(), Sources: sources, Now: now,
		NextPageToken: page.NextPageToken,
	}, nil
}

func (m *TenderReadManager) Count(
	ctx context.Context,
	now time.Time,
	query TenderReadQuery,
) (int32, error) {

	request, err := m.tenderListRequest(now.UTC(), query)
	if err != nil {
		return 0, err
	}
	request.Sort = entities.TenderListSort{}
	request.Page, request.PageSize, request.PageToken = 0, 0, ""
	var total int64
	err = m.store.RunInReadTx(ctx, func(txCtx context.Context) error {
		settings, matchingScope, settingsErr := m.store.ReadTenderListSettings(txCtx)
		if settingsErr != nil {
			return fmt.Errorf("reading tender list settings: %w", settingsErr)
		}
		request.QualificationVersion, request.MatchingScope = settings.QualificationVersion, matchingScope
		total, err = m.store.CountTenderList(txCtx, request)
		return err
	})
	if err != nil {
		return 0, err
	}
	if total > math.MaxInt32 {
		return 0, fmt.Errorf("tender count %d exceeds int32", total)
	}
	//nolint:gosec // The preceding bound check proves the conversion safe.
	return int32(total), nil
}

func (m *TenderReadManager) tenderListRequest(
	now time.Time,
	query TenderReadQuery,
) (entities.TenderListPageRequest, error) {

	from, to, err := tenderDateBounds(query.DeadlineFrom, query.DeadlineTo)
	if err != nil {
		return entities.TenderListPageRequest{}, err
	}
	return entities.TenderListPageRequest{
		Text: query.Text, Sources: query.Sources, Statuses: query.Statuses, Scores: query.Scores,
		Vendors: query.Vendors, DeadlineFrom: from, DeadlineTo: to, NMCMin: query.NMCMin,
		NMCMax: query.NMCMax, IncludeArchived: query.IncludeArchived,
		HideUnmatchedProducts:      query.HideUnmatchedProducts,
		IncludeUnconfirmedSoftware: query.IncludeUnconfirmedSoftware,
		Sort:                       entities.TenderListSort{Key: query.Sort.Key, Direction: query.Sort.Direction},
		Page:                       query.Page, PageSize: query.PageSize, PageToken: query.PageToken, Now: now,
		QualificationVersion: m.settings.QualificationVersion,
	}, nil
}

func (m *TenderReadManager) readTenderListProcedures(
	ctx context.Context,
	now time.Time,
	keys []entities.TenderListPageKey,
	settings entities.ProcurementFixtureSettings,
) ([]entities.ProcurementReadProcedure, error) {

	if len(keys) == 0 {
		return nil, nil
	}
	procurementKeys := make([]entities.ProcurementKey, 0, len(keys))
	seen := make(map[entities.ProcurementKey]struct{}, len(keys))
	for _, key := range keys {
		if _, ok := seen[key.ProcurementKey]; !ok {
			seen[key.ProcurementKey] = struct{}{}
			procurementKeys = append(procurementKeys, key.ProcurementKey)
		}
	}
	procedures, err := m.store.ReadTenderListPageProcedures(ctx, settings, now, procurementKeys)
	if err != nil {
		return nil, fmt.Errorf("reading tender page procedures: %w", err)
	}
	return procedures, nil
}

func (m *TenderReadManager) materializeTenderList(
	ctx context.Context,
	now time.Time,
	page entities.TenderListPage,
	procedures []entities.ProcurementReadProcedure,
	qualificationVersion string,
) ([]TenderSummary, error) {

	byKey := make(map[entities.ProcurementKey]entities.ProcurementReadProcedure, len(procedures))
	for i := range procedures {
		byKey[procedures[i].Key] = procedures[i]
	}
	items := make([]TenderSummary, 0, len(page.Keys))
	for _, key := range page.Keys {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		procedure, present := byKey[key.ProcurementKey]
		if !present {
			return nil, fmt.Errorf(
				"tender list projection is unavailable for %s/%s", key.Source, key.ExternalID,
			)
		}
		item, ok := tenderSummaryForLot(procedure, qualificationVersion, key.Lot, now)
		if !ok {
			return nil, fmt.Errorf(
				"selected tender list unit is not materializable for %s/%s/%s",
				key.Source,
				key.ExternalID,
				key.Lot,
			)
		}
		if page.WithoutNMC[key] {
			item.NMC = TenderNMC{State: fixtureAbsent, VAT: fixtureUnknown}
		}
		items = append(items, item)
	}
	return items, nil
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
	var files []entities.TenderReadFile
	var summary TenderSummary
	var commentCount int
	err = m.store.RunInReadTx(ctx, func(txCtx context.Context) error {
		procedure, found, err = m.store.ReadTenderProcedure(txCtx, key, m.settings, now)
		if err != nil || !found {
			return err
		}
		summary, found = tenderSummaryForLot(procedure, m.settings.QualificationVersion, lot, now)
		if !found {
			return nil
		}
		files, err = m.store.ReadTenderFiles(txCtx, key, lot, "")
		if err != nil {
			return err
		}
		unit := entities.TenderListPageKey{ProcurementKey: key, Lot: lot}
		counts, countErr := m.store.CountTenderComments(txCtx, []entities.TenderListPageKey{unit})
		if countErr != nil {
			return countErr
		}
		commentCount = counts[unit]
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

	summary.CommentsCount = commentCount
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
		Files:           tenderFiles(procedure.Card, lot, files),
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

	admissions := tenderVisibleAdmissions(procedure, qualificationVersion)
	if admissions == nil {
		return nil
	}
	items := make([]TenderSummary, 0, len(admissions))
	for _, admission := range admissions {
		item, ok := makeTenderSummary(procedure, qualificationVersion, admission, now)
		if ok {
			items = append(items, item)
		}
	}
	return items
}

func tenderVisibleAdmissions(
	procedure entities.ProcurementReadProcedure, qualificationVersion string,
) []entities.QualificationAdmission {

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
	return slices.DeleteFunc(slices.Clone(admissions), func(admission entities.QualificationAdmission) bool {
		return admission.State == entities.QualificationExcluded &&
			!tenderQualificationPending(procedure, qualificationVersion, admission)
	})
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
	facts := tenderReadFacts(card, procedure.Facts[admission.LotID])
	deadlineTZVerified := tenderDeadlineTZVerified(procedure.Key.Source)
	verdicts := tenderScoreVerdictsFor(facts, deadlineTZVerified, *card.Deadline, now)
	conditions := tenderScoreConditions(facts, verdicts)
	var score *int
	if !pending && admission.State == entities.QualificationAdmitted {
		value := verdicts.score()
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
	verdicts tenderScoreVerdicts,
) []TenderScoreCondition {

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
	contractNote := "Формат договора не определён"
	switch facts.ContractFormat {
	case "by_invoice":
		contractNote = "Можно работать по счёту"
	case "supplier_template":
		contractNote = "Договор по нашему шаблону"
	case "customer_template":
		contractNote = "Договор по шаблону заказчика"
	}
	specNote := "Документы не проверены"
	if facts.HasTechSpec != nil {
		if *facts.HasTechSpec {
			specNote = "К закупке приложено ТЗ"
		} else {
			specNote = "Вложенного ТЗ нет"
		}
	}
	deliveryNote := "Срок поставки не подтверждён"
	if facts.RequiredDeliveryDays != nil && facts.DeliveryDaysConfirmed != nil {
		if *facts.DeliveryDaysConfirmed <= *facts.RequiredDeliveryDays {
			deliveryNote = fmt.Sprintf(
				"Поставим за %d дн., требуется до %d",
				*facts.DeliveryDaysConfirmed,
				*facts.RequiredDeliveryDays,
			)
		} else {
			deliveryNote = fmt.Sprintf(
				"Поставка за %d дн. не укладывается в %d",
				*facts.DeliveryDaysConfirmed,
				*facts.RequiredDeliveryDays,
			)
		}
	}
	return []TenderScoreCondition{
		{Code: "prepayment", Verdict: verdicts.prepayment, Note: paymentNote},
		{Code: "by_invoice", Verdict: verdicts.byInvoice, Note: contractNote},
		{Code: "no_attached_spec", Verdict: verdicts.noSpec, Note: specNote},
		{Code: "time_to_submit", Verdict: verdicts.submit, Note: verdicts.submitNote},
		{Code: "time_to_deliver", Verdict: verdicts.delivery, Note: deliveryNote},
	}
}

type tenderScoreVerdicts struct {
	prepayment string
	byInvoice  string
	noSpec     string
	submit     string
	submitNote string
	delivery   string
}

func tenderScoreVerdictsFor(
	facts entities.ProcurementReadFacts,
	deadlineTZVerified bool,
	deadline time.Time,
	now time.Time,
) tenderScoreVerdicts {

	result := tenderScoreVerdicts{
		prepayment: "unknown",
		byInvoice:  "unknown",
		noSpec:     "unknown",
		delivery:   "unknown",
	}
	switch facts.PaymentKind {
	case "prepay":
		result.prepayment = "yes"
	case "postpay":
		result.prepayment = "no"
	}
	switch facts.ContractFormat {
	case "by_invoice":
		result.byInvoice = "yes"
	case "supplier_template", "customer_template":
		result.byInvoice = "no"
	}
	if facts.HasTechSpec != nil {
		if *facts.HasTechSpec {
			result.noSpec = "no"
		} else {
			result.noSpec = "yes"
		}
	}
	result.submit, result.submitNote = tenderSubmitScore(deadlineTZVerified, deadline, now)
	if facts.RequiredDeliveryDays != nil && facts.DeliveryDaysConfirmed != nil {
		if *facts.DeliveryDaysConfirmed <= *facts.RequiredDeliveryDays {
			result.delivery = "yes"
		} else {
			result.delivery = "no"
		}
	}
	return result
}

func (v tenderScoreVerdicts) score() int {
	result := 0
	for _, verdict := range [...]string{v.prepayment, v.byInvoice, v.noSpec, v.submit, v.delivery} {
		if verdict == "yes" {
			result++
		}
	}
	return result
}

func tenderReadFacts(
	card entities.ProcurementCard,
	facts entities.ProcurementReadFacts,
) entities.ProcurementReadFacts {

	if facts.PaymentKind == "" {
		facts.PaymentKind = "unknown"
	}
	if facts.ContractFormat == "" || facts.ContractFormat == "unknown" {
		facts.ContractFormat = tenderContractFormat(card)
	}
	return facts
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
	return qualification.ContractFormat(card.Properties)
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

const defaultManualCheckNote = "Условия заказчика не проверены по каталогу, требуется ручная проверка"

func proposalRow(rowID string, line DraftLine) (TenderProposalRow, error) {
	price, err := line.Price.Float64()
	if err != nil {
		return TenderProposalRow{}, fmt.Errorf("parsing proposal price: %w", err)
	}

	row := TenderProposalRow{
		ID: rowID, SKU: line.SKU, Name: line.Name, Qty: float64(line.Qty), PriceRub: price, VATRate: 22,
	}
	if line.ManualCheck {
		note := line.Note
		if note == "" {
			note = defaultManualCheckNote
		}
		row.ManualCheck, row.ManualCheckNote = true, &note
	}
	return row, nil
}

func proposalRowIDs(tenderID string, lines []DraftLine) []string {
	ids := make([]string, len(lines))
	reserved := make(map[string]struct{}, len(lines))
	for i, line := range lines {
		base := line.SourceRow
		if base == "" {
			base = fmt.Sprintf("%s-%d", tenderID, i)
		}
		if _, used := reserved[base]; !used {
			ids[i] = base
			reserved[base] = struct{}{}
		}
	}
	for i, line := range lines {
		if ids[i] == "" {
			ids[i] = componentProposalID(tenderID, i, line, reserved)
			reserved[ids[i]] = struct{}{}
		}
	}
	return ids
}

func componentProposalID(tenderID string, index int, line DraftLine, reserved map[string]struct{}) string {
	source := line.SourceRow
	if source == "" {
		source = fmt.Sprintf("%s-%d", tenderID, index)
	}
	key := "sku:" + url.PathEscape(strings.ToLower(strings.TrimSpace(line.SKU)))
	if line.productID != 0 {
		key = fmt.Sprintf("product:%d", line.productID)
	}
	base := source + ":component:" + key
	id := base
	for suffix := 2; ; suffix++ {
		if _, used := reserved[id]; !used {
			return id
		}
		id = fmt.Sprintf("%s:%d", base, suffix)
	}
}

func tenderProposal(id string, payment TenderPayment, result MatchingResult) (TenderProposal, error) {
	draft := TenderProposalDraft{Rows: []TenderProposalRow{}, Payment: nil, DeliveryDate: nil, ValidUntil: nil}
	if payment.Kind == "prepay" || payment.Kind == "postpay" {
		draft.Payment = &payment.Kind
	}
	if result.QuoteDraft != nil {
		ids := proposalRowIDs(id, result.QuoteDraft.Lines)
		for i, line := range result.QuoteDraft.Lines {
			row, err := proposalRow(ids[i], line)
			if err != nil {
				return TenderProposal{}, err
			}
			draft.Rows = append(draft.Rows, row)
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

func containsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
