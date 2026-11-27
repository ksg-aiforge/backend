package cockroach

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/listing"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
)

type tenderListUnit struct {
	Lot            string
	PublicSource   string
	Number         string
	Title          string
	Customer       string
	PublishedNano  *int64
	DeadlineNano   int64
	NMC            *float64
	LotNumber      *string
	SearchText     string
	SourceSort     []byte
	TitleSort      []byte
	CustomerSort   []byte
	ContractFormat string
	HasTechSpec    *bool
}

func tenderListUnits(
	card entities.ProcurementCard,
	documents []entities.QualificationDocument,
) []tenderListUnit {

	if card.Deadline == nil {
		return nil
	}
	publicSource := tenderListSourceValue(card.Key.Source)
	var publishedNano *int64
	if card.PublishedAt != nil {
		value := card.PublishedAt.UnixNano()
		publishedNano = &value
	}
	result := make([]tenderListUnit, 0, len(card.Lots))
	for _, lotID := range qualification.AdmissionLotIDs(card, qualification.SeparateLots(card)) {
		title := card.Title
		customer := tenderListCardCustomer(card)
		var lotNumber *string
		unitCard := card
		if lotID != "" {
			for i := range card.Lots {
				lot := &card.Lots[i]
				if lot.ID != lotID {
					continue
				}
				title = lot.Subject
				if len(lot.Customers) > 0 {
					customer = lot.Customers[0].Name
				}
				unitCard.Price, unitCard.InitialPrice = lot.Price, nil
				value := lot.Number
				if value == "" {
					value = lot.ID
				}
				lotNumber = &value
				break
			}
		}
		result = append(result, tenderListUnit{
			Lot:            lotID,
			PublicSource:   publicSource,
			Number:         card.Number,
			Title:          title,
			Customer:       customer,
			PublishedNano:  publishedNano,
			DeadlineNano:   card.Deadline.UnixNano(),
			NMC:            tenderListCardNMC(unitCard),
			LotNumber:      lotNumber,
			SearchText:     strings.ToLower(strings.Join([]string{title, customer, card.Number}, " ")),
			SourceSort:     listing.TextSortKey(tenderListSourceLabel(publicSource)),
			TitleSort:      listing.TextSortKey(title),
			CustomerSort:   listing.TextSortKey(customer),
			ContractFormat: qualification.ContractFormat(card.Properties),
			HasTechSpec:    qualification.HasTechSpec(card, documents, lotID),
		})
	}
	return result
}

func (s *Storage) saveTenderListUnits(
	ctx context.Context,
	key entities.ProcurementKey,
	card entities.ProcurementCard,
	documents []entities.QualificationDocument,
) error {

	units := tenderListUnits(card, documents)
	lots := make([]string, len(units))
	for i, unit := range units {
		lots[i] = unit.Lot
	}
	if _, err := s.connection(ctx).ExecContext(ctx, `
		DELETE FROM procurement_list_unit
		WHERE (source,external_id)=($1,$2) AND NOT (lot=ANY($3::STRING[]))
	`, key.Source, key.ExternalID, lots); err != nil {
		return fmt.Errorf("deleting obsolete tender list units: %w", err)
	}
	for _, unit := range units {
		_, err := s.connection(ctx).ExecContext(ctx, `
			INSERT INTO procurement_list_unit (
				source,external_id,lot,public_source,number,title,customer,published_unix_nano,deadline_unix_nano,nmc,
				lot_number,search_text,source_sort,title_sort,customer_sort,contract_format,has_tech_spec
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
			ON CONFLICT (source,external_id,lot) DO UPDATE SET
				public_source=excluded.public_source, number=excluded.number, title=excluded.title,
				customer=excluded.customer, published_unix_nano=excluded.published_unix_nano,
				deadline_unix_nano=excluded.deadline_unix_nano, nmc=excluded.nmc, lot_number=excluded.lot_number,
				search_text=excluded.search_text, source_sort=excluded.source_sort,
				title_sort=excluded.title_sort, customer_sort=excluded.customer_sort,
				contract_format=excluded.contract_format, has_tech_spec=excluded.has_tech_spec
		`, key.Source, key.ExternalID, unit.Lot, unit.PublicSource, unit.Number, unit.Title, unit.Customer,
			unit.PublishedNano, unit.DeadlineNano, unit.NMC, unit.LotNumber, unit.SearchText, unit.SourceSort,
			unit.TitleSort, unit.CustomerSort, unit.ContractFormat, unit.HasTechSpec)
		if err != nil {
			return fmt.Errorf("saving tender list unit %q: %w", unit.Lot, err)
		}
	}
	return nil
}

func (s *Storage) saveTenderListSummaryUnit(
	ctx context.Context,
	summary entities.ProcurementSummary,
) error {

	card := entities.ProcurementCard{ProcurementSummary: summary}
	units := tenderListUnits(card, nil)
	if len(units) == 0 {
		_, err := s.connection(ctx).ExecContext(ctx, `
			DELETE FROM procurement_list_unit u USING procurement p
			WHERE (u.source,u.external_id)=(p.source,p.external_id)
			  AND (p.source,p.external_id)=($1,$2) AND coalesce(p.card_hash,'')=''
		`, summary.Key.Source, summary.Key.ExternalID)
		return err
	}
	unit := units[0]
	_, err := s.connection(ctx).ExecContext(ctx, `
		INSERT INTO procurement_list_unit (
			source,external_id,lot,public_source,number,title,customer,published_unix_nano,
			deadline_unix_nano,nmc,lot_number,search_text,source_sort,title_sort,customer_sort,
			contract_format,has_tech_spec
		)
		SELECT $1,$2,'',$3,$4,$5,$6,$7,$8,$9,NULL,$10,$11,$12,$13,$14,NULL
		FROM procurement p WHERE (p.source,p.external_id)=($1,$2) AND coalesce(p.card_hash,'')=''
		ON CONFLICT (source,external_id,lot) DO UPDATE SET
			public_source=excluded.public_source,number=excluded.number,title=excluded.title,
			customer=excluded.customer,published_unix_nano=excluded.published_unix_nano,
			deadline_unix_nano=excluded.deadline_unix_nano,nmc=excluded.nmc,
			search_text=excluded.search_text,source_sort=excluded.source_sort,title_sort=excluded.title_sort,
			customer_sort=excluded.customer_sort,contract_format=excluded.contract_format,
			has_tech_spec=NULL
	`, summary.Key.Source, summary.Key.ExternalID, unit.PublicSource, unit.Number, unit.Title, unit.Customer,
		unit.PublishedNano, unit.DeadlineNano, unit.NMC, unit.SearchText, unit.SourceSort, unit.TitleSort,
		unit.CustomerSort, unit.ContractFormat)
	if err != nil {
		return fmt.Errorf("saving tender list summary unit: %w", err)
	}
	return nil
}

func tenderListCardCustomer(card entities.ProcurementCard) string {
	if card.CustomerName != "" {
		return card.CustomerName
	}
	return card.Organizer.Name
}

func tenderListCardNMC(card entities.ProcurementCard) *float64 {
	price := card.Price
	if price == nil {
		price = card.InitialPrice
	}
	if price == nil || !tenderListRUB(card.Currency) {
		return nil
	}
	amount, err := strconv.ParseFloat(strings.ReplaceAll(strings.Join(strings.Fields(*price), ""), ",", "."), 64)
	if err != nil || amount <= 0 {
		return nil
	}
	return &amount
}

func tenderListRUB(currency string) bool {
	switch strings.ToLower(strings.TrimSpace(currency)) {
	case "rub", "rur", "₽", "руб", "руб.", "российский рубль":
		return true
	default:
		return false
	}
}

func tenderListSourceValue(source string) string {
	switch source {
	case "clickmarket":
		return "click"
	case "sberb2b":
		return "sber"
	default:
		return source
	}
}

func tenderListSourceLabel(source string) string {
	labels := map[string]string{
		"tektorg": "ТЭК-Торг", "click": "Click", "bidzaar": "Bidzaar", "rts": "РТС",
		"mosreg": "Мосрег", "sber": "Сбербанк", "roseltorg": "Росэлторг", "fabrikant": "Фабрикант",
	}
	if label := labels[source]; label != "" {
		return label
	}
	return source
}
