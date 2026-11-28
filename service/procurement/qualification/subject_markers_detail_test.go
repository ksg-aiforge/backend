package qualification

import (
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

// Observability: a rejected "no" explains which sign and in which place of the lot text stopped it.
func TestSubjectNoMarkerDetail(t *testing.T) {
	cases := []struct {
		name        string
		card        entities.ProcurementCard
		kind, place string
	}{
		{"description latin", reviewCard("Поставка товара", "", [2]string{"Офисный пакет", "Microsoft Office 2021"}),
			markerKindDescLatin, markerPlacePosition},
		{"card description latin", reviewCard("Поставка товара", "description: Microsoft Office"),
			markerKindDescLatin, markerPlaceDescription},
		{"name stem", reviewCard("Хостинг сайта", ""), markerKindNameStem, markerPlaceName},
		{"strong stem", reviewCard("Поставка лицензий", ""), markerKindStrongStem, markerPlaceName},
		{"latin long", reviewCard("Поставка Kaspersky", ""), markerKindLatinLong, markerPlaceName},
		{"latin short", reviewCard("Поставка VPN", ""), markerKindLatinShort, markerPlaceName},
		{"abbreviation", reviewCard("Поставка ГИС", ""), markerKindAbbr, markerPlaceName},
		{"quoted product", reviewCard("Доработка модуля «Зарплата»", ""), markerKindQuotedProduct, markerPlaceName},
	}
	for _, tc := range cases {
		set := reviewSet(tc.card)
		finding := noFinding(set.Fragments[0].ID, "Поставка", "1")[0]
		kind, place := SubjectNoMarkerDetail(finding, set)
		require.Equal(t, tc.kind, kind, tc.name)
		require.Equal(t, tc.place, place, tc.name)
	}
	kind, place := SubjectNoMarkerDetail(noFinding("e1", "Ремонт кровли здания", "1")[0],
		reviewSet(reviewCard("Ремонт кровли здания", "")))
	require.Empty(t, kind)
	require.Empty(t, place)
}
