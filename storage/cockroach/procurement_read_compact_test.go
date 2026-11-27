package cockroach

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
)

type tenderTechSpecCase struct {
	name string
	want bool
}

func tenderTechSpecCases() []tenderTechSpecCase {
	return []tenderTechSpecCase{
		{name: "ТЗ", want: true},
		{name: "Документ_ТЗ_final.pdf", want: true},
		{name: "тз-описание.docx", want: true},
		{name: "Техническое задание.pdf", want: true},
		{name: "ТЁХЗАДАНИЕ.doc", want: true},
		{name: "т.з..pdf", want: false},
		{name: "атз.pdf", want: true},
		{name: "тз1.pdf", want: false},
		{name: "1тз.pdf", want: false},
	}
}

func TestTenderListCardMapsSummaryFieldsWithoutHeavyDetails(t *testing.T) {
	published := time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC)
	deadline := published.Add(8 * time.Hour)
	initialPrice, lotPrice := "900000", "450000"
	smb := false
	packed, err := json.Marshal(entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{
			Number: "42", URL: "https://example.test/list/42", Channel: "public",
			CardURL: "https://example.test/42", Title: "Software", Status: entities.ProcurementStatusClosed,
			OriginalStatus: "Прием заявок", PublishedAt: &published, Deadline: &deadline,
			InitialPrice: &initialPrice, SmallBusinessesOnly: &smb, CustomerName: "Customer",
		},
		Kind: "request", Organizer: entities.ProcurementParty{Name: "Organizer", INN: "7700000000"},
		Currency: "RUB", Lots: []entities.ProcurementLot{{
			ID: "lot-1", Number: "1", Subject: "License", Price: &lotPrice, OriginalStatus: "active",
			Customers: []entities.ProcurementParty{{Name: "Lot customer"}},
		}},
	})
	require.NoError(t, err)
	row := tenderListBaseRow{
		Source: "tektorg", ExternalID: "42", Status: entities.ProcurementStatusOpen,
		Card: packed, ContractFormat: "by_invoice",
	}

	card, err := tenderListCard(row)
	require.NoError(t, err)
	require.Equal(t, entities.ProcurementKey{Source: "tektorg", ExternalID: "42"}, card.Key)
	require.Equal(t, "Software", card.Title)
	require.Equal(t, &deadline, card.Deadline)
	require.Equal(t, "Organizer", card.Organizer.Name)
	require.Empty(t, card.Properties, "list projection must return only the derived contract format")
	require.Equal(t, "by_invoice", row.ContractFormat)
	require.Len(t, card.Lots, 1)
	require.Equal(t, "Lot customer", card.Lots[0].Customers[0].Name)
	require.Empty(t, card.Lots[0].Items)
	require.Empty(t, card.Lots[0].DeliveryPlaces)
	require.Empty(t, card.Files)
	require.Empty(t, card.Raw)
}

func TestTenderListHiddenCardSkipsPayloadDecoding(t *testing.T) {
	card, err := tenderListCard(tenderListBaseRow{
		Source: "source", ExternalID: "hidden", Card: []byte("not-json"), ListHidden: true,
	})
	require.NoError(t, err)
	require.Empty(t, card)
}

func TestTenderListSnapshotKeepsOnlyCompactCardAndExactDocumentIdentity(t *testing.T) {
	separateLotsKey := "Порядок подачи предложений"
	separateLotsKey = " " + separateLotsKey + " "
	card := entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{Title: "Software"},
		Lots: []entities.ProcurementLot{{
			ID: "lot-1", Subject: "License", Items: []entities.ProcurementItem{{Description: "heavy item"}},
			DeliveryPlaces: []string{"heavy delivery"},
		}},
		Files: []entities.ProcurementFile{
			{LotID: "lot-1", Name: "Expected", URL: "https://example.test/file?document=expected"},
			{LotID: "lot-1", Name: "Extra", URL: "https://example.test/file?document=extra"},
		},
		Properties: map[string]string{
			separateLotsKey: " По отдельным лотам ",
			"Договор":       "Шаблон заказчика",
			"Heavy":         "unrelated long property",
		},
	}

	snapshot := newTenderListSnapshot(card)
	require.Empty(t, snapshot.Card.Files)
	require.Empty(t, snapshot.Card.Properties)
	require.Empty(t, snapshot.Card.Lots[0].Items)
	require.Empty(t, snapshot.Card.Lots[0].DeliveryPlaces)
	require.True(t, snapshot.SeparateLots)
	require.Equal(t, "customer_template", snapshot.ContractFormat)
	require.Len(t, snapshot.Documents, 2)
	require.NotEqual(t, snapshot.Documents[0].Key, snapshot.Documents[1].Key)
}

func TestTenderListTechSpecLotsUsesExactDocumentNames(t *testing.T) {
	card := entities.ProcurementCard{
		Lots:  []entities.ProcurementLot{{ID: "lot-1"}, {ID: "lot-2"}},
		Files: []entities.ProcurementFile{{Name: "General terms.pdf"}},
	}
	require.Empty(t, tenderListTechSpecLots(card, nil))

	card.Files[0].Name = "Техническое задание.pdf"
	require.Equal(t, []string{""}, tenderListTechSpecLots(card, nil))

	card.Files[0].Name = "General terms.pdf"
	documents := []entities.QualificationDocument{
		{File: entities.ProcurementFile{Name: "General terms.pdf"}, State: "ready"},
		{File: entities.ProcurementFile{LotID: "lot-2", Name: "ТЗ lot 2.pdf"}, State: "ready"},
	}
	require.Equal(t, []string{"lot-2"}, tenderListTechSpecLots(card, documents))
}

func TestTenderListCompactQueries(t *testing.T) {
	store := procurementTestStore(t)
	rows, err := store.readTenderListBaseRows(t.Context(), "qualification-v1")
	require.NoError(t, err)
	documents, err := store.readTenderListDocumentFacts(t.Context(), nil)
	require.NoError(t, err)
	_ = rows
	_ = documents

	tests := tenderTechSpecCases()
	names := make([]string, 0, len(tests))
	for _, test := range tests {
		names = append(names, test.name)
	}
	var classified []struct {
		Name        string `db:"name"`
		HasTechSpec bool   `db:"has_tech_spec"`
	}
	err = store.db.SelectContext(t.Context(), &classified, `
		SELECT name,
			lower(replace(replace(name, 'ё', 'е'), 'Ё', 'Е')) LIKE '%техническ%'
			OR lower(replace(replace(name, 'ё', 'е'), 'Ё', 'Е')) LIKE '%техзадан%'
			OR lower(replace(replace(name, 'ё', 'е'), 'Ё', 'Е')) ~ '(^|[^[:alnum:]])тз([^[:alnum:]]|$)'
			AS has_tech_spec
		FROM unnest($1::STRING[]) AS names(name)
	`, names)
	require.NoError(t, err)
	byName := make(map[string]bool, len(classified))
	for _, row := range classified {
		byName[row.Name] = row.HasTechSpec
	}
	for _, test := range tests {
		require.Equal(t, test.want, byName[test.name], test.name)
	}

	contractCases := []struct {
		properties map[string]string
		want       string
	}{
		{properties: map[string]string{}, want: "unknown"},
		{properties: map[string]string{"Оплата": "по счёту"}, want: "by_invoice"},
		{
			properties: map[string]string{"Оплата": "по счету", "Договор": "наш шаблон поставщика"},
			want:       "supplier_template",
		},
		{
			properties: map[string]string{
				"Оплата": "по счету", "Поставщик": "договор по нашему шаблону",
				"Заказчик": "договор по шаблону покупателя",
			},
			want: "customer_template",
		},
	}
	for _, test := range contractCases {
		properties, marshalErr := json.Marshal(test.properties)
		require.NoError(t, marshalErr)
		var got string
		err = store.db.GetContext(t.Context(), &got, `
			SELECT CASE
				WHEN EXISTS (SELECT 1 FROM jsonb_each_text($1::JSONB) AS property
					WHERE lower(replace(replace(property.key || ' ' || property.value, 'ё', 'е'), 'Ё', 'Е')) LIKE '%договор%'
					  AND (lower(property.key || ' ' || property.value) LIKE '%заказчик%'
					       OR lower(property.key || ' ' || property.value) LIKE '%покупател%'))
					THEN 'customer_template'
				WHEN EXISTS (SELECT 1 FROM jsonb_each_text($1::JSONB) AS property
					WHERE lower(replace(replace(property.key || ' ' || property.value, 'ё', 'е'), 'Ё', 'Е')) LIKE '%договор%'
					  AND (lower(property.key || ' ' || property.value) LIKE '%поставщик%'
					       OR lower(property.key || ' ' || property.value) LIKE '%наш шаблон%'))
					THEN 'supplier_template'
				WHEN EXISTS (SELECT 1 FROM jsonb_each_text($1::JSONB) AS property
					WHERE lower(replace(replace(property.key || ' ' || property.value, 'ё', 'е'), 'Ё', 'Е')) LIKE '%по счет%'
					   OR (lower(replace(replace(property.key || ' ' || property.value, 'ё', 'е'), 'Ё', 'Е')) LIKE '%счет%'
					       AND lower(replace(replace(property.key || ' ' || property.value, 'ё', 'е'), 'Ё', 'Е')) LIKE '%без договор%'))
					THEN 'by_invoice'
				ELSE 'unknown'
			END
		`, string(properties))
		require.NoError(t, err)
		require.Equal(t, test.want, got)
	}
}

func TestTenderDocumentHasTechSpecMatchesQualificationBoundary(t *testing.T) {
	for _, test := range tenderTechSpecCases() {
		t.Run(test.name, func(t *testing.T) {
			card := entities.ProcurementCard{
				Files: []entities.ProcurementFile{{Name: test.name}}, AttachmentsComplete: true,
			}
			documents := []entities.QualificationDocument{{
				File: entities.ProcurementFile{Name: test.name}, State: "ready",
			}}
			got := qualification.HasTechSpec(card, documents, "")
			require.NotNil(t, got)
			require.Equal(t, test.want, *got)
		})
	}
}
