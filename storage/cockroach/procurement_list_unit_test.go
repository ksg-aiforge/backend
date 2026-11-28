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

func TestTenderListProjectionNormalizesDefaultTupleAndVisibility(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   tenderListProjectionInput
		want tenderListProjection
	}{
		{
			name: "pending is visible and clears derived facts",
			in: tenderListProjectionInput{
				ProcurementStatus: "open", AnalysisPending: true, QualificationPresent: true,
				QualificationCurrent: true, AdmissionState: string(entities.QualificationAdmitted),
				EvaluationState: string(entities.QualificationEvaluationCurrent), NMC: nil,
				PaymentKind: "prepay", MatchCurrent: true, Vendors: []string{tenderListVendorKaspersky},
			},
			want: tenderListProjection{
				Visible: true, PublicStatus: "processing", QueueScore: 1, QueueNMC: 1,
				PaymentRisk: 3, VendorRisk: 1, Vendors: []string{}, StatusRank: 0,
			},
		},
		{
			name: "current admitted result has exact non-null tuple",
			in: tenderListProjectionInput{
				ProcurementStatus: "unknown", QualificationPresent: true, QualificationCurrent: true,
				AdmissionState:  string(entities.QualificationAdmitted),
				EvaluationState: string(entities.QualificationEvaluationCurrent), NMC: floatPtr(125000),
				PaymentKind: "prepay", MatchCurrent: true, Vendors: []string{tenderListVendorKaspersky},
				ContractFormat: "by_invoice", HasTechSpec: boolPtr(false),
			},
			want: tenderListProjection{
				Visible: true, PublicStatus: "new", Score: intPtr(3), QueueScore: -3,
				QueueNMC: -125000, PaymentRisk: 0, VendorRisk: 0, VendorSort: intPtr(9),
				Vendors: []string{tenderListVendorKaspersky}, StatusRank: 1,
			},
		},
		{
			name: "current excluded result is hidden",
			in: tenderListProjectionInput{
				ProcurementStatus: "open", QualificationPresent: true, QualificationCurrent: true,
				AdmissionState:  string(entities.QualificationExcluded),
				EvaluationState: string(entities.QualificationEvaluationCurrent),
			},
			want: tenderListProjection{
				PublicStatus: "new", QueueScore: 1, QueueNMC: 1,
				PaymentRisk: 3, VendorRisk: 1, Vendors: []string{}, StatusRank: 1,
			},
		},
		{
			name: "excluded stays hidden while the result is recomputed",
			in: tenderListProjectionInput{
				ProcurementStatus: "open", AnalysisPending: true, QualificationPresent: true,
				QualificationCurrent: false, AdmissionState: string(entities.QualificationExcluded),
			},
			want: tenderListProjection{
				PublicStatus: "processing", QueueScore: 1, QueueNMC: 1,
				PaymentRisk: 3, VendorRisk: 1, Vendors: []string{}, StatusRank: 0,
			},
		},
		{
			name: "admitted stays visible without a score while the result is recomputed",
			in: tenderListProjectionInput{
				ProcurementStatus: "open", AnalysisPending: true, QualificationPresent: true,
				QualificationCurrent: false, AdmissionState: string(entities.QualificationAdmitted),
				ContractFormat: "by_invoice", HasTechSpec: boolPtr(false),
			},
			want: tenderListProjection{
				Visible: true, PublicStatus: "processing", QueueScore: 1, QueueNMC: 1,
				PaymentRisk: 3, VendorRisk: 1, Vendors: []string{}, StatusRank: 0,
			},
		},
		{
			name: "a lot without any result yet is visible as processing",
			in:   tenderListProjectionInput{ProcurementStatus: "open", AnalysisPending: true},
			want: tenderListProjection{
				Visible: true, PublicStatus: "processing", QueueScore: 1, QueueNMC: 1,
				PaymentRisk: 3, VendorRisk: 1, Vendors: []string{}, StatusRank: 0,
			},
		},
		{
			name: "awaiting open is hidden even while pending",
			in: tenderListProjectionInput{
				ProcurementStatus: "awaiting_open", AnalysisPending: true, NMC: floatPtr(10),
			},
			want: tenderListProjection{
				PublicStatus: "processing", QueueScore: 1, QueueNMC: -10,
				PaymentRisk: 3, VendorRisk: 1, Vendors: []string{}, StatusRank: 0,
			},
		},
		{
			name: "review retains current matching filters without a score",
			in: tenderListProjectionInput{
				ProcurementStatus: "open", QualificationPresent: true, QualificationCurrent: true,
				AdmissionState:  string(entities.QualificationReview),
				EvaluationState: string(entities.QualificationEvaluationCurrent),
				PaymentKind:     "postpay", PaymentDays: intPtr(5), MatchCurrent: true,
				Vendors: []string{tenderListVendorKaspersky},
			},
			want: tenderListProjection{
				Visible: true, PublicStatus: "new", QueueScore: 1, QueueNMC: 1,
				PaymentRisk: 1, VendorRisk: 0, VendorSort: intPtr(9),
				Vendors: []string{tenderListVendorKaspersky}, StatusRank: 1,
			},
		},
		{
			name: "evaluation pending retains matching filters but not score",
			in: tenderListProjectionInput{
				ProcurementStatus: "open", QualificationPresent: true, QualificationCurrent: true,
				AdmissionState:  string(entities.QualificationAdmitted),
				EvaluationState: string(entities.QualificationEvaluationPending),
				PaymentKind:     "postpay", PaymentDays: intPtr(30), MatchCurrent: true,
				Vendors: []string{"other"},
			},
			want: tenderListProjection{
				Visible: true, PublicStatus: "processing", QueueScore: 1, QueueNMC: 1,
				PaymentRisk: 2, VendorRisk: 1, VendorSort: intPtr(1),
				Vendors: []string{"other"}, StatusRank: 0,
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, projectTenderListUnit(test.in))
		})
	}
}

func floatPtr(value float64) *float64 { return &value }

func intPtr(value int) *int { return &value }

func boolPtr(value bool) *bool { return &value }
