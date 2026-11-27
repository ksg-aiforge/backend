//nolint:goconst // Fixture wire values intentionally mirror the frontend schema.
package procurement

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
)

// FixtureStore reads a consistent snapshot that can be rendered by the frontend mock adapter.
type FixtureStore interface {
	RunInReadTx(context.Context, func(context.Context) error) error
	ReadFixtures(
		context.Context,
		entities.ProcurementFixtureSettings,
		time.Time,
		int,
	) ([]entities.ProcurementFixtureRecord, error)
}

// FixtureRecord deliberately keeps stored qualification and matching data separate from presentation.
type FixtureRecord = entities.ProcurementFixtureRecord

type FixtureFile struct {
	SnapshotAt time.Time       `json:"snapshotAt"`
	Items      []FixtureTender `json:"items"`
}

type FixtureTender struct {
	ID                    string             `json:"id"`
	Listings              []FixtureListing   `json:"listings"`
	Title                 string             `json:"title"`
	Customer              FixtureCustomer    `json:"customer"`
	NMC                   FixtureNMC         `json:"nmc"`
	PublishedAt           time.Time          `json:"publishedAt"`
	DeadlineAt            time.Time          `json:"deadlineAt"`
	DeadlineTZVerified    bool               `json:"deadlineTzVerified"`
	MayExtend             bool               `json:"mayExtend"`
	Status                string             `json:"status"`
	Vendors               []string           `json:"vendors"`
	Payment               FixturePayment     `json:"payment"`
	PaymentTerms          *string            `json:"paymentTerms"`
	ContractFormat        string             `json:"contractFormat"`
	HasTechSpec           *bool              `json:"hasTechSpec"`
	SMBOnly               *bool              `json:"smbOnly"`
	SimplifiedSubmission  *bool              `json:"simplifiedSubmission"`
	SoftwareSubject       *bool              `json:"softwareSubject"`
	LotNumber             *string            `json:"lotNumber"`
	OfferValidityDays     *int               `json:"offerValidityDays"`
	RequiredDeliveryDays  *int               `json:"requiredDeliveryDays"`
	DeliveryDaysConfirmed *int               `json:"deliveryDaysConfirmed"`
	QuotePrep             string             `json:"quotePrep"`
	CatalogVATUnconfirmed bool               `json:"catalogVatUnconfirmed"`
	Items                 []FixtureItem      `json:"items,omitempty"`
	Files                 []FixtureFileRef   `json:"files,omitempty"`
	QuoteDraft            *FixtureQuoteDraft `json:"quoteDraft"`
	Admission             FixtureAdmission   `json:"admission"`
}

type FixtureListing struct {
	Source string `json:"source"`
	Number string `json:"number"`
	URL    string `json:"url"`
}

type FixtureCustomer struct {
	Name string `json:"name"`
	INN  string `json:"inn,omitempty"`
}

type FixtureNMC struct {
	AmountRub *float64 `json:"amountRub"`
	State     string   `json:"state"`
	VAT       string   `json:"vat"`
}

type FixturePayment struct {
	Kind  string  `json:"kind"`
	Days  *int    `json:"days"`
	Basis *string `json:"basis,omitempty"`
}

type FixtureItem struct {
	Name         string               `json:"name"`
	Qty          float64              `json:"qty"`
	Unit         string               `json:"unit"`
	CatalogMatch *FixtureCatalogMatch `json:"catalogMatch,omitempty"`
}

type FixtureCatalogMatch struct {
	SKU      string  `json:"sku"`
	Name     string  `json:"name"`
	PriceRub float64 `json:"priceRub"`
}

type FixtureFileRef struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type FixtureQuoteDraft struct {
	Lines     []FixtureQuoteLine `json:"lines"`
	TotalRub  float64            `json:"totalRub"`
	CreatedAt time.Time          `json:"createdAt"`
}

type FixtureQuoteLine struct {
	SourceRow string  `json:"sourceRow,omitempty"`
	SKU       string  `json:"sku"`
	Name      string  `json:"name"`
	Qty       int64   `json:"qty"`
	PriceRub  float64 `json:"priceRub"`
}

type FixtureAdmission struct {
	State           string             `json:"state"`
	Reason          string             `json:"reason"`
	Conditions      []FixtureCondition `json:"conditions"`
	EvaluationState string             `json:"evaluationState,omitempty"`
}

type FixtureCondition struct {
	Code    string `json:"code"`
	Verdict string `json:"verdict"`
	Note    string `json:"note,omitempty"`
}

type FixtureExporter struct {
	store    FixtureStore
	settings entities.ProcurementFixtureSettings
}

const (
	fixtureAbsent     = "absent"
	fixtureUnknown    = "unknown"
	sourceClickmarket = "clickmarket"
)

func NewFixtureExporter(
	store FixtureStore,
	settings entities.ProcurementFixtureSettings,
) *FixtureExporter {

	return &FixtureExporter{store: store, settings: settings}
}

func (e *FixtureExporter) Export(
	ctx context.Context,
	snapshotAt time.Time,
	limit int,
) (FixtureFile, error) {

	if limit <= 0 {
		return FixtureFile{}, errors.New("fixture export limit must be positive")
	}
	result := FixtureFile{SnapshotAt: snapshotAt.UTC(), Items: []FixtureTender{}}
	err := e.store.RunInReadTx(ctx, func(txCtx context.Context) error {
		result.Items = []FixtureTender{}
		records, err := e.store.ReadFixtures(txCtx, e.settings, snapshotAt, limit)
		if err != nil {
			return err
		}
		for _, record := range records {
			item, convertErr := fixtureTender(record, snapshotAt.UTC())
			if convertErr != nil {
				return convertErr
			}
			result.Items = append(result.Items, item)
		}
		return nil
	})
	if err != nil {
		return FixtureFile{}, err
	}
	return result, nil
}

func fixtureTender(record FixtureRecord, now time.Time) (FixtureTender, error) {
	card := fixtureUnit(record.Input.Card, record.Admission.LotID)
	if card.Deadline == nil {
		return FixtureTender{}, fmt.Errorf(
			"fixture %s/%s has no deadline",
			card.Key.Source,
			card.Key.ExternalID,
		)
	}
	match := MatchingResult{State: "not_started", Items: []MatchedItem{}}
	if len(record.MatchRows) > 0 {
		var err error
		match, err = assembleMatch(
			record.MatchRows,
			qualification.MatchingCeiling(card, record.Admission),
		)
		if err != nil {
			return FixtureTender{}, fmt.Errorf("assembling saved matching result: %w", err)
		}
	}
	facts := matching.CommercialFacts(match.Requirements.LotFacts)
	facts.HasTechSpec = qualification.HasTechSpec(record.Input.Card, record.Input.Documents, record.Admission.LotID)
	readMatch := fixtureReadMatch(match, len(record.MatchRows) > 0)
	key := record.Input.Key
	if key.Source == "" || key.ExternalID == "" {
		key = record.Input.Card.Key
	}
	procedure := entities.ProcurementReadProcedure{
		Key: key, Card: record.Input.Card, Admissions: []entities.QualificationAdmission{record.Admission},
		LastSeen: record.ObservedAt,
		Facts:    map[string]entities.ProcurementReadFacts{record.Admission.LotID: facts},
		Match:    map[string]entities.ProcurementReadMatch{record.Admission.LotID: readMatch},
		Vendors:  map[string][]string{record.Admission.LotID: record.Vendors},
	}
	summary, ok := makeTenderSummary(procedure, "", record.Admission, now)
	if !ok {
		return FixtureTender{}, fmt.Errorf("fixture %s/%s has no readable summary", key.Source, key.ExternalID)
	}
	nmc := fixtureNMC(card, record.Admission)
	items := fixtureItems(card, "", match)
	quote, hasQuote, err := fixtureQuoteDraft(match.QuoteDraft)
	if err != nil {
		return FixtureTender{}, err
	}
	lotNumber := fixtureLotNumber(card, record.Admission.LotID)
	return FixtureTender{
		ID: fixtureID(key, record.Admission.LotID),
		Listings: []FixtureListing{
			{Source: fixtureSource(key.Source), Number: card.Number, URL: fixtureURL(card)},
		},
		Title: fixtureTitle(card, record.Admission.LotID),
		Customer: FixtureCustomer{
			Name: fixtureCustomer(record.Input.Card, record.Admission.LotID).Name,
			INN:  fixtureCustomer(record.Input.Card, record.Admission.LotID).INN,
		},
		NMC:                nmc,
		PublishedAt:        fixturePublishedAt(card, record.ObservedAt),
		DeadlineAt:         card.Deadline.UTC(),
		DeadlineTZVerified: summary.DeadlineTZVerified,
		MayExtend:          summary.MayExtend,
		Status:             summary.Status,
		Vendors:            summary.Vendors,
		Payment: FixturePayment{
			Kind: summary.Payment.Kind, Days: summary.Payment.Days, Basis: summary.Payment.Basis,
		},
		PaymentTerms:          summary.PaymentTerms,
		ContractFormat:        summary.ContractFormat,
		HasTechSpec:           summary.HasTechSpec,
		SMBOnly:               fixtureSMBOnly(card),
		SimplifiedSubmission:  summary.SimplifiedSubmission,
		SoftwareSubject:       admissionConditionBool(record.Admission, entities.QualificationSoftware),
		LotNumber:             lotNumber,
		OfferValidityDays:     summary.OfferValidityDays,
		RequiredDeliveryDays:  summary.RequiredDeliveryDays,
		DeliveryDaysConfirmed: facts.DeliveryDaysConfirmed,
		QuotePrep:             summary.QuotePrep,
		CatalogVATUnconfirmed: readMatch.CatalogVATUnconfirmed,
		Items:                 items,
		Files: fixtureFiles(
			card,
			record.Admission.LotID,
		), QuoteDraft: fixtureQuote(quote, hasQuote),
		Admission: fixtureAdmission(record.Admission),
	}, nil
}

func fixtureReadMatch(result MatchingResult, present bool) entities.ProcurementReadMatch {
	projection := entities.ProcurementReadMatch{Present: present}
	if result.QuoteDraft == nil {
		return projection
	}
	projection.Ready = true
	projection.DraftTotal = result.QuoteDraft.Total.String()
	for _, item := range result.Items {
		if matching.QuoteVATUnconfirmed(item.Match.Quote) {
			projection.CatalogVATUnconfirmed = true
			break
		}
	}
	return projection
}

func fixtureUnit(card entities.ProcurementCard, lotID string) entities.ProcurementCard {
	if lotID == "" {
		return card
	}
	for _, lot := range card.Lots {
		if lot.ID != lotID {
			continue
		}
		card.Lots = []entities.ProcurementLot{lot}
		card.Title, card.InitialPrice, card.Price = lot.Subject, nil, lot.Price
		return card
	}
	return card
}

func fixtureID(key entities.ProcurementKey, lot string) string {
	return base64.RawURLEncoding.EncodeToString(
		[]byte(key.Source + "\x1f" + key.ExternalID + "\x1f" + lot),
	)
}

func fixturePublishedAt(card entities.ProcurementCard, observedAt time.Time) time.Time {
	if card.PublishedAt != nil {
		return card.PublishedAt.UTC()
	}
	return observedAt.UTC()
}

func fixtureSource(source string) string {
	switch source {
	case sourceClickmarket:
		return "click"
	case "sberb2b":
		return "sber"
	default:
		return source
	}
}

func fixtureURL(card entities.ProcurementCard) string {
	if card.CardURL != "" {
		return card.CardURL
	}
	return card.URL
}

func fixtureCustomer(card entities.ProcurementCard, lotID string) entities.ProcurementParty {
	if lotID != "" {
		for _, lot := range card.Lots {
			if lot.ID == lotID && len(lot.Customers) > 0 {
				return lot.Customers[0]
			}
		}
	}
	if card.CustomerName != "" {
		return entities.ProcurementParty{Name: card.CustomerName}
	}
	if card.Organizer.Name != "" {
		return card.Organizer
	}
	return entities.ProcurementParty{Name: card.CustomerName}
}

func fixtureTitle(card entities.ProcurementCard, lotID string) string {
	if lotID != "" {
		for _, lot := range card.Lots {
			if lot.ID == lotID {
				return lot.Subject
			}
		}
	}
	return card.Title
}

func fixtureLotNumber(card entities.ProcurementCard, lotID string) *string {
	if lotID == "" {
		return nil
	}
	for _, lot := range card.Lots {
		if lot.ID == lotID {
			if lot.Number != "" {
				return &lot.Number
			}
			return &lot.ID
		}
	}
	return &lotID
}

func fixtureNMC(
	card entities.ProcurementCard,
	admission entities.QualificationAdmission,
) FixtureNMC {

	price := card.Price
	if price == nil {
		price = card.InitialPrice
	}
	if price == nil || *price == "" {
		return FixtureNMC{AmountRub: nil, State: fixtureAbsent, VAT: fixtureUnknown}
	}
	if !fixtureRub(card.Currency) {
		return FixtureNMC{AmountRub: nil, State: fixtureAbsent, VAT: fixtureUnknown}
	}
	amount, err := strconv.ParseFloat(
		strings.ReplaceAll(strings.Join(strings.Fields(*price), ""), ",", "."),
		64,
	)
	if err != nil || amount <= 0 {
		return FixtureNMC{AmountRub: nil, State: fixtureAbsent, VAT: fixtureUnknown}
	}
	state := "unverified"
	for _, condition := range admission.Conditions {
		if condition.Code == entities.QualificationNMC &&
			condition.Verdict == entities.QualificationYes {

			state = "known"
			break
		}
	}
	return FixtureNMC{AmountRub: &amount, State: state, VAT: fixtureUnknown}
}

func fixtureRub(currency string) bool {
	switch strings.ToLower(strings.TrimSpace(currency)) {
	case "rub", "rur", "₽", "руб", "руб.", "российский рубль":
		return true
	default:
		return false
	}
}

func fixtureSMBOnly(card entities.ProcurementCard) *bool {
	if card.SmallFirms != nil {
		return card.SmallFirms
	}
	return card.SmallBusinessesOnly
}

func fixtureFiles(card entities.ProcurementCard, lotID string) []FixtureFileRef {
	files := make([]FixtureFileRef, 0, len(card.Files))
	for _, file := range card.Files {
		if file.LotID == "" || file.LotID == lotID {
			files = append(files, FixtureFileRef{Name: file.Name, URL: file.URL})
		}
	}
	return files
}

func fixtureItems(card entities.ProcurementCard, lotID string, match MatchingResult) []FixtureItem {
	items := make([]FixtureItem, 0, len(match.Items))
	for _, item := range match.Items {
		qty, err := strconv.ParseFloat(item.Qty, 64)
		if err != nil {
			continue
		}
		result := FixtureItem{Name: item.Name, Qty: qty, Unit: item.Unit}
		if item.CatalogMatch != nil && item.CatalogMatch.Price != nil {
			price, priceErr := item.CatalogMatch.Price.Float64()
			if priceErr == nil {
				result.CatalogMatch = &FixtureCatalogMatch{
					SKU:      item.CatalogMatch.SKU,
					Name:     item.CatalogMatch.Name,
					PriceRub: price,
				}
			}
		}
		items = append(items, result)
	}
	if len(items) > 0 {
		return items
	}
	for _, lot := range card.Lots {
		if lotID != "" && lot.ID != lotID {
			continue
		}
		for _, item := range lot.Items {
			qty, err := strconv.ParseFloat(deref(item.Quantity), 64)
			if err == nil {
				items = append(items, FixtureItem{Name: item.Name, Qty: qty, Unit: item.Unit})
			}
		}
	}
	return items
}

func fixtureQuoteDraft(draft *QuoteDraft) (FixtureQuoteDraft, bool, error) {
	if draft == nil {
		return FixtureQuoteDraft{}, false, nil
	}
	total, err := draft.Total.Float64()
	if err != nil {
		return FixtureQuoteDraft{}, false, fmt.Errorf("parsing matching draft total: %w", err)
	}
	result := &FixtureQuoteDraft{
		Lines:     make([]FixtureQuoteLine, 0, len(draft.Lines)),
		TotalRub:  total,
		CreatedAt: draft.CreatedAt.UTC(),
	}
	for _, line := range draft.Lines {
		price, parseErr := line.Price.Float64()
		if parseErr != nil {
			return FixtureQuoteDraft{}, false, fmt.Errorf(
				"parsing matching draft price: %w",
				parseErr,
			)
		}
		result.Lines = append(
			result.Lines,
			FixtureQuoteLine{
				SourceRow: line.SourceRow, SKU: line.SKU, Name: line.Name, Qty: line.Qty, PriceRub: price,
			},
		)
	}
	return *result, true, nil
}

func fixtureQuote(quote FixtureQuoteDraft, ok bool) *FixtureQuoteDraft {
	if !ok {
		return nil
	}
	return &quote
}

func fixtureAdmission(admission entities.QualificationAdmission) FixtureAdmission {
	conditions := make([]FixtureCondition, 0, len(admission.Conditions))
	for _, condition := range admission.Conditions {
		conditions = append(
			conditions,
			FixtureCondition{
				Code:    condition.Code,
				Verdict: string(condition.Verdict),
				Note:    condition.Note,
			},
		)
	}
	return FixtureAdmission{
		State:           string(admission.State),
		Reason:          admission.Reason,
		Conditions:      conditions,
		EvaluationState: string(admission.EvaluationState),
	}
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
