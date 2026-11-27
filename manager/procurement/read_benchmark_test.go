package procurement

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestTenderReadManagerListPageAllocations(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	manager := NewTenderReadManager(
		&tenderReadStore{procedures: benchmarkTenderProcedures(now, 13_668)},
		entities.ProcurementFixtureSettings{QualificationVersion: "qualification-v1"},
	)
	query := TenderReadQuery{Page: 1, PageSize: 50}
	ctx := context.Background()

	allocations := testing.AllocsPerRun(1, func() {
		_, err := manager.List(ctx, now, query)
		require.NoError(t, err)
	})

	require.Less(t, allocations, 50_000.0)
}

func TestTenderReadManagerLateMaterializationMatchesEagerContract(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	procedures := benchmarkTenderProcedures(now, 13_668)
	archived := readProcedure("archived", now.Add(-31*24*time.Hour), admission("", entities.QualificationAdmitted))
	archived.Card.Title = "Архивная закупка"
	procedures = append(procedures, archived)
	settings := entities.ProcurementFixtureSettings{QualificationVersion: "qualification-v1"}
	manager := NewTenderReadManager(&tenderReadStore{procedures: procedures}, settings)

	type contractCase struct {
		name   string
		query  TenderReadQuery
		total  int
		digest string
	}
	cases := []contractCase{
		{"default", TenderReadQuery{Page: 1, PageSize: 50}, 7_567,
			"0e2c7a6f2d48a5bceb5c38a7aa177a76f4cf4d475f6d201527683c1e47725627"},
		{"text", TenderReadQuery{Text: "00042", Page: 1, PageSize: 50}, 1,
			"0db1c6778d5a773323af1d42c32108bf3f4b0d632594fa91dabdd649aca4fd52"},
		{"source", TenderReadQuery{Sources: []string{"tektorg"}, Page: 2, PageSize: 50}, 7_567,
			"347171a4ed2b01a4e6a9b73b273fe557ff66ae155a8ae4653f23bd5ba69401ed"},
		{"status", TenderReadQuery{Statuses: []string{"processing"}, Page: 2, PageSize: 50}, 1_367,
			"e42715070733f99f7f030fe0092e98f556fb19d56682b0da93c0547da9e624e5"},
		{"score", TenderReadQuery{Scores: []string{"3", "none"}, Page: 3, PageSize: 50}, 7_567,
			"e852bf4d1408f6b87d63c11c3a48c51adfa4680351f5122e37344c41646a4c81"},
		{"vendor", TenderReadQuery{Vendors: []string{"kaspersky"}, Page: 3, PageSize: 50}, 7_567,
			"e852bf4d1408f6b87d63c11c3a48c51adfa4680351f5122e37344c41646a4c81"},
		{"nmc", TenderReadQuery{
			NMCMin: floatPtr(100_100), NMCMax: floatPtr(100_500), Page: 2, PageSize: 50,
		}, 401, "69160c38f7a73b0020c9e377d09b2dade84fe0c778bfbc7b5908d8d5c9aa5b57"},
		{"archive", TenderReadQuery{IncludeArchived: true, Page: 1, PageSize: 50}, 7_568,
			"0e2c7a6f2d48a5bceb5c38a7aa177a76f4cf4d475f6d201527683c1e47725627"},
	}
	from := now.Add(12 * time.Hour).Format(time.RFC3339)
	to := now.Add(36 * time.Hour).Format(time.RFC3339)
	cases = append(cases, contractCase{
		"deadline-filter",
		TenderReadQuery{DeadlineFrom: &from, DeadlineTo: &to, Page: 2, PageSize: 50},
		1_900,
		"59dbe820a4dde0591d7347f93a447a74f0341e0172836c4ef8f34c38df3fdc60",
	})
	sortDigests := map[string][2]string{
		"score": {
			"e852bf4d1408f6b87d63c11c3a48c51adfa4680351f5122e37344c41646a4c81",
			"e852bf4d1408f6b87d63c11c3a48c51adfa4680351f5122e37344c41646a4c81",
		},
		"deadline": {
			"8d398238cab7d3c76ad2a2caa34e12c61237ad01406e0a6322769a21a92fb343",
			"c649b2276bdaf58ce11e903a4cd2f93232578bc7ec0a6d4f43f465ade6b87ec8",
		},
		"nmc": {
			"bbd9c502587cce0d8bb899ebff19458fbcd808f3124e279341ae698aa2d86a22",
			"2079e0549783264813827c00d7d54b9e6a0dd418e4319ff97db942282613c770",
		},
		"offer": {
			"e852bf4d1408f6b87d63c11c3a48c51adfa4680351f5122e37344c41646a4c81",
			"e852bf4d1408f6b87d63c11c3a48c51adfa4680351f5122e37344c41646a4c81",
		},
		"published": {
			"8d398238cab7d3c76ad2a2caa34e12c61237ad01406e0a6322769a21a92fb343",
			"c649b2276bdaf58ce11e903a4cd2f93232578bc7ec0a6d4f43f465ade6b87ec8",
		},
		"title": {
			"bbd9c502587cce0d8bb899ebff19458fbcd808f3124e279341ae698aa2d86a22",
			"2079e0549783264813827c00d7d54b9e6a0dd418e4319ff97db942282613c770",
		},
		"vendor": {
			"e852bf4d1408f6b87d63c11c3a48c51adfa4680351f5122e37344c41646a4c81",
			"e852bf4d1408f6b87d63c11c3a48c51adfa4680351f5122e37344c41646a4c81",
		},
		"customer": {
			"66b58e60b99aee64468816f3d77f35c542f8f2bd285f2ab79bbc3e113397f7af",
			"a3e9e8301d4e06a05c795f6391d242dc8e7552520bfb8cac831578468481cd2f",
		},
		"source": {
			"e852bf4d1408f6b87d63c11c3a48c51adfa4680351f5122e37344c41646a4c81",
			"e852bf4d1408f6b87d63c11c3a48c51adfa4680351f5122e37344c41646a4c81",
		},
		"status": {
			"2079e0549783264813827c00d7d54b9e6a0dd418e4319ff97db942282613c770",
			"e852bf4d1408f6b87d63c11c3a48c51adfa4680351f5122e37344c41646a4c81",
		},
	}
	for _, key := range []string{
		"score", "deadline", "nmc", "offer", "published", "title", "vendor", "customer", "source", "status",
	} {
		for index, direction := range []string{"asc", "desc"} {
			cases = append(cases, contractCase{
				name: key + ":" + direction,
				query: TenderReadQuery{
					Sort: TenderSort{Key: key, Direction: direction}, Page: 3, PageSize: 50,
				},
				total:  7_567,
				digest: sortDigests[key][index],
			})
		}
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got, err := manager.List(t.Context(), now, test.query)
			require.NoError(t, err)
			require.Equal(t, test.total, got.Total)
			encoded, err := json.Marshal(got.Items)
			require.NoError(t, err)
			require.Equal(t, test.digest, fmt.Sprintf("%x", sha256.Sum256(encoded)))
		})
	}
}

func TestTenderListStringSortsUseLabelsAndKeepNullsLast(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name       string
		key        string
		items      []tenderListCandidate
		ascending  []string
		descending []string
	}{
		{
			name: "source", key: "source",
			items: []tenderListCandidate{
				{number: "click", source: "click"},
				{number: "tektorg", source: "tektorg"},
				{number: "bidzaar", source: "bidzaar"},
			},
			ascending:  []string{"tektorg", "bidzaar", "click"},
			descending: []string{"click", "bidzaar", "tektorg"},
		},
		{
			name: "vendor", key: "vendor",
			items: []tenderListCandidate{
				{number: "none"},
				{number: "kaspersky", vendors: []string{"kaspersky"}},
				{number: "cryptopro", vendors: []string{"cryptopro"}},
			},
			ascending:  []string{"cryptopro", "kaspersky", "none"},
			descending: []string{"kaspersky", "cryptopro", "none"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			ascending := append([]tenderListCandidate(nil), test.items...)
			tenderListSort(ascending, TenderSort{Key: test.key, Direction: "asc"}, now)
			require.Equal(t, test.ascending, candidateNumbers(ascending))

			descending := append([]tenderListCandidate(nil), test.items...)
			tenderListSort(descending, TenderSort{Key: test.key, Direction: "desc"}, now)
			require.Equal(t, test.descending, candidateNumbers(descending))
		})
	}
}

func BenchmarkTenderReadManagerListPage(b *testing.B) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	procedures := benchmarkTenderProcedures(now, 13_668)
	manager := NewTenderReadManager(
		&tenderReadStore{procedures: procedures},
		entities.ProcurementFixtureSettings{QualificationVersion: "qualification-v1"},
	)
	query := TenderReadQuery{Page: 1, PageSize: 50}
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		result, err := manager.List(ctx, now, query)
		if err != nil {
			b.Fatal(err)
		}
		if result.Total != 7_567 || len(result.Items) != 50 {
			b.Fatalf("unexpected page: total=%d items=%d", result.Total, len(result.Items))
		}
	}
}

func benchmarkTenderProcedures(now time.Time, count int) []entities.ProcurementReadProcedure {
	procedures := make([]entities.ProcurementReadProcedure, count)
	for i := range procedures {
		deadline := now.Add(time.Duration(2+i%100) * time.Hour)
		var admissions []entities.QualificationAdmission
		switch {
		case i < 6_200:
			admissions = []entities.QualificationAdmission{admission("", entities.QualificationAdmitted)}
		case i < 7_567:
			// No saved admission is the common pending path.
		default:
			admissions = []entities.QualificationAdmission{admission("", entities.QualificationExcluded)}
		}
		procedure := readProcedure(fmt.Sprintf("%05d", i), deadline, admissions...)
		procedure.Card.Title = fmt.Sprintf("Закупка программного обеспечения %05d", i)
		procedure.Card.CustomerName = fmt.Sprintf("Заказчик %04d", i%1_000)
		procedure.Card.InitialPrice = stringPtr(strconv.Itoa(100_000 + i%800_000))
		procedure.Card.Currency = "RUB"
		procedure.Vendors = map[string][]string{"": {"kaspersky"}}
		procedure.Facts = map[string]entities.ProcurementReadFacts{"": {
			PaymentKind: "postpay", PaymentDays: intPtr(14), ContractFormat: "by_invoice",
			HasTechSpec: boolPtr(false), RequiredDeliveryDays: intPtr(10), DeliveryDaysConfirmed: intPtr(5),
		}}
		procedures[i] = procedure
	}
	return procedures
}

func floatPtr(value float64) *float64 { return &value }

func candidateNumbers(values []tenderListCandidate) []string {
	result := make([]string, len(values))
	for i := range values {
		result[i] = values[i].number
	}
	return result
}
