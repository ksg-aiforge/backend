package matching

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestCatalogConditionEvidenceIsSpecificToTheOffer(t *testing.T) {
	for _, tc := range []struct {
		name, raw, field, fact, verdict, catalogue, quote string
		want                                              bool
	}{
		{"workstation unsupported", "защита рабочих станций", otherField, "защита рабочих станций", "yes", "Suite Pro", "Suite Pro", false},
		{"workstation supported", "защита рабочих станций", otherField, "защита рабочих станций", "yes", "Назначение: Защита рабочих станций", "Защита рабочих станций", true},
		{"negated functionality", "защита рабочих станций", otherField, "защита рабочих станций", "yes", "Защита рабочих станций не поддерживается", "Защита рабочих станций", false},
		{"function is required", "защита рабочих станций", otherField, "защита рабочих станций", "yes", "Требуется защита рабочих станций", "защита рабочих станций", false},
		{"function is compatible", "защита рабочих станций", otherField, "защита рабочих станций", "yes", "Совместимость: Защита рабочих станций", "Защита рабочих станций", false},
		{"function sold separately", "защита рабочих станций", otherField, "защита рабочих станций", "yes", "Защита рабочих станций доступна отдельно", "Защита рабочих станций", false},
		{"renewal option", "продление", licenseTypeField, "продление", "yes", "Возможность продления: доступна", "продления", false},
		{"renewal available", "продление", licenseTypeField, "продление", "yes", "Продление доступно", "Продление", false},
		{"renewal not a contradiction", "базовая лицензия", licenseTypeField, "базовая лицензия", "no", "Возможность продления: доступна", "продления", false},
		{"update period", "лицензия на 1 год", termField, "1 год", "yes", "Срок обновлений: 1 год", "1 год", false},
		{"duration in days", "лицензия на 90 дней", "", "", "yes", "Suite Pro", "Suite Pro", false},
		{"fixed duration in days", "лицензия на 90 дней", "", "", "yes", "Срок лицензии: 90 дней", "90 дней", true},
		{"perpetual duration", "бессрочная лицензия", "", "", "yes", "Suite Pro", "Suite Pro", false},
		{"perpetual offer", "бессрочная лицензия", "", "", "yes", "Срок лицензии: бессрочно", "бессрочно", true},
		{"explicit exclusion", "новая лицензия, не продление", "", "", "yes", "Тип лицензии: Новая лицензия", "Новая лицензия", true},
		{"explicit exclusion inline", "новая лицензия не продление", "", "", "yes", "Тип лицензии: Новая лицензия", "Новая лицензия", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := Check{ID: "r1", Verdict: tc.verdict}
			if tc.field == "" {
				check.ID = rawConsistency
			}
			fact := Fact{Field: tc.field, Value: tc.fact}
			fields := map[string]string{"p5.param0": tc.catalogue}
			quotes := []Evidence{{ID: "p5.param0", Quote: tc.quote}}
			require.Equal(t, tc.want, typedEvidenceSupports(check, fact, Line{Raw: tc.raw}, Option{}, quotes, fields))
		})
	}
}

func TestCatalogRefusalCannotQuoteOneOfTwoConflictingTerms(t *testing.T) {
	line := Line{Raw: "Suite Pro, лицензия на 1 год"}
	check := Check{ID: rawConsistency, Verdict: "no"}
	fields := map[string]string{"p5.param0": "Срок лицензии: 1 год", "p5.param1": "Срок действия: 2 года"}
	require.False(t, typedEvidenceSupports(check, Fact{}, line, Option{},
		[]Evidence{{ID: "p5.param1", Quote: "2 года"}}, fields))
}

func TestExactUnitlessTierReachesSelect(t *testing.T) {
	line := tierLine("25-49", "30")
	line.Raw = "Suite Pro, 25-49, 30 шт"
	line.Facts = append(line.Facts, Fact{Field: productField, Value: "Suite Pro"})
	card := tierProduct("100", "от 25 до 49", 25)
	card.Name = "Suite Pro"
	options := buildOptions(line, []entities.CatalogProduct{card})
	require.Len(t, options, 1)
	model := &scriptedModel{answers: []string{`{"options":[{"option_id":"o1","checks":[
		{"requirement_id":"r1","verdict":"yes","evidence":[{"id":"p1.param0","quote":"К-во узлов: от 25 до 49"}]},
		{"requirement_id":"r2","verdict":"yes","evidence":[{"id":"p1.name","quote":"Suite Pro"}]},
		{"requirement_id":"raw_consistency","verdict":"yes","evidence":[{"id":"p1.name","quote":"Suite Pro"}]}
	]}]}`}}
	selected, _, err := (Selector{Model: model}).assess(context.Background(), entities.MatchClaim{}, line, options)
	require.NoError(t, err)
	require.Len(t, selected, 1)
	quote, ok := quoteOption(line, selected[0].Items)
	require.True(t, ok)
	require.Equal(t, "3000.00", quote.Total)
}

func TestSplitSourceDoesNotInheritNeighbourLicenseTerm(t *testing.T) {
	source := Source{ID: "d1-1", Role: dataRole, Text: "Suite A на 1 год; Suite B бессрочная"}
	line := Line{Ref: "d1-1#2", Raw: "Suite B"}
	facts := []Fact{{Target: line.Ref, Field: termField, Value: "1 год",
		Evidence: []Evidence{{ID: source.ID, Quote: "1 год"}},
	}}
	text := splitSourceText(&line, source, facts)
	require.NotContains(t, text, "1 год")
	require.NotEmpty(t, line.Questions)
}

func TestSplitSourceDoesNotDropALicenseExclusion(t *testing.T) {
	source := Source{ID: "d1-1", Text: "Suite A, не продление; Suite B"}
	line := Line{Ref: "d1-1#1", Raw: "Suite A"}
	splitSourceText(&line, source, nil)
	require.NotEmpty(t, line.Questions)
}

func TestArticleMarkerAndCompatibilityContext(t *testing.T) {
	name := "Лицензия Foo, Артикул: № 123456"
	_, err := articleCase(t, name, "", name, "product=Foo")
	require.Error(t, err)
	set, err := articleCase(t, name, "", name, "product=Foo", "sku=123456")
	require.NoError(t, err)
	require.Equal(t, "123456", set.Lines[0].Value(skuField))
	name = "Лицензия Foo, Артикул товара: 123456"
	_, err = articleCase(t, name, "", name, "product=Foo")
	require.Error(t, err)
	set, err = articleCase(t, name, "", name, "product=Foo", "sku=123456")
	require.NoError(t, err)
	require.Equal(t, "123456", set.Lines[0].Value(skuField))

	source := Source{Name: "Модуль Foo", Text: "Модуль Foo. Совместимо с базовой лицензией, SKU KS-301"}
	require.Empty(t, primaryArticles(source))
	source.Text += "; Артикул модуля отсутствует"
	require.Empty(t, primaryArticles(source))
	source = Source{Text: "Комплект: SKU KS-500, совместим с KS-301, SKU KS-501"}
	require.Equal(t, []string{"ks-500", "ks-501"}, primaryArticles(source))
}

func TestDifferentCapacityMetricDoesNotProveRefusal(t *testing.T) {
	fact := Fact{Field: coverageField, Value: "50 устройств"}
	fields := map[string]string{"p5.param0": "Количество пользователей: 50", "p5.param1": "Количество устройств: 50"}
	quotes := []Evidence{{ID: "p5.param0", Quote: "Количество пользователей: 50"}}
	require.False(t, capacityEvidenceSupports(noVerdict, fact, quotes, fields))
}

func TestCardQuantityWithoutAUnitIsNotPricedAsPieces(t *testing.T) {
	qty := "50"
	line := Line{Sources: []string{"c1-1"}}
	seedOneRow(&line, entities.ProcurementItem{Quantity: &qty})
	require.NotEmpty(t, line.Questions)
	_, ok := quoteOption(line, []entities.CatalogProduct{tierProduct("100", "", 1)})
	require.False(t, ok)
}

func TestSelectorAcceptsCatalogLicenseAndDeliveryParameters(t *testing.T) {
	line := Line{Raw: "Suite Pro, базовая лицензия, электронная поставка, 36 месяцев", Facts: []Fact{
		{Field: productField, Value: "Suite Pro"},
		{Field: termField, Value: "36 месяцев"},
	}}
	card := entities.CatalogProduct{ProductID: 5, Name: "Suite Pro", Params: []entities.CatalogParam{
		{Name: "Тип лицензии", Value: "Базовая"},
		{Name: "Способ доставки", Value: "Электронный"},
		{Name: "Срок действия", Value: "36 мес."},
		{Name: "Срок обновлений", Value: "1 год"},
	}}
	model := &scriptedModel{answers: []string{`{"options":[{"option_id":"o1","checks":[
		{"requirement_id":"r1","verdict":"yes","evidence":[{"id":"p5.name","quote":"Suite Pro"}]},
		{"requirement_id":"r2","verdict":"yes","evidence":[{"id":"p5.param2","quote":"36 мес."}]},
		{"requirement_id":"raw_consistency","verdict":"yes","evidence":[
			{"id":"p5.param0","quote":"Базовая"},{"id":"p5.param1","quote":"Электронный"}]}
	]}]}`}}
	options := buildOptions(line, []entities.CatalogProduct{card})
	selected, _, err := (Selector{Model: model}).assess(context.Background(), entities.MatchClaim{}, line, options)
	require.NoError(t, err)
	require.Len(t, selected, 1)
}

func TestSelectorAcceptsCountedExtensionRights(t *testing.T) {
	price, vat := "100", false
	base := entities.CatalogProduct{
		ProductID: 7, SKU: "BASE", Name: "Suite Pro", Price: &price, HasVAT: &vat, MinQuantity: 1,
		Params: []entities.CatalogParam{{Name: "Количество пользователей", Value: "20"}},
	}
	extension := base
	extension.ProductID, extension.SKU = 9, "EXT"
	extension.Params = []entities.CatalogParam{
		{Name: "Количество пользователей", Value: "5"},
		{Name: "Артикул базовой лицензии", Value: "BASE"},
	}
	line := Line{Raw: "Suite Pro, 25 пользователей", Facts: []Fact{
		{Field: coverageField, Value: "25 пользователей"},
		{
			Field:     bundleField,
			Qualifier: permissionAllowed,
			Evidence:  []Evidence{{ID: "s", Quote: "Допускается комплект"}},
		},
	}}
	option, ok := makeOption(line, []entities.CatalogProduct{base, extension})
	require.True(t, ok)
	option.ID = "o1"
	model := &scriptedModel{answers: []string{`{"options":[{"option_id":"o1","checks":[
		{"requirement_id":"r1","verdict":"yes","evidence":[{"id":"calculated.coverage","quote":"25 user"}]},
		{"requirement_id":"raw_consistency","verdict":"yes","evidence":[{"id":"p7.name","quote":"Suite Pro"}]},
		{"requirement_id":"bundle_compatibility","verdict":"yes","evidence":[{"id":"p9.param1","quote":"BASE"}]},
		{"requirement_id":"added_rights","verdict":"yes","evidence":[{"id":"p9.param0","quote":"Количество пользователей: 5"}]}
	]}]}`}}
	selected, decisions, err := (Selector{Model: model}).assess(
		context.Background(),
		entities.MatchClaim{},
		line,
		[]Option{option},
	)
	require.NoError(t, err)
	require.Len(t, selected, 1, "%+v", decisions)
}
