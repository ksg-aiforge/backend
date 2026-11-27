package procurement

import (
	"context"
	"encoding/base64"
	"fmt"
	"strconv"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
)

// FixtureStore reads a consistent snapshot that can be rendered by the frontend mock adapter.
type FixtureStore interface {
	RunInReadTx(context.Context, func(context.Context) error) error
	ReadFixtures(context.Context, entities.ProcurementFixtureSettings, time.Time, int) ([]entities.ProcurementFixtureRecord, error)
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
	Items                 []FixtureItem      `json:"items,omitempty"`
	Files                 []FixtureFileRef   `json:"files,omitempty"`
	QuoteDraft            *FixtureQuoteDraft `json:"quoteDraft,omitempty"`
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
	Kind string `json:"kind"`
	Days *int   `json:"days"`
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
	Name     string  `json:"name"`
	Qty      int64   `json:"qty"`
	PriceRub float64 `json:"priceRub"`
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

func NewFixtureExporter(store FixtureStore, settings entities.ProcurementFixtureSettings) *FixtureExporter {
	return &FixtureExporter{store: store, settings: settings}
}

func (e *FixtureExporter) Export(ctx context.Context, snapshotAt time.Time, limit int) (FixtureFile, error) {
	if limit <= 0 {
		return FixtureFile{}, fmt.Errorf("fixture export limit must be positive")
	}
	result := FixtureFile{SnapshotAt: snapshotAt.UTC(), Items: []FixtureTender{}}
	err := e.store.RunInReadTx(ctx, func(txCtx context.Context) error {
		result.Items = []FixtureTender{}
		records, err := e.store.ReadFixtures(txCtx, e.settings, snapshotAt, limit)
		if err != nil {
			return err
		}
		for _, record := range records {
			item, convertErr := fixtureTender(record)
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

func fixtureTender(record FixtureRecord) (FixtureTender, error) {
	card := record.Input.Card
	if card.Deadline == nil {
		return FixtureTender{}, fmt.Errorf("fixture %s/%s has no deadline", card.Key.Source, card.Key.ExternalID)
	}
	match := MatchingResult{State: "not_started", Items: []MatchedItem{}}
	if len(record.MatchRows) > 0 {
		var err error
		match, err = assembleMatch(record.MatchRows, qualification.MatchingCeiling(card, record.Admission))
		if err != nil {
			return FixtureTender{}, fmt.Errorf("assembling saved matching result: %w", err)
		}
	}
	nmc, err := fixtureNMC(card, record.Admission)
	if err != nil {
		return FixtureTender{}, err
	}
	items := fixtureItems(card, record.Admission.LotID, match)
	quote, err := fixtureQuoteDraft(match.QuoteDraft)
	if err != nil {
		return FixtureTender{}, err
	}
	lotNumber := fixtureLotNumber(card, record.Admission.LotID)
	return FixtureTender{
		ID:       fixtureID(card.Key, record.Admission.LotID),
		Listings: []FixtureListing{{Source: fixtureSource(card.Key.Source), Number: card.Number, URL: fixtureURL(card)}},
		Title:    fixtureTitle(card, record.Admission.LotID), Customer: FixtureCustomer{Name: fixtureCustomer(card).Name, INN: fixtureCustomer(card).INN},
		NMC: nmc, PublishedAt: fixturePublishedAt(card, record.ObservedAt), DeadlineAt: card.Deadline.UTC(), DeadlineTZVerified: false,
		MayExtend: false, Status: "new", Vendors: []string{}, Payment: FixturePayment{Kind: "unknown", Days: nil},
		PaymentTerms: nil, ContractFormat: "unknown", HasTechSpec: nil, SMBOnly: fixtureSMBOnly(card),
		SimplifiedSubmission: nil, SoftwareSubject: nil, LotNumber: lotNumber, OfferValidityDays: nil,
		RequiredDeliveryDays: nil, DeliveryDaysConfirmed: nil, QuotePrep: match.State, Items: items,
		Files: fixtureFiles(card, record.Admission.LotID), QuoteDraft: quote, Admission: fixtureAdmission(record.Admission),
	}, nil
}

func fixtureID(key entities.ProcurementKey, lot string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(key.Source + "\x1f" + key.ExternalID + "\x1f" + lot))
}

func fixturePublishedAt(card entities.ProcurementCard, observedAt time.Time) time.Time {
	if card.PublishedAt != nil {
		return card.PublishedAt.UTC()
	}
	return observedAt.UTC()
}

func fixtureSource(source string) string {
	switch source {
	case "clickmarket":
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

func fixtureCustomer(card entities.ProcurementCard) entities.ProcurementParty {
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

func fixtureNMC(card entities.ProcurementCard, admission entities.QualificationAdmission) (FixtureNMC, error) {
	price := qualification.MatchingCeiling(card, admission)
	if price == nil || *price == "" {
		return FixtureNMC{AmountRub: nil, State: "absent", VAT: "unknown"}, nil
	}
	amount, err := strconv.ParseFloat(*price, 64)
	if err != nil || amount <= 0 {
		return FixtureNMC{}, fmt.Errorf("parsing NMC %q: %w", *price, err)
	}
	return FixtureNMC{AmountRub: &amount, State: "known", VAT: "unknown"}, nil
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
			price, err := item.CatalogMatch.Price.Float64()
			if err == nil {
				result.CatalogMatch = &FixtureCatalogMatch{SKU: item.CatalogMatch.SKU, Name: item.CatalogMatch.Name, PriceRub: price}
			}
		}
		items = append(items, result)
	}
	if match.QuoteDraft != nil {
		for _, line := range match.QuoteDraft.Lines {
			price, err := line.Price.Float64()
			if err != nil {
				continue
			}
			items = append(items, FixtureItem{
				Name: line.Name, Qty: float64(line.Qty),
				CatalogMatch: &FixtureCatalogMatch{SKU: line.SKU, Name: line.Name, PriceRub: price},
			})
		}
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

func fixtureQuoteDraft(draft *QuoteDraft) (*FixtureQuoteDraft, error) {
	if draft == nil {
		return nil, nil
	}
	total, err := draft.Total.Float64()
	if err != nil {
		return nil, fmt.Errorf("parsing matching draft total: %w", err)
	}
	result := &FixtureQuoteDraft{Lines: make([]FixtureQuoteLine, 0, len(draft.Lines)), TotalRub: total, CreatedAt: draft.CreatedAt.UTC()}
	for _, line := range draft.Lines {
		price, parseErr := line.Price.Float64()
		if parseErr != nil {
			return nil, fmt.Errorf("parsing matching draft price: %w", parseErr)
		}
		result.Lines = append(result.Lines, FixtureQuoteLine{Name: line.Name, Qty: line.Qty, PriceRub: price})
	}
	return result, nil
}

func fixtureAdmission(admission entities.QualificationAdmission) FixtureAdmission {
	conditions := make([]FixtureCondition, 0, len(admission.Conditions))
	for _, condition := range admission.Conditions {
		conditions = append(conditions, FixtureCondition{Code: condition.Code, Verdict: string(condition.Verdict), Note: condition.Note})
	}
	return FixtureAdmission{State: string(admission.State), Reason: admission.Reason, Conditions: conditions,
		EvaluationState: string(admission.EvaluationState)}
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
