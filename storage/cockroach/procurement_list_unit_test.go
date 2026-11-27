package cockroach

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestTenderListUnitsProjectsSeparateLotsAndExactFacts(t *testing.T) {
	t.Parallel()

	deadline := time.Date(2026, time.November, 29, 12, 0, 0, 0, time.FixedZone("MSK", 3*60*60))
	price := "120 500,50"
	secondPrice := "42 000"
	card := entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{
			Key: entities.ProcurementKey{Source: "clickmarket", ExternalID: "42"}, Number: "N-42",
			Title: "Общий заголовок", CustomerName: "Общий заказчик", Deadline: &deadline,
		},
		Currency: "руб.", Price: &price,
		Properties: map[string]string{"Порядок подачи предложений": " По отдельным лотам "},
		Lots: []entities.ProcurementLot{
			{ID: "a", Number: "2", Subject: "Ёж 2", Price: &price,
				Customers: []entities.ProcurementParty{{Name: "Заказчик А"}}},
			{ID: "b", Number: "10", Subject: "Astra 10", Price: &secondPrice},
			{ID: "c", Number: "11", Subject: "Без цены"},
		},
		Files: []entities.ProcurementFile{{ID: "spec", LotID: "a", Name: "ТЗ.pdf"}},
	}
	documents := []entities.QualificationDocument{{File: card.Files[0], State: "ready"}}

	units := tenderListUnits(card, documents)
	require.Len(t, units, 3)
	require.Equal(t, "click", units[0].PublicSource)
	require.Equal(t, "a", units[0].Lot)
	require.Equal(t, "Заказчик А", units[0].Customer)
	require.Equal(t, deadline.UnixNano(), units[0].DeadlineNano)
	require.InDelta(t, 120500.5, *units[0].NMC, 0.001)
	require.Equal(t, "2", *units[0].LotNumber)
	require.True(t, *units[0].HasTechSpec)
	require.Equal(t, "b", units[1].Lot)
	require.Equal(t, "Общий заказчик", units[1].Customer)
	require.InDelta(t, 42000.0, *units[1].NMC, 0.001)
	require.Nil(t, units[1].HasTechSpec)
	require.Nil(t, units[2].NMC)
}
