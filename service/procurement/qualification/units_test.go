package qualification

import (
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestAdmissionLotIDsMatchQualificationUnits(t *testing.T) {
	separateLotsKey := "Порядок подачи предложений"
	separateLotsKey = " " + separateLotsKey + " "
	tests := []struct {
		name       string
		lots       []entities.ProcurementLot
		properties map[string]string
		want       []string
	}{
		{name: "procedure without lots", want: []string{""}},
		{name: "single lot", lots: []entities.ProcurementLot{{ID: "lot-1"}}, want: []string{"lot-1"}},
		{name: "single empty lot id", lots: []entities.ProcurementLot{{}}, want: []string{""}},
		{
			name: "common submission",
			lots: []entities.ProcurementLot{{ID: "lot-1"}, {ID: "lot-2"}},
			want: []string{""},
		},
		{
			name:       "separate submission",
			lots:       []entities.ProcurementLot{{ID: "lot-1"}, {ID: "lot-2"}},
			properties: map[string]string{"Порядок подачи предложений": "По отдельным лотам"},
			want:       []string{"lot-1", "lot-2"},
		},
		{
			name:       "separate submission trims whitespace",
			lots:       []entities.ProcurementLot{{ID: "lot-1"}, {ID: "lot-2"}},
			properties: map[string]string{separateLotsKey: " По отдельным лотам "},
			want:       []string{"lot-1", "lot-2"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			card := entities.ProcurementCard{Lots: test.lots, Properties: test.properties}
			require.Equal(t, test.want, AdmissionLotIDs(card, SeparateLots(card)))
		})
	}
}
