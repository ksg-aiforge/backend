package tektorg

import (
	"encoding/xml"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

type response struct {
	Total       *int        `xml:"totalProcedures"`
	CurrentPage *int        `xml:"currentPage"`
	TotalPages  int         `xml:"totalPage"`
	Section     string      `xml:"sectionCode"`
	Procedures  []procedure `xml:"procedures>procedure"`
}

func decodeResponse(body []byte) (response, error) {
	var result struct {
		XMLName xml.Name  `xml:"Envelope"`
		Fault   *struct{} `xml:"Body>Fault"`
		Data    *response `xml:"Body>proceduresResponse"`
	}
	if err := xml.Unmarshal(body, &result); err != nil {
		return response{}, fmt.Errorf("decoding TEK-Torg response: %w", err)
	}
	if result.Fault != nil || result.Data == nil || result.Data.Total == nil || result.Data.Section != sectionMarket {
		return response{}, errors.New("TEK-Torg returned no valid market response")
	}

	return *result.Data, nil
}

func (r response) checkPage(page int) error {
	if r.CurrentPage == nil {
		return errors.New("TEK-Torg returned no page number")
	}
	if *r.Total == 0 && len(r.Procedures) == 0 && page == 1 {
		return nil
	}
	if r.TotalPages < page || *r.CurrentPage != page || len(r.Procedures) == 0 || len(r.Procedures) > *r.Total {
		return fmt.Errorf("TEK-Torg returned an incomplete page %d", page)
	}

	return nil
}

type party struct {
	Name string `xml:"fullName"`
	INN  string `xml:"inn"`
}

type document struct {
	ID   string `xml:"id"`
	Name string `xml:"filename"`
	URL  string `xml:"file"`
}

type lot struct {
	ID           string     `xml:"remoteId"`
	Number       string     `xml:"number"`
	Subject      string     `xml:"subject"`
	Price        string     `xml:"startPrice"`
	UnknownPrice bool       `xml:"startPriceUndefined"`
	Status       string     `xml:"status"`
	Customers    []party    `xml:"customers>customer"`
	Documents    []document `xml:"documents>document"`
	Units        []lotUnit  `xml:"lotUnits>unit"`
}

type lotUnit struct {
	ID       string `xml:"id"`
	Name     string `xml:"name"`
	Quantity string `xml:"quantity"`
	Code     string `xml:"okpd2_code"`
	Unit     string `xml:"okeiCode"`
}

type procedure struct {
	Number    string     `xml:"registryNumber"`
	EISNumber string     `xml:"eisRegistryNumber"`
	URL       string     `xml:"url_to_showcase"`
	Title     string     `xml:"title"`
	Published string     `xml:"datePublished"`
	Updated   string     `xml:"dateUpdated"`
	Deadline  string     `xml:"dateEndRegistration"`
	Archived  string     `xml:"dateArchived"`
	Kind      string     `xml:"procedureType>title"`
	Currency  string     `xml:"currency"`
	Organizer party      `xml:"organizer"`
	Documents []document `xml:"documents>document"`
	Lots      []lot      `xml:"lots>lot"`
}

func (p procedure) summary() (entities.ProcurementSummary, error) {
	number := strings.TrimSpace(p.Number)
	if number == "" {
		return entities.ProcurementSummary{}, errors.New("TEK-Torg procedure has no registry number")
	}
	status, original := p.status()

	return entities.ProcurementSummary{
		Key:            entities.ProcurementKey{Source: ID, ExternalID: number},
		Number:         number,
		URL:            p.URL,
		Title:          p.Title,
		Status:         status,
		OriginalStatus: original,
		PublishedAt:    date(p.Published),
		UpdatedAt:      date(p.Updated),
		Deadline:       date(p.Deadline),
	}, nil
}

func (p procedure) status() (entities.ProcurementStatus, string) {
	if date(p.Archived) != nil {
		return entities.ProcurementStatusClosed, "Архив"
	}

	closed := 0
	raw := make([]string, 0, len(p.Lots))
	for _, lot := range p.Lots {
		raw = append(raw, lot.Status)
		normalized := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(lot.Status), "ё", "е"))
		switch {
		case strings.Contains(normalized, "прием заявок"):
			return entities.ProcurementStatusOpen, lot.Status
		case normalized == "работа комиссии",
			strings.Contains(normalized, "архив"),
			strings.Contains(normalized, "отмен"),
			strings.Contains(normalized, "заверш"):
			closed++
		}
	}
	if closed > 0 && closed == len(p.Lots) {
		return entities.ProcurementStatusClosed, strings.Join(raw, ", ")
	}

	return entities.ProcurementStatusUnknown, strings.Join(raw, ", ")
}

func (p procedure) record() (entities.ProcurementCard, error) {
	summary, err := p.summary()
	if err != nil {
		return entities.ProcurementCard{}, err
	}

	card := entities.ProcurementCard{
		ProcurementSummary:  summary,
		Organizer:           entities.ProcurementParty{Name: p.Organizer.Name, INN: p.Organizer.INN},
		Kind:                p.Kind,
		Currency:            p.Currency,
		AttachmentsComplete: true,
	}
	if p.EISNumber != "" {
		card.Properties = map[string]string{"eisRegistryNumber": p.EISNumber}
	}
	card.Files = appendDocuments(card.Files, "", p.Documents)
	for _, sourceLot := range p.Lots {
		mapped := sourceLot.record()
		card.Lots = append(card.Lots, mapped)
		card.Files = appendDocuments(card.Files, mapped.ID, sourceLot.Documents)
	}
	if len(card.Lots) == 1 {
		card.Price = card.Lots[0].Price
	}

	return card, nil
}

func (l lot) record() entities.ProcurementLot {
	id := l.ID
	if id == "" {
		id = l.Number
	}
	record := entities.ProcurementLot{
		ID: id, Number: l.Number, Subject: l.Subject, OriginalStatus: l.Status,
	}
	if amount, ok := new(big.Rat).SetString(l.Price); !l.UnknownPrice && ok && amount.Sign() > 0 {
		record.Price = &l.Price
	}

	for _, customer := range l.Customers {
		record.Customers = append(record.Customers, entities.ProcurementParty{Name: customer.Name, INN: customer.INN})
	}
	for index, item := range l.Units {
		var quantity *string
		if item.Quantity != "" {
			quantity = &item.Quantity
		}
		// The registry gives units no ID, so the position in the lot identifies it.
		itemID := item.ID
		if itemID == "" {
			itemID = fmt.Sprintf("%s-%d", record.ID, index+1)
		}
		record.Items = append(record.Items, entities.ProcurementItem{
			ID: itemID, Name: item.Name, OKPD2: item.Code, Unit: unitName(item.Unit), Quantity: quantity,
		})
	}

	return record
}

// unitName names the most common OKEI codes; any other code is kept as "ОКЕИ <code>".
func unitName(code string) string {
	code = strings.TrimSpace(code)
	switch code {
	case "":
		return ""
	case "003":
		return "мм"
	case "004":
		return "см"
	case "006":
		return "м"
	case "008":
		return "км"
	case "055":
		return "м²"
	case "112":
		return "л"
	case "113":
		return "м³"
	case "163":
		return "г"
	case "166":
		return "кг"
	case "168":
		return "т"
	case "356":
		return "ч"
	case "359":
		return "сут"
	case "362":
		return "мес"
	case "366":
		return "год"
	case "625":
		return "лист"
	case "704":
		return "набор"
	case "715":
		return "пара"
	case "736":
		return "рулон"
	case "778":
		return "упак"
	case "796":
		return "шт"
	case "839":
		return "компл"
	case "876":
		return "усл. ед."
	default:
		return "ОКЕИ " + code
	}
}

func appendDocuments(files []entities.ProcurementFile, lotID string, items []document) []entities.ProcurementFile {
	for _, file := range items {
		files = append(files, entities.ProcurementFile{ID: file.ID, LotID: lotID, Name: file.Name, URL: file.URL})
	}

	return files
}

func date(value string) *time.Time {
	parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value))
	if err != nil {
		return nil
	}
	utc := parsed.UTC()
	return &utc
}
