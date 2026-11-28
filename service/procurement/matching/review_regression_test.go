package matching

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestExtractPreservesSourceConditionsBeyondModelSpan(t *testing.T) {
	const name = "Suite Pro KS-500"
	const details = "Базовая лицензия на 1 год, поставка на носителе"
	set, err := articleCase(t, name, details, name, "product=Suite Pro", "sku=KS-500")
	require.NoError(t, err)
	require.Len(t, set.Lines, 1)
	line := set.Lines[0]
	require.Equal(t, name, line.Raw)
	model := &scriptedModel{
		answers: []string{
			`{"options":[{"option_id":"o1","checks":[{"requirement_id":"r1","verdict":"yes","evidence":[{"id":"p5.name","quote":"Suite Pro"}]},{"requirement_id":"r2","verdict":"yes","evidence":[{"id":"p5.sku","quote":"KS-500"}]},{"requirement_id":"raw_consistency","verdict":"yes","evidence":[{"id":"p5.name","quote":"Suite Pro"}]}]}]}`,
		},
	}
	card := entities.CatalogProduct{ProductID: 5, Name: "Suite Pro", SKU: "KS-500"}
	approved, _, err := (Selector{Model: model}).assess(
		context.Background(), entities.MatchClaim{}, line, buildOptions(line, []entities.CatalogProduct{card}),
	)
	require.NoError(t, err)
	require.Empty(t, approved, "the catalogue does not support the source conditions")
}

func TestExtractRequiresExplicitArticleRegardlessOfSpelling(t *testing.T) {
	for _, tc := range []struct{ label, sku string }{
		{"SKU abc-123", "abc-123"},
		{"SKU КС-500", "КС-500"},
		{"SKU 123456", "123456"},
		{"Артикул №7", "7"},
		{"part number: «ab-1»", "ab-1"},
	} {
		t.Run(tc.sku, func(t *testing.T) {
			name := "Лицензия Foo, " + tc.label
			_, err := articleCase(t, name, "", name, "product=Foo")
			require.Error(t, err)
			set, err := articleCase(t, name, "", name, "product=Foo", "sku="+tc.sku)
			require.NoError(t, err)
			require.Empty(t, set.Lines[0].Questions)
			require.Equal(t, tc.sku, set.Lines[0].Value(skuField))
		})
	}
}

func TestExtractBlocksSingleRowMissingPartOfArticleSet(t *testing.T) {
	const name = "Suite KS-500 + KS-501"
	set, err := articleCase(t, name, "", name, "product=Suite", "sku=KS-500")
	require.NoError(t, err)
	require.Len(t, set.Lines, 1)
	require.NotEmpty(t, set.Lines[0].Questions)
}

func TestCardUnknownQuantityUnitBlocksSingleAndSplitRows(t *testing.T) {
	qty := "50"
	for _, lines := range [][]Line{
		{{Sources: []string{"c1-1"}}},
		{
			{Sources: []string{"c1-1"}, Facts: []Fact{{Field: orderQuantityField, Value: "20"}}},
			{Sources: []string{"c1-1"}, Facts: []Fact{{Field: orderQuantityField, Value: "30"}}},
		},
	} {
		input := entities.QualificationInput{Card: entities.ProcurementCard{
			Lots: []entities.ProcurementLot{{Items: []entities.ProcurementItem{{Quantity: &qty, Unit: "Упаковка"}}}},
		}}
		set := RequirementSet{Lines: lines}
		seedCardQuantities(&set, input)
		for _, line := range set.Lines {
			require.NotEmpty(t, line.Questions)
			_, priced := quoteOption(line, []entities.CatalogProduct{tierProduct("100", "", 1)})
			require.False(t, priced)
		}
	}
}

func TestEquivalentOrderFactsKeepTheirOriginalEvidence(t *testing.T) {
	line := Line{}
	for _, input := range []Fact{
		{Field: orderQuantityField, Value: "1 850", Evidence: []Evidence{{Quote: "1 850 шт"}}},
		{Field: orderQuantityField, Value: "1850,00", Evidence: []Evidence{{Quote: "1850,00 штука"}}},
		{Field: "order_unit", Value: "шт", Evidence: []Evidence{{Quote: "1 850 шт"}}},
		{Field: "order_unit", Value: "Штука", Evidence: []Evidence{{Quote: "1850,00 Штука"}}},
	} {
		applyFact(&line, input)
	}
	require.Empty(t, line.Questions)
	require.Len(t, line.Facts, 2)
	require.Equal(t, "1 850", line.Value(orderQuantityField))
	require.Equal(t, "шт", line.Value("order_unit"))
	for _, fact := range line.Facts {
		require.True(t, literal(fact.Evidence[0].Quote, fact.Value))
	}
}

func TestSelectRawConsistencyRequiresProofForAllOrAContradiction(t *testing.T) {
	for _, tc := range []struct {
		name, verdict, param, quote, want string
	}{
		{"name yes", "yes", "Продление", "Suite Pro", "unknown"},
		{"name no", "no", "Продление", "Suite Pro", "unknown"},
		{"term only", "yes", "1 год", "1 год", "unknown"},
		{"renewal contradicts base", "no", "Продление", "Продление", "no"},
		{"all requirements", "yes", "Базовая лицензия на 12 месяцев, поставка на носителе", "Базовая лицензия на 12 месяцев, поставка на носителе", "yes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := Line{Raw: "Suite Pro, базовая лицензия на 1 год, поставка на носителе", Facts: []Fact{
				{Field: productField, Value: "Suite Pro"},
			}}
			card := entities.CatalogProduct{ProductID: 5, Name: "Suite Pro", Params: []entities.CatalogParam{
				{Name: "Условия поставки", Value: tc.param},
			}}
			field := "p5.param0"
			if tc.quote == card.Name {
				field = "p5.name"
			}
			answer := fmt.Sprintf(`{"options":[{"option_id":"o1","checks":[
				{"requirement_id":"r1","verdict":"yes","evidence":[{"id":"p5.name","quote":"Suite Pro"}]},
				{"requirement_id":"raw_consistency","verdict":%q,"evidence":[{"id":%q,"quote":%q}]}]}]}`,
				tc.verdict, field, tc.quote)
			selector := Selector{Model: &scriptedModel{answers: []string{answer}}}
			approved, decisions, err := selector.assess(
				context.Background(), entities.MatchClaim{}, line, buildOptions(line, []entities.CatalogProduct{card}),
			)
			require.NoError(t, err)
			require.Len(t, decisions, 1)
			require.Equal(t, tc.want, decisions[0].Checks[1].Verdict)
			require.Equal(t, tc.want == "yes", len(approved) == 1)
		})
	}
}

func TestSelectTermCitationMustProveTheActualDuration(t *testing.T) {
	for _, tc := range []struct {
		name, term, qualifier, param, quote, verdict, want string
	}{
		{"name", "1 год", "exact", "1 год", "Suite Pro", "yes", "unknown"},
		{"substring", "1 год", "exact", "11 год", "1 год", "yes", "unknown"},
		{"warranty", "1 год", "exact", "1 год гарантии", "1 год", "yes", "unknown"},
		{"duration differs", "1 год", "exact", "2 года", "2 года", "no", "no"},
		{"duration agrees", "1 год", "exact", "12 месяцев", "12 месяцев", "yes", "yes"},
		{"at least", "1 год", "at_least", "24 месяца", "24 месяца", "yes", "yes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := Line{Raw: "Suite Pro на " + tc.term, Facts: []Fact{
				{Field: productField, Value: "Suite Pro"},
				{Field: "term", Value: tc.term, Qualifier: tc.qualifier},
			}}
			product := entities.CatalogProduct{ProductID: 5, Name: "Suite Pro", Params: []entities.CatalogParam{
				{Name: "Период", Value: tc.param},
			}}
			field := "p5.param0"
			if tc.quote == product.Name {
				field = "p5.name"
			}
			answer := fmt.Sprintf(`{"options":[{"option_id":"o1","checks":[
				{"requirement_id":"r1","verdict":"yes","evidence":[{"id":"p5.name","quote":"Suite Pro"}]},
				{"requirement_id":"r2","verdict":%q,"evidence":[{"id":%q,"quote":%q}]},
				{"requirement_id":"raw_consistency","verdict":"yes","evidence":[{"id":"p5.name","quote":"Suite Pro"}]}]}]}`,
				tc.verdict, field, tc.quote)
			selector := Selector{Model: &scriptedModel{answers: []string{answer}}}
			options := buildOptions(line, []entities.CatalogProduct{product})
			approved, decisions, err := selector.assess(context.Background(), entities.MatchClaim{}, line, options)
			require.NoError(t, err)
			require.Equal(t, tc.want, decisions[0].Checks[1].Verdict)
			require.Equal(t, tc.want == "yes", len(approved) == 1)
		})
	}
}

func TestSplitArticlesRequireEveryPrimarySKUAndSharedCondition(t *testing.T) {
	source := Source{
		ID: "c1-1", Anchor: "c1-1", Role: dataRole, Required: true,
		Address: "card/item/i1", Name: "Suite KS-500 + Suite KS-501",
		Text: "Suite KS-500, 20 шт + Suite KS-501, 30 шт. Общий срок 1 год",
	}
	extraction := func(includeTerm bool) Extraction {
		result := Extraction{Rows: []Line{
			{Ref: "c1-1#1", Anchor: "c1-1", Raw: "Suite KS-500, 20 шт", Sources: []string{"c1-1"}},
			{Ref: "c1-1#2", Anchor: "c1-1", Raw: "Suite KS-501, 30 шт", Sources: []string{"c1-1"}},
		}}
		for i, value := range []string{"KS-500", "KS-501"} {
			ref := result.Rows[i].Ref
			result.Facts = append(result.Facts, Fact{
				Target: ref, Field: skuField, Value: value, Evidence: []Evidence{{ID: "c1-1", Quote: value}},
			})
			if includeTerm {
				result.Facts = append(result.Facts, Fact{
					Target: ref, Field: "term", Value: "1 год", Evidence: []Evidence{{ID: "c1-1", Quote: "1 год"}},
				})
			}
		}
		return result
	}
	missing := extraction(false)
	require.NoError(t, acceptExtraction([]Source{source}, &missing))
	for _, line := range missing.Rows {
		require.NotEmpty(t, line.Questions)
	}

	complete := extraction(true)
	require.NoError(t, acceptExtraction([]Source{source}, &complete))
	require.Empty(t, complete.Rows[0].Questions)
	require.Empty(t, complete.Rows[1].Questions)
	require.Contains(t, complete.Rows[0].requestText(), "1 год")
	require.NotContains(t, complete.Rows[0].requestText(), "KS-501")
}

func TestRawOrderSeparatesPurchasedLicensesFromPackSize(t *testing.T) {
	line := Line{Raw: "Suite Pro, 50 лицензий", Facts: []Fact{
		{Field: orderQuantityField, Value: "50"},
		{Field: "order_unit", Value: "лицензий"},
	}}
	price, vat := "10", false
	card := entities.CatalogProduct{
		Name: "Suite Pro", Price: &price, HasVAT: &vat, MinQuantity: 1,
		Params: []entities.CatalogParam{{Name: "Фасовка", Value: "упаковка из 50 лицензий"}},
	}
	require.False(t, rawOrderSupported(line, Option{Items: []entities.CatalogProduct{card}}))
	card.Params = nil
	require.True(t, rawOrderSupported(line, Option{Items: []entities.CatalogProduct{card}}))
}

func TestRawCoverageNeedsAnAttributedMetricAndQuantity(t *testing.T) {
	line := Line{Raw: "Suite Pro на 50 устройств, 1 шт", Facts: []Fact{
		{Field: orderQuantityField, Value: "1"},
		{Field: "order_unit", Value: "шт"},
	}}
	price, vat := "10", false
	card := entities.CatalogProduct{
		Name: "Suite Pro", Price: &price, HasVAT: &vat, MinQuantity: 1,
		Params: []entities.CatalogParam{{Name: "К-во устройств", Value: "50"}},
	}
	option := Option{Items: []entities.CatalogProduct{card}}
	require.False(t, rawOrderSupported(line, option))
	line.Facts = append(line.Facts, Fact{Field: coverageField, Value: "50 устройств"})
	require.True(t, rawOrderSupported(line, option))
}

func TestRawConsistencyUsesCurrentTermAfterAmendment(t *testing.T) {
	line := Line{Raw: "Suite Pro на 1 год", Facts: []Fact{
		{Field: "term", Value: "24 месяца", Qualifier: "exact", Action: "amended"},
	}}
	catalogue := readConditions("24 месяца")
	require.True(t, conditionVerdict(expectedConditions(line), catalogue, rawTermQualifier(line), "yes"))
	line.Facts[0].Action = "stated"
	require.False(t, conditionVerdict(expectedConditions(line), catalogue, rawTermQualifier(line), "yes"))
}

func TestRawConsistencyDoesNotApproveAnExplicitlyExcludedLicense(t *testing.T) {
	line := Line{Raw: "Suite Pro, не продление"}
	check := Check{ID: rawConsistency, Verdict: "yes"}
	citations := []Evidence{{ID: "p5.param0", Quote: "Продление"}}
	fields := map[string]string{"p5.param0": "Тип лицензии: Продление"}
	require.False(t, typedEvidenceSupports(check, Fact{}, line, Option{}, citations, fields))
}

func TestPurchasedQuantityAmendmentDoesNotEraseRequiredCoverage(t *testing.T) {
	line := Line{Raw: "Suite Pro, 50 устройств, 2 шт", Facts: []Fact{
		{Field: orderQuantityField, Value: "1", Action: "amended"},
		{Field: "order_unit", Value: "шт"},
		{Field: coverageField, Value: "30 устройств"},
	}}
	price, vat := "10", false
	card := entities.CatalogProduct{
		Name: "Suite Pro", Price: &price, HasVAT: &vat, MinQuantity: 1,
		Params: []entities.CatalogParam{{Name: "К-во устройств", Value: "30"}},
	}
	require.False(t, rawOrderSupported(line, Option{Items: []entities.CatalogProduct{card}}))
}

func TestExtractPreservesLabelledArticlesFromNameAndDescription(t *testing.T) {
	const name = "Suite Pro, SKU KS-500"
	const description = "Дополнительно SKU KS-501"
	set, err := articleCase(t, name, description, name, "product=Suite Pro", "sku=KS-500")
	require.NoError(t, err)
	require.NotEmpty(t, set.Lines[0].Questions)
}

func TestSplitDocumentRejectsConditionsTakenFromAdjacentRow(t *testing.T) {
	source := Source{
		ID: "d1-1", Anchor: "d1-1", Role: dataRole, Address: "request.pdf#L1",
		Text: "Suite A — базовая лицензия, 1 год; Suite B — продление, 2 года",
	}
	out := Extraction{Rows: []Line{
		{Ref: "d1-1#1", Anchor: "d1-1", Raw: "Suite A", Sources: []string{"d1-1"}},
		{Ref: "d1-1#2", Anchor: "d1-1", Raw: "Suite B", Sources: []string{"d1-1"}},
	}}
	for i, row := range out.Rows {
		terms := [][2]string{{"license_type", "продление"}, {"term", "2 года"}}
		if i == 1 {
			terms = [][2]string{{"license_type", "базовая лицензия"}, {"term", "1 год"}}
		}
		terms = append(terms, [2]string{productField, row.Raw})
		for _, term := range terms {
			out.Facts = append(out.Facts, Fact{
				Target: row.Ref, Field: term[0], Value: term[1], Evidence: []Evidence{{ID: source.ID, Quote: term[1]}},
			})
		}
	}
	require.NoError(t, acceptExtraction([]Source{source}, &out))
	for _, row := range out.Rows {
		require.NotEmpty(t, row.Questions)
	}
}

func TestSplitDocumentDoesNotAssignTheEntireQuantityToEachRow(t *testing.T) {
	source := Source{ID: "d1-1", Anchor: "d1-1", Role: dataRole, Text: "Suite A и Suite B, всего 50 шт"}
	out := Extraction{Rows: []Line{
		{Ref: "d1-1#1", Anchor: "d1-1", Raw: "Suite A", Sources: []string{"d1-1"}},
		{Ref: "d1-1#2", Anchor: "d1-1", Raw: "Suite B", Sources: []string{"d1-1"}},
	}}
	for _, row := range out.Rows {
		out.Facts = append(out.Facts, Fact{
			Target: row.Ref, Field: productField, Value: row.Raw, Evidence: []Evidence{{ID: source.ID, Quote: row.Raw}},
		}, Fact{
			Target:   row.Ref,
			Field:    orderQuantityField,
			Value:    "50",
			Evidence: []Evidence{{ID: source.ID, Quote: "50 шт"}},
		})
	}
	require.NoError(t, acceptExtraction([]Source{source}, &out))
	for _, row := range out.Rows {
		require.NotEmpty(t, row.Questions)
	}
}

func TestRawConsistencyIgnoresCompatibilityAndSupportAsLicenseProof(t *testing.T) {
	line := Line{Raw: "Suite Pro, базовая лицензия на 1 год"}
	check := Check{ID: rawConsistency, Verdict: "yes"}
	citations := []Evidence{
		{ID: "p5.param0", Quote: "базовой лицензией"},
		{ID: "p5.param1", Quote: "1 год"},
	}
	fields := map[string]string{
		"p5.param0": "Совместимость с базовой лицензией",
		"p5.param1": "Срок технической поддержки: 1 год",
	}
	require.False(t, typedEvidenceSupports(check, Fact{}, line, Option{}, citations, fields))
}

func TestRowAmendmentOverridesLotCondition(t *testing.T) {
	set := RequirementSet{Lines: []Line{{Ref: "row"}}}
	applyFacts(&set, []Fact{
		{Target: "row", Field: "term", Value: "2 года", Action: "amended"},
		{Target: "lot", Field: "term", Value: "1 год", Action: "stated"},
	}, nil)
	require.Equal(t, "2 года", set.Lines[0].Value("term"))
	require.Empty(t, set.Lines[0].Questions)
	require.Len(t, set.Lines[0].History, 1)
}

func TestSplitDocumentKeepsLocalQuantitiesThatAddUpToTheTotal(t *testing.T) {
	for _, tc := range []struct {
		total string
		valid bool
	}{{"50", true}, {"60", false}} {
		t.Run(tc.total, func(t *testing.T) {
			const first = "Suite A, 20 шт"
			const second = "Suite B, 30 шт"
			source := Source{
				ID:     "d1-1",
				Anchor: "d1-1",
				Role:   dataRole,
				Text:   first + "; " + second + ". Всего " + tc.total + " шт",
			}
			out := Extraction{Rows: []Line{
				{Ref: "d1-1#1", Anchor: "d1-1", Raw: first, Sources: []string{"d1-1"}},
				{Ref: "d1-1#2", Anchor: "d1-1", Raw: second, Sources: []string{"d1-1"}},
			}}
			for i, quantity := range []string{"20", "30"} {
				row := out.Rows[i]
				out.Facts = append(out.Facts, Fact{
					Target:   row.Ref,
					Field:    productField,
					Value:    row.Raw,
					Evidence: []Evidence{{ID: source.ID, Quote: row.Raw}},
				}, Fact{
					Target: row.Ref, Field: orderQuantityField, Value: quantity,
					Evidence: []Evidence{{ID: source.ID, Quote: quantity + " шт"}},
				})
			}
			require.NoError(t, acceptExtraction([]Source{source}, &out))
			for _, row := range out.Rows {
				require.Equal(t, tc.valid, len(row.Questions) == 0)
			}
		})
	}
}

func TestArticleLabelDoesNotStartInsideAnotherArticle(t *testing.T) {
	source := Source{Text: "2. OTHER-SKU 1 шт"}
	require.Equal(t, []string{"other-sku"}, primaryArticles(source))
}
