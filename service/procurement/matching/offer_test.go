package matching

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestCheapestCoverage(t *testing.T) {
	p := func(id int64, price, capacity string) entities.CatalogProduct {
		vat := false
		return entities.CatalogProduct{
			ProductID:   id,
			Name:        "Suite",
			SKU:         capacity,
			Price:       &price,
			HasVAT:      &vat,
			MinQuantity: 1,
			Params: []entities.CatalogParam{
				{Name: "Количество устройств", Value: capacity},
				{Name: "Лицензирование", Value: "Права лицензий суммируются"},
			},
		}
	}
	l := Line{
		Facts: []Fact{
			{Field: productField, Value: "Suite"},
			{Field: coverageField, Value: "50 устройств", Qualifier: minimumValue},
			{
				Field:     stackingField,
				Qualifier: permissionAllowed,
				Evidence:  []Evidence{{ID: "s", Quote: "суммирование разрешено"}},
			},
		},
	}
	a, b := p(1, "20000", "10"), p(2, "90000", "60")
	first, ok := quoteOption(l, []entities.CatalogProduct{a})
	require.True(t, ok)
	require.Equal(t, int64(5), first.Components[0].Quantity)
	require.Equal(t, "100000.00", first.Total)
	second, ok := quoteOption(l, []entities.CatalogProduct{b})
	require.True(t, ok)
	require.True(t, better(second, first))
}
func TestWrongSKURequiresPermission(t *testing.T) {
	l := Line{Facts: []Fact{{Field: skuField, Value: "001-A"}}}
	require.Empty(t, buildOptions(l, []entities.CatalogProduct{{ProductID: 1, SKU: "001-B", Name: "Suite"}}))
}

func TestDevicesAreNotBillableCopies(t *testing.T) {
	l := Line{Facts: []Fact{{Field: orderQuantityField, Value: "50"}, {Field: "order_unit", Value: "устройств"}}}
	p := entities.CatalogProduct{
		ProductID: 1,
		Name:      "Suite на 10 ПК",
		Params:    []entities.CatalogParam{{Name: "Количество устройств", Value: "10"}},
	}
	_, ok := quoteOption(l, []entities.CatalogProduct{p})
	require.False(t, ok)
}
func TestBaseLicenseInDescriptionConflictsWithRenewal(t *testing.T) {
	l := Line{Facts: []Fact{{Field: "license_type", Value: "продление"}}}
	require.False(t, consistent(l, Option{Items: []entities.CatalogProduct{{Description: "Базовая лицензия"}}}))
}

func TestExplicitBaseAndExtension(t *testing.T) {
	price := "100"
	vat := true
	rate := 20
	base := entities.CatalogProduct{
		ProductID:  7,
		SKU:        "BASE",
		Name:       "Suite Pro",
		Price:      &price,
		HasVAT:     &vat,
		VATPercent: &rate,
		Params:     []entities.CatalogParam{{Name: "Количество пользователей", Value: "20"}},
	}
	add := base
	add.ProductID = 9
	add.SKU = "EXT"
	add.Params = []entities.CatalogParam{
		{Name: "Количество пользователей", Value: "5"},
		{Name: "Артикул базовой лицензии", Value: "BASE"},
	}
	line := Line{
		Facts: []Fact{
			{Field: coverageField, Value: "25 пользователей"},
			{
				Field:     bundleField,
				Qualifier: permissionAllowed,
				Evidence:  []Evidence{{ID: "s", Quote: "Допускается комплект"}},
			},
		},
	}
	q, ok := quoteOption(line, []entities.CatalogProduct{base, add})
	require.True(t, ok)
	require.Len(t, q.Components, 2)
	require.Equal(t, "16.67", q.Components[0].VATAmount)
	add.Params[1].Value = "OTHER"
	_, ok = quoteOption(line, []entities.CatalogProduct{base, add})
	require.False(t, ok)
}

func TestNamedReplacementRequiresExplicitEquivalence(t *testing.T) {
	l := Line{
		Facts: []Fact{{Field: productField, Value: "Dr.Web"}, {Field: otherField, Value: "защита рабочих станций"}},
	}
	product := entities.CatalogProduct{ProductID: 17, Name: "Kaspersky Endpoint Security"}
	require.Empty(t, buildOptions(l, []entities.CatalogProduct{product}))
	l.Facts = append(
		l.Facts,
		Fact{
			Field:     equivalentField,
			Qualifier: permissionAllowed,
			Evidence:  []Evidence{{ID: "s", Quote: "разрешены эквиваленты"}},
		},
	)
	opts := buildOptions(l, []entities.CatalogProduct{product})
	require.Len(t, opts, 1)
	require.Equal(t, equivalentField, opts[0].Mode)
}

func tierProduct(price, tier string, minQty int) entities.CatalogProduct {
	vat := false
	return entities.CatalogProduct{
		ProductID:   1,
		SKU:         "TIER",
		Name:        "Лицензия по количеству узлов",
		Price:       &price,
		HasVAT:      &vat,
		MinQuantity: minQty,
		Params:      []entities.CatalogParam{{Name: "К-во узлов", Value: tier}},
	}
}

func tierLine(coverage, qty string) Line {
	return Line{Facts: []Fact{
		{Field: coverageField, Value: coverage},
		{Field: orderQuantityField, Value: qty},
		{Field: "order_unit", Value: "шт"},
	}}
}

func TestTieredNodeRangeIsPricedPerNode(t *testing.T) {
	q, ok := quoteOption(
		tierLine("50-99 Node", "50"),
		[]entities.CatalogProduct{tierProduct("2757.6", "от 50 до 99", 50)},
	)
	require.True(t, ok)
	require.Equal(t, int64(50), q.Components[0].Quantity)
	require.Equal(t, "137880.00", q.Total)
}

func TestTieredDeviceRangeAcceptsNodeTier(t *testing.T) {
	q, ok := quoteOption(
		tierLine("25-49 устройств", "26"),
		[]entities.CatalogProduct{tierProduct("2857.5", "от 25 до 49", 25)},
	)
	require.True(t, ok)
	require.Equal(t, "74295.00", q.Total)
}

func TestTieredRangeRejectsOrdersOutsideTheTier(t *testing.T) {
	card := []entities.CatalogProduct{tierProduct("1596.78", "от 1500 до 2499", 1500)}
	_, ok := quoteOption(tierLine("1500-2499 Node", "100"), card)
	require.False(t, ok, "order below the tier")
	_, ok = quoteOption(tierLine("50-99 Node", "120"), []entities.CatalogProduct{tierProduct("10", "от 50 до 99", 50)})
	require.False(t, ok, "order above the tier")
	_, ok = quoteOption(tierLine("50-99 Node", "60"), []entities.CatalogProduct{tierProduct("10", "от 100 до 199", 50)})
	require.False(t, ok, "request tier differs from the card tier")
}

func TestTierWithoutUnitMatchesIdenticalCardTier(t *testing.T) {
	card := []entities.CatalogProduct{tierProduct("2857.5", "от 25 до 49", 25)}
	q, ok := quoteOption(tierLine("25-49", "26"), card)
	require.True(t, ok)
	require.Equal(t, "74295.00", q.Total)
	_, ok = quoteOption(tierLine("25-49", "26"), []entities.CatalogProduct{tierProduct("2857.5", "от 50 до 99", 25)})
	require.False(t, ok, "a different tier must not be accepted without a unit")
}

func TestBadCitationDowngradesOnlyThatCheck(t *testing.T) {
	price := "100"
	vat := false
	p := entities.CatalogProduct{
		ProductID:   5,
		SKU:         "KL1",
		Name:        "Kaspersky Suite",
		Price:       &price,
		HasVAT:      &vat,
		MinQuantity: 1,
	}
	l := Line{
		Ref:   "c1-1#1",
		Facts: []Fact{{Field: productField, Value: "Kaspersky Suite"}, {Field: skuField, Value: "KL1"}},
	}
	opts := buildOptions(l, []entities.CatalogProduct{p})
	require.Len(t, opts, 1)
	good := `{"options":[{"option_id":"` + opts[0].ID + `","checks":[` +
		`{"requirement_id":"r1","verdict":"yes","evidence":[{"id":"p5.name","quote":"Kaspersky Suite"}]},` +
		`{"requirement_id":"r2","verdict":"yes","evidence":[{"id":"c1-1","quote":"KL1"}]},` +
		`{"requirement_id":"raw_consistency","verdict":"yes","evidence":[{"id":"p5.name","quote":"Kaspersky Suite"}]}]}]}`
	m := &scriptedModel{answers: []string{good}}
	approved, decisions, err := Selector{Model: m}.assess(context.Background(), entities.MatchClaim{}, l, opts)
	require.NoError(t, err, "one foreign citation must not discard the whole answer")
	require.Empty(t, approved, "a check without a verified catalog quote cannot approve the option")
	got := map[string]string{}
	for _, c := range decisions[0].Checks {
		got[c.ID] = c.Verdict
	}
	require.Equal(t, map[string]string{"r1": "yes", "r2": "unknown", "raw_consistency": "yes"}, got)
}

func TestRawLineContradictionBlocksOptionEvenWithoutExtractedRights(t *testing.T) {
	price := "100"
	vat := false
	p := entities.CatalogProduct{
		ProductID: 5, SKU: "KL1", Name: "Kaspersky Suite", Price: &price, HasVAT: &vat, MinQuantity: 1,
		Params: []entities.CatalogParam{{Name: "Тип лицензии", Value: "Продление"}},
	}
	// Extract kept no license_type fact: only the raw text says "Новая лицензия".
	l := Line{
		Ref: "c1-1#1", Raw: "Kaspersky Suite KL1 Новая лицензия 1 год",
		Facts: []Fact{{Field: productField, Value: "Kaspersky Suite"}, {Field: skuField, Value: "KL1"}},
	}
	opts := buildOptions(l, []entities.CatalogProduct{p})
	require.Len(t, opts, 1)
	require.Contains(t, opts[0].Requirements, "raw_consistency")
	answer := `{"options":[{"option_id":"` + opts[0].ID + `","checks":[` +
		`{"requirement_id":"r1","verdict":"yes","evidence":[{"id":"p5.name","quote":"Kaspersky Suite"}]},` +
		`{"requirement_id":"r2","verdict":"yes","evidence":[{"id":"p5.sku","quote":"KL1"}]},` +
		`{"requirement_id":"raw_consistency","verdict":"no","evidence":[{"id":"p5.param0","quote":"Тип лицензии: Продление"}]}]}]}`
	approved, decisions, err := Selector{
		Model: &scriptedModel{answers: []string{answer}},
	}.assess(
		context.Background(),
		entities.MatchClaim{},
		l,
		opts,
	)
	require.NoError(t, err)
	require.Empty(t, approved)
	reason, _ := noOffer(l, decisions)
	require.Equal(t, "no_match", reason)
}

func TestSelectInputDoesNotOfferRequestCitationsAsEvidence(t *testing.T) {
	l := Line{Ref: "c1-1#1", Raw: "Kaspersky Suite KL1", Facts: []Fact{{
		Field: skuField, Value: "KL1", Qualifier: "exact", Action: "stated",
		Evidence: []Evidence{{ID: "c1-1", Quote: "KL1"}},
	}}}
	payload, err := json.Marshal(selectRequirements(requirements(l)))
	require.NoError(t, err)
	require.NotContains(t, string(payload), "c1-1", "request source ids invite the model to cite the request")
	require.NotContains(t, string(payload), `"evidence"`)
	require.Contains(t, string(payload), "KL1")
}

func TestTierWithoutOrderedQuantityIsNotGuessed(t *testing.T) {
	l := Line{Facts: []Fact{{Field: coverageField, Value: "1500-2499 Node"}}}
	_, ok := quoteOption(l, []entities.CatalogProduct{tierProduct("1596.78", "от 1500 до 2499", 1500)})
	require.False(t, ok, "the lower bound of a tier is not the ordered quantity")
}

func refusalFixture(t *testing.T, rawConsistencyEvidence string) (Line, []Option, string) {
	t.Helper()
	price := "100"
	vat := false
	p := entities.CatalogProduct{
		ProductID: 5, SKU: "KL1", Name: "Kaspersky Suite", Price: &price, HasVAT: &vat, MinQuantity: 1,
		Params: []entities.CatalogParam{{Name: "Тип лицензии", Value: "Продление"}},
	}
	l := Line{
		Ref: "c1-1#1", Raw: "Kaspersky Suite KL1 Новая лицензия 1 год",
		Facts: []Fact{{Field: productField, Value: "Kaspersky Suite"}, {Field: skuField, Value: "KL1"}},
	}
	opts := buildOptions(l, []entities.CatalogProduct{p})
	answer := `{"options":[{"option_id":"` + opts[0].ID + `","checks":[` +
		`{"requirement_id":"r1","verdict":"yes","evidence":[{"id":"p5.name","quote":"Kaspersky Suite"}]},` +
		`{"requirement_id":"r2","verdict":"yes","evidence":[{"id":"p5.sku","quote":"KL1"}]},` +
		`{"requirement_id":"raw_consistency","verdict":"no","evidence":[` + rawConsistencyEvidence + `]}]}]}`
	return l, opts, answer
}

func TestRefusalNeedsCatalogEvidence(t *testing.T) {
	// Only the request is quoted, once under its own source and once under a catalog field id.
	for _, evidence := range []string{
		`{"id":"c1-1","quote":"Новая лицензия"}`,
		`{"id":"p5.param0","quote":"Новая лицензия"}`,
	} {
		l, opts, answer := refusalFixture(t, evidence)
		approved, decisions, err := Selector{
			Model: &scriptedModel{answers: []string{answer}},
		}.assess(
			context.Background(),
			entities.MatchClaim{},
			l,
			opts,
		)
		require.NoError(t, err)
		require.Empty(t, approved)
		state, _ := noOffer(l, decisions)
		require.Equal(
			t,
			needsData,
			state,
			"a refusal the catalog does not confirm is only an open question: %s",
			evidence,
		)
		for _, c := range decisions[0].Checks {
			require.NotEqual(t, "no", c.Verdict, evidence)
		}
	}
}

func TestRefusalKeepsRequestQuoteUnderItsOwnSource(t *testing.T) {
	l, opts, answer := refusalFixture(
		t,
		`{"id":"p5.param0","quote":"Тип лицензии: Продление"},{"id":"c1-1","quote":"Новая лицензия"}`,
	)
	approved, decisions, err := Selector{
		Model: &scriptedModel{answers: []string{answer}},
	}.assess(
		context.Background(),
		entities.MatchClaim{},
		l,
		opts,
	)
	require.NoError(t, err)
	require.Empty(t, approved)
	state, _ := noOffer(l, decisions)
	require.Equal(t, "no_match", state)
	var ids []string
	for _, c := range decisions[0].Checks {
		if c.ID == rawConsistency {
			for _, e := range c.Evidence {
				ids = append(ids, e.ID)
			}
		}
	}
	require.Equal(t, []string{"p5.param0", requestSource}, ids)
}

func TestIntRangeReadsGroupedThousands(t *testing.T) {
	lo, hi, ok := intRange("от 1 500 до 2 499")
	require.True(t, ok)
	require.Equal(t, [2]int64{1500, 2499}, [2]int64{lo, hi})
	lo, hi, ok = intRange("1 500–2 499 Node")
	require.True(t, ok)
	require.Equal(t, [2]int64{1500, 2499}, [2]int64{lo, hi})
}

func TestSingleStatedNodeCountFitsTierCard(t *testing.T) {
	card := []entities.CatalogProduct{tierProduct("2757.6", "от 50 до 99", 50)}
	byUnit := Line{Facts: []Fact{{Field: orderQuantityField, Value: "50"}, {Field: "order_unit", Value: "узлов"}}}
	q, ok := quoteOption(byUnit, card)
	require.True(t, ok)
	require.Equal(t, "137880.00", q.Total)
	byCoverage := Line{
		Facts: []Fact{
			{Field: coverageField, Value: "50 узлов"},
			{Field: orderQuantityField, Value: "50"},
			{Field: "order_unit", Value: "шт"},
		},
	}
	_, ok = quoteOption(byCoverage, card)
	require.True(t, ok)
	disagree := Line{
		Facts: []Fact{
			{Field: coverageField, Value: "50 узлов"},
			{Field: orderQuantityField, Value: "60"},
			{Field: "order_unit", Value: "шт"},
		},
	}
	_, ok = quoteOption(disagree, card)
	require.False(t, ok, "stated node count and ordered quantity disagree")
	_, ok = quoteOption(
		Line{Facts: []Fact{{Field: orderQuantityField, Value: "120"}, {Field: "order_unit", Value: "узлов"}}},
		card,
	)
	require.False(t, ok, "above the card tier")
}

func TestRenewalIsNotRejectedByBasicFunctionalityWording(t *testing.T) {
	l := Line{Facts: []Fact{{Field: "license_type", Value: "продление"}}}
	desc := "Решение включает базовый функционал защиты и расширенные возможности."
	require.True(t, consistent(l, Option{Items: []entities.CatalogProduct{{Description: desc}}}))
	require.False(
		t,
		consistent(l, Option{Items: []entities.CatalogProduct{{Description: "Базовая лицензия на 1 год"}}}),
	)
	require.False(
		t,
		consistent(l, Option{Items: []entities.CatalogProduct{{Description: "Приобретается первичная лицензия"}}}),
	)
}

func TestTierPricedPerUnitOnlyWhenMinimumOrderEqualsLowerBound(t *testing.T) {
	line := tierLine("50-99 Node", "60")
	_, ok := quoteOption(line, []entities.CatalogProduct{tierProduct("2757.6", "от 50 до 99", 50)})
	require.True(t, ok)
	_, ok = quoteOption(line, []entities.CatalogProduct{tierProduct("2757.6", "от 50 до 99", 1)})
	require.False(t, ok, "a minimum order of 1 means the price may be per pack, not per node")
}

func TestCustomerTermsAreReportedButNotCheckedAgainstTheCatalog(t *testing.T) {
	l := Line{Facts: []Fact{
		{Field: productField, Value: "Kaspersky Suite"},
		{Field: customerTermField, Value: "неисключительная лицензия"},
		{Field: customerTermField, Value: "Рег.номер ПО: 205"},
	}}
	reqs := requirements(l)
	require.Len(t, reqs, 1)
	require.Equal(t, productField, reqs[0].Field)
	require.Equal(t, []string{"неисключительная лицензия", "Рег.номер ПО: 205"}, customerTerms(l))
}

func TestTierQuoteHasNoExcessCoverage(t *testing.T) {
	q, ok := quoteOption(
		tierLine("1500-2499 Node", "1850"),
		[]entities.CatalogProduct{tierProduct("1596.78", "от 1500 до 2499", 1500)},
	)
	require.True(t, ok)
	require.Zero(t, q.Excess, "units are bought exactly as ordered")
}

func TestMatchedLineWithCustomerTermsGetsManualCheckNote(t *testing.T) {
	l := Line{Facts: []Fact{
		{Field: customerTermField, Value: "неисключительная лицензия"},
		{Field: customerTermField, Value: "Рег.номер ПО: 205"},
	}}
	matched := LineMatch{State: matchedState, CustomerTerms: customerTerms(l)}
	markManualCheck(&matched)
	require.True(t, matched.ManualCheck)
	require.Contains(t, matched.Note, "не проверены по каталогу")
	require.Contains(t, matched.Note, "Рег.номер ПО: 205")

	clean := LineMatch{State: matchedState}
	markManualCheck(&clean)
	require.False(t, clean.ManualCheck)
	require.Empty(t, clean.Note)

	blocked := LineMatch{State: needsData, CustomerTerms: []string{"x"}}
	markManualCheck(&blocked)
	require.False(t, blocked.ManualCheck, "only an offered line needs the manual-check note")
}

func TestWarrantyPeriodIsNotLicenseCapacity(t *testing.T) {
	price := "100"
	vat := false
	p := entities.CatalogProduct{
		ProductID:   1,
		SKU:         "OS",
		Name:        "OS Server",
		Price:       &price,
		HasVAT:      &vat,
		MinQuantity: 1,
	}
	l := Line{Facts: []Fact{
		{Field: coverageField, Value: "1 год гарантии"},
		{Field: orderQuantityField, Value: "3"},
		{Field: "order_unit", Value: "Штука"},
	}}
	q, ok := quoteOption(l, []entities.CatalogProduct{p})
	require.True(t, ok)
	require.Equal(t, "300.00", q.Total)
}

func TestCapacityWithTermKeepsTheCapacity(t *testing.T) {
	price := "100"
	vat := false
	p := entities.CatalogProduct{
		ProductID: 1, SKU: "S", Name: "Suite", Price: &price, HasVAT: &vat, MinQuantity: 1,
		Params: []entities.CatalogParam{{Name: "Количество устройств", Value: "10"}},
	}
	l := Line{Facts: []Fact{{Field: coverageField, Value: "50 устройств на 1 год", Qualifier: minimumValue}}}
	_, ok := quoteOption(l, []entities.CatalogProduct{p})
	require.False(
		t,
		ok,
		"10 devices per pack cannot cover 50 without stacking; the demand must survive the term wording",
	)
}

func TestOrderAboveTheCardTierIsNotPricedWithoutAnExtractedRange(t *testing.T) {
	card := []entities.CatalogProduct{tierProduct("2757.6", "от 50 до 99", 50)}
	_, ok := quoteOption(
		Line{Facts: []Fact{{Field: orderQuantityField, Value: "120"}, {Field: "order_unit", Value: "шт."}}},
		card,
	)
	require.False(t, ok, "120 units do not fit a 50-99 tier")
	_, ok = quoteOption(
		Line{Facts: []Fact{{Field: orderQuantityField, Value: "30"}, {Field: "order_unit", Value: "шт."}}},
		card,
	)
	require.False(t, ok, "30 units are below the tier")
	q, ok := quoteOption(
		Line{Facts: []Fact{{Field: orderQuantityField, Value: "50"}, {Field: "order_unit", Value: "шт."}}},
		card,
	)
	require.True(t, ok)
	require.Equal(t, "137880.00", q.Total, "the reference line stays correct")
}

func TestOrderInsideTheRangeOfTheRequestIsNotComparedWithItsLowerBound(t *testing.T) {
	card := []entities.CatalogProduct{tierProduct("2757.6", "от 50 до 99", 50)}
	line := Line{Facts: []Fact{
		{Field: coverageField, Value: "50-99 Node"},
		{Field: orderQuantityField, Value: "60"},
		{Field: "order_unit", Value: "узлов"},
	}}
	q, ok := quoteOption(line, card)
	require.True(t, ok, "60 nodes lie inside the requested 50-99 range")
	require.Equal(t, "165456.00", q.Total)
	line.Facts[1].Value = "120"
	_, ok = quoteOption(line, card)
	require.False(t, ok, "120 nodes lie outside the requested range")
}

func TestNodesOrderedInsideARequestedRangeAreStillPricedInPacks(t *testing.T) {
	price := "100"
	vat := false
	pack := entities.CatalogProduct{
		ProductID: 1, SKU: "PACK", Name: "Pack of 10 nodes", Price: &price, HasVAT: &vat, MinQuantity: 1,
		Params: []entities.CatalogParam{
			{Name: "Количество узлов", Value: "10"},
			{Name: "Лицензирование", Value: "Права лицензий суммируются"},
		},
	}
	line := Line{Facts: []Fact{
		{Field: coverageField, Value: "1-1000 узлов"},
		{Field: orderQuantityField, Value: "50"},
		{Field: "order_unit", Value: "узлов"},
		{
			Field:     stackingField,
			Qualifier: permissionAllowed,
			Evidence:  []Evidence{{ID: "s", Quote: "суммирование разрешено"}},
		},
	}}
	q, ok := quoteOption(line, []entities.CatalogProduct{pack})
	require.True(t, ok)
	require.Equal(t, int64(5), q.Components[0].Quantity, "50 nodes are five packs of ten, not fifty packs")
	require.Equal(t, "500.00", q.Total)
}

func TestTierInLicencesOrAddressesStillEnforcesItsUpperBound(t *testing.T) {
	price := "100"
	vat := false
	for _, label := range []string{"Количество лицензий", "Количество IP-адресов"} {
		p := entities.CatalogProduct{
			ProductID: 1, SKU: "T", Name: "Tier", Price: &price, HasVAT: &vat, MinQuantity: 1,
			Params: []entities.CatalogParam{{Name: label, Value: "от 1 до 50"}},
		}
		_, ok := quoteOption(
			Line{Facts: []Fact{{Field: orderQuantityField, Value: "100"}, {Field: "order_unit", Value: "шт"}}},
			[]entities.CatalogProduct{p},
		)
		require.False(t, ok, label+": 100 units do not fit a 1-50 tier")
		q, ok := quoteOption(
			Line{Facts: []Fact{{Field: orderQuantityField, Value: "40"}, {Field: "order_unit", Value: "шт"}}},
			[]entities.CatalogProduct{p},
		)
		require.True(t, ok, label)
		require.Equal(t, "4000.00", q.Total)
	}
}

func TestRefusalQuoteMustBeMoreThanAFragment(t *testing.T) {
	l, opts, answer := refusalFixture(t, `{"id":"p5.param0","quote":"ли"}`)
	approved, decisions, err := Selector{
		Model: &scriptedModel{answers: []string{answer}},
	}.assess(
		context.Background(),
		entities.MatchClaim{},
		l,
		opts,
	)
	require.NoError(t, err)
	require.Empty(t, approved)
	for _, c := range decisions[0].Checks {
		require.NotEqual(t, "no", c.Verdict, "a two-letter fragment is not a contradiction")
	}
}

func TestCountedRangeWithAnyMinimumOrderNeverSkipsTheBounds(t *testing.T) {
	price := "100"
	vat := false
	card := func(minQty int, params ...entities.CatalogParam) []entities.CatalogProduct {
		return []entities.CatalogProduct{
			{ProductID: 1, SKU: "T", Name: "Tier", Price: &price, HasVAT: &vat, MinQuantity: minQty, Params: params},
		}
	}
	order := func(n string) Line {
		return Line{Facts: []Fact{{Field: orderQuantityField, Value: n}, {Field: "order_unit", Value: "шт"}}}
	}
	licences := entities.CatalogParam{Name: "Количество лицензий", Value: "от 50 до 99"}
	for _, minQty := range []int{0, 1} {
		_, ok := quoteOption(order("5"), card(minQty, licences))
		require.False(t, ok, "minimum order does not equal the lower bound: the price basis is unknown, so no offer")
		_, ok = quoteOption(order("150"), card(minQty, licences))
		require.False(t, ok)
	}
	// Every counted range of the card must hold, not only the first one.
	cores := entities.CatalogParam{Name: "Число ядер", Value: "1-16"}
	nodes := entities.CatalogParam{Name: "Количество узлов", Value: "от 50 до 99"}
	_, ok := quoteOption(order("5"), card(1, cores, nodes))
	require.False(t, ok)
	_, ok = quoteOption(order("60"), card(50, nodes))
	require.True(t, ok, "the per-node card whose minimum order equals its lower bound still prices")
}

func licenseTierCard() entities.CatalogProduct {
	p := tierProduct("100", "от 50 до 99", 50)
	p.Params = []entities.CatalogParam{
		{Name: "Количество лицензий", Value: "от 50 до 99"},
		{Name: "Количество узлов", Value: "1"},
		{Name: "Суммирование лицензий", Value: "да"},
	}
	return p
}

func TestCapacityBranchKeepsTheCardTierBounds(t *testing.T) {
	line := Line{Facts: []Fact{
		{Field: coverageField, Value: "120 узлов", Qualifier: minimumValue},
		{
			Field:     stackingField,
			Qualifier: permissionAllowed,
			Evidence:  []Evidence{{ID: "s", Quote: "суммирование разрешено"}},
		},
	}}
	_, ok := quoteOption(line, []entities.CatalogProduct{licenseTierCard()})
	require.False(t, ok, "120 licences are above the 50-99 tier")
	// control: the same card without the tier bound prices 120 licences
	free := licenseTierCard()
	free.Params = free.Params[1:]
	free.MinQuantity = 1
	q, ok := quoteOption(line, []entities.CatalogProduct{free})
	require.True(t, ok)
	require.Equal(t, "12000.00", q.Total)
}

func TestFormattedOrderQuantitiesArePriced(t *testing.T) {
	card := []entities.CatalogProduct{tierProduct("2757.6", "от 50 до 99", 50)}
	for _, qty := range []string{"50", "50,00", "50.00", "50 шт"} {
		q, ok := quoteOption(tierLine("50-99 Node", qty), card)
		require.True(t, ok, qty)
		require.Equal(t, "137880.00", q.Total, qty)
	}
	big := []entities.CatalogProduct{tierProduct("1596.78", "от 1500 до 2499", 1500)}
	for _, qty := range []string{"1 850", "1 850", "1850,00", "1850.00"} {
		q, ok := quoteOption(tierLine("1500-2499 Node", qty), big)
		require.True(t, ok, qty)
		require.Equal(t, "2954043.00", q.Total, qty)
	}
}

func TestOneIntRejectsRangesAndFractions(t *testing.T) {
	for _, s := range []string{"50-99", "2,5", "2.5", "1 2", "", "0", "-5"} {
		require.Zero(t, oneInt(s), s)
	}
	require.EqualValues(t, 1850, oneInt("1 850"))
}
