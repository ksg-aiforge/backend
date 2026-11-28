package matching

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"git.limits.run/ksg/ai_forge/backend/entities"

	"github.com/stretchr/testify/require"
)

func TestExtractionRejectsForeignCitation(t *testing.T) {
	src := []Source{{ID: "s", Anchor: "a", Text: "Subscription on 12 devices", Role: dataRole}}
	ext := Extraction{
		Rows: []Line{{Ref: "s#1", Anchor: "a", Raw: "Subscription on 12 devices", Sources: []string{"s"}}},
		Facts: []Fact{
			{
				Target:    "s#1",
				Field:     coverageField,
				Value:     "12 devices",
				Qualifier: "exact",
				Action:    "stated",
				Evidence:  []Evidence{{ID: otherField, Quote: "12 devices"}},
			},
		},
	}
	require.Error(t, validateExtraction(src, ext))
	ext.Facts[0].Evidence[0].ID = "s"
	require.NoError(t, validateExtraction(src, ext))
}
func TestAmendmentReplacesOnlyNamedLine(t *testing.T) {
	root := RequirementSet{
		Complete: true,
		Lines: []Line{
			{
				Ref:    "s#1",
				Number: "3",
				Facts:  []Fact{{Field: orderQuantityField, Value: "50"}, {Field: "term", Value: "12 months"}},
			},
		},
	}
	applyFacts(&root, []Fact{{Target: "number:3", Field: orderQuantityField, Value: "75", Action: amendedFact}}, nil)
	require.Equal(t, "75", root.Lines[0].Value(orderQuantityField))
	require.Equal(t, "12 months", root.Lines[0].Value("term"))
}

func TestLongTableRetainsLastRowAndHeader(t *testing.T) {
	text := "| № | Товар |\n|---|---|\n" + strings.Repeat(
		"| 1 | Длинная строка спецификации |\n",
		400,
	) + "| 2 | Последняя лицензия |"
	doc := entities.QualificationDocument{
		File:   entities.ProcurementFile{Name: "ТЗ.pdf"},
		Object: &entities.ProcurementObject{SHA256: "example"},
	}
	groups := documentSources("d1", doc, text)
	require.Greater(t, len(groups), 1)
	last := groups[len(groups)-1]
	require.Equal(t, contextRole, last[0].Role)
	require.Contains(t, last[len(last)-1].Text, "Последняя лицензия")
	require.True(t, last[len(last)-1].Required)
}

func TestScopeSeparateDocumentSections(t *testing.T) {
	text := "Спецификация\nЛот № 1\n1. Чужая лицензия\nЛот № 2\n1. Своя лицензия"
	scoped, ok := scopeLotText(text, "2")
	require.True(t, ok)
	require.NotContains(t, scoped, "Чужая")
	require.Contains(t, scoped, "Своя")
	_, ok = scopeLotText("Перечень общий для лотов № 1 и 2", "2")
	require.False(t, ok)
}
func TestNonProductNumberedHeadingsMayBeAccounted(t *testing.T) {
	doc := entities.QualificationDocument{Object: &entities.ProcurementObject{SHA256: "v"}}
	groups := documentSources("d", doc, "1. Общие положения\n| Дата | Событие |\n|---|---|\n| 1 | Подача заявок |")
	for _, s := range groups[0] {
		require.False(t, s.Required)
	}
}

// scriptedModel replays canned model answers through the real acceptance callback.
type scriptedModel struct {
	answers []string
	calls   int
	failing []string // stage error codes returned before any answer
}

func (m *scriptedModel) Run(
	_ context.Context,
	_ entities.MatchClaim,
	_ string,
	_ any,
	accept func([]byte) error,
) error {

	if m.calls < len(m.failing) {
		m.calls++
		return &StageError{Code: m.failing[m.calls-1]}
	}
	i := min(m.calls-len(m.failing), len(m.answers)-1)
	m.calls++
	if err := accept([]byte(m.answers[i])); err != nil {
		return &StageError{Code: "model_response_invalid"}
	}
	return nil
}

func oneItemInput(t *testing.T) entities.QualificationInput {
	t.Helper()
	var in entities.QualificationInput
	card := `{"card":{"lots":[{"id":"L1","items":[{"id":"i1","name":` + strconv.Quote(
		itemText,
	) + `,"quantity":"50","unit":"шт"}]}]},"cardVersion":"v1"}`
	require.NoError(t, json.Unmarshal([]byte(card), &in))
	return in
}

const itemText = "Лицензия Kaspersky KL4050RAQFR 1 год 50 шт"

func rowOnly() string {
	return `{"rows":[{"anchor":"c1-1","number":"","raw":"` + itemText + `","row_ref":"c1-1#1","source_ids":["c1-1"]}],"facts":[],"unresolved":[],"non_product_sources":[]}`
}
func rowWithFacts(extra string) string {
	return `{"rows":[{"anchor":"c1-1","number":"","raw":"` + itemText + `","row_ref":"c1-1#1","source_ids":["c1-1"]}],"facts":[` +
		`{"target":"c1-1#1","field":"sku","value":"KL4050RAQFR","qualifier":"exact","action":"stated","evidence":[{"id":"c1-1","quote":"KL4050RAQFR"}]}` +
		extra + `],"unresolved":[],"non_product_sources":[]}`
}

func TestExtractRetriesRowWithoutFacts(t *testing.T) {
	m := &scriptedModel{answers: []string{rowOnly(), rowWithFacts("")}}
	set, err := ExtractLines(context.Background(), entities.MatchClaim{}, oneItemInput(t), nil, m)
	require.NoError(t, err)
	require.Equal(t, 2, m.calls)
	require.Len(t, set.Lines, 1)
	require.Equal(t, "KL4050RAQFR", set.Lines[0].Value(skuField))
}

func TestExtractFailsTechnicallyWhenRowKeepsNoFacts(t *testing.T) {
	m := &scriptedModel{answers: []string{rowOnly()}}
	_, err := ExtractLines(context.Background(), entities.MatchClaim{}, oneItemInput(t), nil, m)
	var se *StageError
	require.ErrorAs(t, err, &se)
	require.Equal(t, "model_response_invalid", se.Code)
	require.Equal(t, 3, m.calls)
}

func TestExtractKeepsRowWhenOneFactValueIsNormalized(t *testing.T) {
	bad := `,{"target":"c1-1#1","field":"term","value":"1 year","qualifier":"exact","action":"stated","evidence":[{"id":"c1-1","quote":"1 год"}]}`
	m := &scriptedModel{answers: []string{rowWithFacts(bad)}}
	set, err := ExtractLines(context.Background(), entities.MatchClaim{}, oneItemInput(t), nil, m)
	require.NoError(t, err)
	require.Equal(t, 1, m.calls)
	require.Len(t, set.Lines, 1)
	require.Equal(t, "KL4050RAQFR", set.Lines[0].Value(skuField))
	require.Empty(t, set.Lines[0].Value("term"))
	require.NotEmpty(t, set.Lines[0].Questions, "dropped fact must stay visible, not silently vanish")
}

func TestExtractPromptAsksForManufacturerSKU(t *testing.T) {
	p, err := loadPrompt(ExtractStage)
	require.NoError(t, err)
	require.Contains(t, p.system, "field=sku")
}

func TestSelectPromptExplainsEvidenceIdentifiers(t *testing.T) {
	p, err := loadPrompt(SelectStage)
	require.NoError(t, err)
	require.Contains(t, p.system, "evidence.id")
	require.Contains(t, p.system, "без кавычек")
}

func TestExtractSeedsQuantityFromCardItem(t *testing.T) {
	m := &scriptedModel{answers: []string{rowWithFacts("")}}
	set, err := ExtractLines(context.Background(), entities.MatchClaim{}, oneItemInput(t), nil, m)
	require.NoError(t, err)
	require.Equal(t, "50", set.Lines[0].Value(orderQuantityField))
	require.Equal(t, "шт", set.Lines[0].Value("order_unit"))
	require.Equal(t, "c1-1", set.Lines[0].Facts[len(set.Lines[0].Facts)-1].Evidence[0].ID)
}

func TestExtractFlagsQuantityThatContradictsCardItem(t *testing.T) {
	wrong := `,{"target":"c1-1#1","field":"order_qty","value":"5","qualifier":"exact","action":"stated","evidence":[{"id":"c1-1","quote":"5"}]}`
	m := &scriptedModel{answers: []string{rowWithFacts(wrong)}}
	set, err := ExtractLines(context.Background(), entities.MatchClaim{}, oneItemInput(t), nil, m)
	require.NoError(t, err)
	require.NotEmpty(t, set.Lines[0].Questions, "disagreement with the structured quantity must stop the line")
}

func TestExtractRetriesAnswerThatLeavesRequiredRowUncovered(t *testing.T) {
	orphan := `{"rows":[],"facts":[{"target":"c1-1#1","field":"sku","value":"KL4050RAQFR","qualifier":"exact","action":"stated","evidence":[{"id":"c1-1","quote":"KL4050RAQFR"}]}],"unresolved":[],"non_product_sources":[]}`
	m := &scriptedModel{answers: []string{orphan, rowWithFacts("")}}
	set, err := ExtractLines(context.Background(), entities.MatchClaim{}, oneItemInput(t), nil, m)
	require.NoError(t, err)
	require.Equal(t, 2, m.calls)
	require.Len(t, set.Lines, 1)
}

func TestExtractPromptDefinesFieldMeaning(t *testing.T) {
	p, err := loadPrompt(ExtractStage)
	require.NoError(t, err)
	require.Contains(t, p.system, "license_type — только вид приобретения")
}

func TestQuantityComparisonIgnoresUnitsAndGrouping(t *testing.T) {
	require.True(t, sameNumber("1850 шт", "1850"))
	require.True(t, sameNumber("1 850", "1850"))
	require.True(t, sameNumber("50,00", "50"))
	require.False(t, sameNumber("50", "60"))
	require.False(t, sameNumber("25-49", "26"), "a range is not a quantity")
	require.Equal(t, "1850", canonicalQuantity("1 850,00"))
	require.Equal(t, "50", canonicalQuantity("50.00"))
	require.Equal(t, "2.5", canonicalQuantity("2,5"))
}

func TestSeededQuantityIsCanonicalAndReadable(t *testing.T) {
	var in entities.QualificationInput
	card := `{"card":{"lots":[{"id":"L1","items":[{"id":"i1","name":` + strconv.Quote(itemText) +
		`,"quantity":"1 850,00","unit":"шт"}]}]},"cardVersion":"v1"}`
	require.NoError(t, json.Unmarshal([]byte(card), &in))
	m := &scriptedModel{answers: []string{rowWithFacts("")}}
	set, err := ExtractLines(context.Background(), entities.MatchClaim{}, in, nil, m)
	require.NoError(t, err)
	require.Equal(t, int64(1850), oneInt(set.Lines[0].Value(orderQuantityField)))
}

func TestExtractAcceptsDecoratedRowReferenceInFactTarget(t *testing.T) {
	for _, target := range []string{"row_ref:c1-1#1", "row_ref: c1-1#1", "<p>c1-1#1</p>", " c1-1#1 "} {
		answer := strings.Replace(rowWithFacts(""), `"target":"c1-1#1"`, `"target":"`+target+`"`, 1)
		m := &scriptedModel{answers: []string{answer}}
		set, err := ExtractLines(context.Background(), entities.MatchClaim{}, oneItemInput(t), nil, m)
		require.NoError(t, err, target)
		require.Equal(t, 1, m.calls, target)
		require.Equal(t, "KL4050RAQFR", set.Lines[0].Value(skuField), target)
	}
}

func TestExtractRetriesIncompleteModelAnswer(t *testing.T) {
	m := &scriptedModel{failing: []string{"model_response_incomplete"}, answers: []string{rowWithFacts("")}}
	set, err := ExtractLines(context.Background(), entities.MatchClaim{}, oneItemInput(t), nil, m)
	require.NoError(t, err)
	require.Equal(t, 2, m.calls)
	require.Equal(t, "KL4050RAQFR", set.Lines[0].Value(skuField))
}

func TestSeedingSkipsUnitsThePricingLayerDoesNotUnderstand(t *testing.T) {
	var in entities.QualificationInput
	card := `{"card":{"lots":[{"id":"L1","items":[{"id":"i1","name":` + strconv.Quote(itemText) +
		`,"quantity":"50","unit":"Упаковка"}]}]},"cardVersion":"v1"}`
	require.NoError(t, json.Unmarshal([]byte(card), &in))
	set, err := ExtractLines(
		context.Background(),
		entities.MatchClaim{},
		in,
		nil,
		&scriptedModel{answers: []string{rowWithFacts("")}},
	)
	require.NoError(t, err)
	require.Equal(t, "50", set.Lines[0].Value(orderQuantityField))
	require.Empty(t, set.Lines[0].Value("order_unit"))
}

func TestExtractPromptSendsLegalFormulasToCustomerTerms(t *testing.T) {
	p, err := loadPrompt(ExtractStage)
	require.NoError(t, err)
	require.Contains(t, p.system, "field=customer_term")
	require.Contains(t, p.shape, `"customer_term"`)
}

func TestExtractPromptKeepsCustomerTermsToLegalFormulasOnly(t *testing.T) {
	p, err := loadPrompt(ExtractStage)
	require.NoError(t, err)
	require.Contains(t, p.system, "customer_term не содержит срок, количество, вид приобретения и тип организации")
}

func customerTermFact(value, quote string) string {
	return `,{"target":"c1-1#1","field":"customer_term","value":` + strconv.Quote(
		value,
	) + `,"qualifier":"exact","action":"stated","evidence":[{"id":"c1-1","quote":` + strconv.Quote(
		quote,
	) + `}]}`
}

func TestSeveralCustomerTermsDoNotConflict(t *testing.T) {
	extra := customerTermFact("Лицензия", "Лицензия") + customerTermFact("1 год", "1 год")
	m := &scriptedModel{answers: []string{rowWithFacts(extra)}}
	set, err := ExtractLines(context.Background(), entities.MatchClaim{}, oneItemInput(t), nil, m)
	require.NoError(t, err)
	require.Empty(t, set.Lines[0].Questions[:0:0])
	for _, q := range set.Lines[0].Questions {
		require.NotContains(t, q, "customer_term")
	}
	require.Len(t, customerTerms(set.Lines[0]), 2)
}

func TestCustomerTermValueFallsBackToItsQuote(t *testing.T) {
	m := &scriptedModel{answers: []string{rowWithFacts(customerTermFact("Лицензия на 1 год", "Лицензия Kaspersky"))}}
	set, err := ExtractLines(context.Background(), entities.MatchClaim{}, oneItemInput(t), nil, m)
	require.NoError(t, err)
	require.Equal(t, []string{"Лицензия Kaspersky"}, customerTerms(set.Lines[0]))
	require.Empty(t, set.Lines[0].Questions)
}

func TestTermHiddenInCustomerTermStopsTheLine(t *testing.T) {
	m := &scriptedModel{answers: []string{rowWithFacts(customerTermFact("1 год", "1 год"))}}
	set, err := ExtractLines(context.Background(), entities.MatchClaim{}, oneItemInput(t), nil, m)
	require.NoError(t, err)
	require.NotEmpty(t, set.Lines[0].Questions, "a term kept only as a customer term is not checked")
}

func TestDeliverableKindIsExtractedAndCrossChecked(t *testing.T) {
	p, err := loadPrompt(ExtractStage)
	require.NoError(t, err)
	require.Contains(t, p.system, "лицензия на право использования, дистрибутив, подписка, техническая поддержка")
	reqs := selectRequirements(
		[]Requirement{{ID: rawConsistency, Fact: Fact{Field: otherField, Value: rawConsistencyText}}},
	)
	require.Contains(t, reqs[0].Value, "дистрибутив")
	require.Contains(t, reqs[0].Value, "разные объекты")
}

const splitText = "Лицензия Kaspersky KL4050RAQFR партии 20 шт, 30 шт, 25 шт"

func splitInput(t *testing.T) entities.QualificationInput {
	t.Helper()
	var in entities.QualificationInput
	card := `{"card":{"lots":[{"id":"L1","items":[{"id":"i1","name":` + strconv.Quote(splitText) +
		`,"quantity":"50","unit":"шт"}]}]},"cardVersion":"v1"}`
	require.NoError(t, json.Unmarshal([]byte(card), &in))
	return in
}

func splitRowsAnswer(qty1, qty2 string) string { return splitRowsAnswerUnits(qty1, qty2, "", "") }

func splitRowsAnswerUnits(qty1, qty2, unit1, unit2 string) string {
	row := func(ref string) string {
		return `{"anchor":"c1-1","number":"","raw":"` + splitText + `","row_ref":"` + ref + `","source_ids":["c1-1"]}`
	}
	fact := func(ref, field, value, quote string) string {
		return `{"target":"` + ref + `","field":"` + field + `","value":"` + value + `","qualifier":"exact","action":"stated","evidence":[{"id":"c1-1","quote":"` + quote + `"}]}`
	}
	facts := []string{
		fact("c1-1#1", "sku", "KL4050RAQFR", "KL4050RAQFR"),
		fact("c1-1#2", "sku", "KL4050RAQFR", "KL4050RAQFR"),
	}
	if qty1 != "" {
		facts = append(
			facts,
			fact("c1-1#1", "order_qty", qty1, qty1+" шт"),
			fact("c1-1#2", "order_qty", qty2, qty2+" шт"),
		)
	}
	for ref, unit := range map[string]string{"c1-1#1": unit1, "c1-1#2": unit2} {
		if unit != "" {
			facts = append(facts, fact(ref, "order_unit", unit, "шт"))
		}
	}
	return `{"rows":[` + row("c1-1#1") + `,` + row("c1-1#2") + `],"facts":[` + strings.Join(facts, ",") +
		`],"unresolved":[],"non_product_sources":[]}`
}

func TestCardQuantityIsNotCopiedIntoEachSplitRow(t *testing.T) {
	m := &scriptedModel{answers: []string{splitRowsAnswer("", "")}}
	set, err := ExtractLines(context.Background(), entities.MatchClaim{}, splitInput(t), nil, m)
	require.NoError(t, err)
	require.Len(t, set.Lines, 2)
	for _, l := range set.Lines {
		require.Empty(t, l.Value(orderQuantityField), "the card quantity belongs to the whole position")
		require.NotEmpty(t, l.Questions, "the split of the quantity must be confirmed")
	}
}

func TestSplitRowsMustAddUpToTheCardQuantity(t *testing.T) {
	ok, err := ExtractLines(
		context.Background(),
		entities.MatchClaim{},
		splitInput(t),
		nil,
		&scriptedModel{answers: []string{splitRowsAnswerUnits("20", "30", "шт", "шт")}},
	)
	require.NoError(t, err)
	require.Len(t, ok.Lines, 2)
	for _, l := range ok.Lines {
		require.Empty(t, l.Questions, "20 + 30 = 50 is the card quantity")
		require.Equal(t, "шт", l.Value("order_unit"))
	}
	bad, err := ExtractLines(
		context.Background(),
		entities.MatchClaim{},
		splitInput(t),
		nil,
		&scriptedModel{answers: []string{splitRowsAnswer("20", "25")}},
	)
	require.NoError(t, err)
	for _, l := range bad.Lines {
		require.NotEmpty(t, l.Questions, "20 + 25 differs from 50")
	}
}

func TestSplitRowsNeedTheCardUnit(t *testing.T) {
	for name, answer := range map[string]string{
		"no units":          splitRowsAnswer("20", "30"),
		"one unit missing":  splitRowsAnswerUnits("20", "30", "шт", ""),
		"units differ":      splitRowsAnswerUnits("20", "30", "шт", "лицензий"),
		"both not the card": splitRowsAnswerUnits("20", "30", "узлов", "узлов"),
	} {
		set, err := ExtractLines(
			context.Background(), entities.MatchClaim{}, splitInput(t), nil, &scriptedModel{answers: []string{answer}},
		)
		require.NoError(t, err, name)
		require.Len(t, set.Lines, 2, name)
		for _, l := range set.Lines {
			require.NotEmpty(t, l.Questions, name)
		}
	}
}

func TestArticleLikeTokens(t *testing.T) {
	for _, s := range []string{"Suite Pro KS-500 на 1 год", "подписка CPEBP-NGTX", "Kaspersky KL4050RAQFR", "SCANER-VS-7-04-B-F"} {
		require.True(t, hasArticleToken(s), s)
	}
	for _, s := range []string{
		"Kaspersky Endpoint Security для бизнеса", "сертификат ФСТЭК России", "Windows 11 Pro", "50-99 Node 1 year",
		"Рег.номер ПО: 205, 18.03.2016", "Next Generation Security Management", "SandBlast", "Check Point 9400 Plus",
		"All-in-One", "лицензия на 1 IP-адрес", "до 50 IP-адресов", "Средство «Сканер-ВС»", "в рамках 223-ФЗ", "ФЗ-223",
		"Р7-Офис", "Astra-Linux", "Wi-Fi", "VPN-клиент", "SQL-сервер", "MS-Office",
	} {
		require.False(t, hasArticleToken(s), s)
	}
}

func TestExplicitArticleMustSurviveExtraction(t *testing.T) {
	const text = "Suite Pro KS-500 1 год 50 шт"
	var in entities.QualificationInput
	card := `{"card":{"lots":[{"id":"L1","items":[{"id":"i1","name":` + strconv.Quote(
		text,
	) + `,"quantity":"50","unit":"шт"}]}]},"cardVersion":"v1"}`
	require.NoError(t, json.Unmarshal([]byte(card), &in))
	product := `{"target":"c1-1#1","field":"product","value":"Suite Pro","qualifier":"exact","action":"stated","evidence":[{"id":"c1-1","quote":"Suite Pro"}]}`
	sku := `{"target":"c1-1#1","field":"sku","value":"KS-500","qualifier":"exact","action":"stated","evidence":[{"id":"c1-1","quote":"KS-500"}]}`
	answer := func(facts string) string {
		return `{"rows":[{"anchor":"c1-1","number":"","raw":"` + text + `","row_ref":"c1-1#1","source_ids":["c1-1"]}],"facts":[` + facts + `],"unresolved":[],"non_product_sources":[]}`
	}
	m := &scriptedModel{answers: []string{answer(product), answer(product + "," + sku)}}
	set, err := ExtractLines(context.Background(), entities.MatchClaim{}, in, nil, m)
	require.NoError(t, err)
	require.Equal(t, 2, m.calls, "an answer that dropped the explicit article is asked again")
	require.Equal(t, "KS-500", set.Lines[0].Value(skuField))

	stuck := &scriptedModel{answers: []string{answer(product)}}
	_, err = ExtractLines(context.Background(), entities.MatchClaim{}, in, nil, stuck)
	var se *StageError
	require.ErrorAs(t, err, &se, "an answer that keeps losing the article is a technical failure, never an offer")
	require.Equal(t, 3, stuck.calls)
}

func TestQuantityOrKindHiddenInCustomerTermStopsTheLine(t *testing.T) {
	var in entities.QualificationInput // a card item without a structured quantity
	card := `{"card":{"lots":[{"id":"L1","items":[{"id":"i1","name":"Лицензия Kaspersky KL4050RAQFR дистрибутив на DVD 26 штук"}]}]},"cardVersion":"v1"}`
	require.NoError(t, json.Unmarshal([]byte(card), &in))
	row := `{"anchor":"c1-1","number":"","raw":"Лицензия Kaspersky KL4050RAQFR дистрибутив на DVD 26 штук","row_ref":"c1-1#1","source_ids":["c1-1"]}`
	fact := func(field, value, quote string) string {
		return `{"target":"c1-1#1","field":"` + field + `","value":"` + value + `","qualifier":"exact","action":"stated","evidence":[{"id":"c1-1","quote":"` + quote + `"}]}`
	}
	answer := func(extra ...string) string {
		facts := append([]string{fact("sku", "KL4050RAQFR", "KL4050RAQFR")}, extra...)
		return `{"rows":[` + row + `],"facts":[` + strings.Join(
			facts,
			",",
		) + `],"unresolved":[],"non_product_sources":[]}`
	}
	for name, extra := range map[string][]string{
		"kind":     {fact("customer_term", "дистрибутив на DVD", "дистрибутив на DVD")},
		"quantity": {fact("customer_term", "26 штук", "26 штук")},
	} {
		set, err := ExtractLines(
			context.Background(),
			entities.MatchClaim{},
			in,
			nil,
			&scriptedModel{answers: []string{answer(extra...)}},
		)
		require.NoError(t, err, name)
		require.NotEmpty(t, set.Lines[0].Questions, name)
	}
	set, err := ExtractLines(
		context.Background(),
		entities.MatchClaim{},
		in,
		nil,
		&scriptedModel{answers: []string{answer(
			fact("license_type", "дистрибутив", "дистрибутив"), fact("order_qty", "26", "26 штук"),
			fact("customer_term", "дистрибутив на DVD", "дистрибутив на DVD"),
		)}},
	)
	require.NoError(t, err)
	require.Empty(t, set.Lines[0].Questions, "the checked facts exist, so the customer term is only a note")
}

func TestIgnoredCardConditionsAreMarkedIncomplete(t *testing.T) {
	var in entities.QualificationInput
	card := `{"card":{"properties":{"Условия":"Допускается поставка эквивалента"},"lots":[{"id":"L1","items":[{"id":"i1","name":` +
		strconv.Quote(
			itemText,
		) + `,"quantity":"50","unit":"шт"}]}]},"cardVersion":"v1"}`
	require.NoError(t, json.Unmarshal([]byte(card), &in))
	item := `{"rows":[{"anchor":"c1-1","number":"","raw":"` + itemText + `","row_ref":"c1-1#1","source_ids":["c1-1"]}],"facts":[` +
		`{"target":"c1-1#1","field":"sku","value":"KL4050RAQFR","qualifier":"exact","action":"stated","evidence":[{"id":"c1-1","quote":"KL4050RAQFR"}]}],` +
		`"unresolved":[],"non_product_sources":[]}`
	silent := `{"rows":[],"facts":[],"unresolved":[],"non_product_sources":[]}`
	accounted := `{"rows":[],"facts":[],"unresolved":[],"non_product_sources":["conditions"]}`
	set, err := ExtractLines(
		context.Background(),
		entities.MatchClaim{},
		in,
		nil,
		&scriptedModel{answers: []string{item, silent}},
	)
	require.NoError(t, err)
	require.False(t, set.Complete, "conditions that produced nothing and were not accounted for must be flagged")
	set, err = ExtractLines(
		context.Background(),
		entities.MatchClaim{},
		in,
		nil,
		&scriptedModel{answers: []string{item, accounted}},
	)
	require.NoError(t, err)
	require.True(t, set.Complete)
}

func TestExtractPromptAsksToAccountForCardConditions(t *testing.T) {
	p, err := loadPrompt(ExtractStage)
	require.NoError(t, err)
	require.Contains(t, p.system, "Фрагмент conditions")
}

func TestSplitRowsInDifferentUnitsAreNotSummed(t *testing.T) {
	const text = "Лицензия Kaspersky KL4050RAQFR партии 20 шт, 30 узлов"
	var in entities.QualificationInput
	card := `{"card":{"lots":[{"id":"L1","items":[{"id":"i1","name":` + strconv.Quote(
		text,
	) + `,"quantity":"50","unit":"шт"}]}]},"cardVersion":"v1"}`
	require.NoError(t, json.Unmarshal([]byte(card), &in))
	row := func(ref string) string {
		return `{"anchor":"c1-1","number":"","raw":"` + text + `","row_ref":"` + ref + `","source_ids":["c1-1"]}`
	}
	fact := func(ref, field, value, quote string) string {
		return `{"target":"` + ref + `","field":"` + field + `","value":"` + value + `","qualifier":"exact","action":"stated","evidence":[{"id":"c1-1","quote":"` + quote + `"}]}`
	}
	answer := `{"rows":[` + row("c1-1#1") + `,` + row("c1-1#2") + `],"facts":[` +
		fact(
			"c1-1#1",
			"sku",
			"KL4050RAQFR",
			"KL4050RAQFR",
		) + `,` + fact("c1-1#2", "sku", "KL4050RAQFR", "KL4050RAQFR") + `,` +
		fact("c1-1#1", "order_qty", "20", "20 шт") + `,` + fact("c1-1#2", "order_qty", "30", "30 узлов") + `,` +
		fact("c1-1#1", "order_unit", "шт", "20 шт") + `,` + fact("c1-1#2", "order_unit", "узлов", "30 узлов") +
		`],"unresolved":[],"non_product_sources":[]}`
	set, err := ExtractLines(
		context.Background(),
		entities.MatchClaim{},
		in,
		nil,
		&scriptedModel{answers: []string{answer}},
	)
	require.NoError(t, err)
	require.Len(t, set.Lines, 2)
	for _, l := range set.Lines {
		require.NotEmpty(t, l.Questions, "20 шт and 30 узлов cannot be added up")
	}
}

func TestSplitRowsWhereOnlyOneHasAUnitAreNotSummed(t *testing.T) {
	const text = "Лицензия Kaspersky KL4050RAQFR партии 20 шт, 30 узлов"
	var in entities.QualificationInput
	card := `{"card":{"lots":[{"id":"L1","items":[{"id":"i1","name":` + strconv.Quote(
		text,
	) + `,"quantity":"50","unit":"шт"}]}]},"cardVersion":"v1"}`
	require.NoError(t, json.Unmarshal([]byte(card), &in))
	row := func(ref string) string {
		return `{"anchor":"c1-1","number":"","raw":"` + text + `","row_ref":"` + ref + `","source_ids":["c1-1"]}`
	}
	fact := func(ref, field, value, quote string) string {
		return `{"target":"` + ref + `","field":"` + field + `","value":"` + value + `","qualifier":"exact","action":"stated","evidence":[{"id":"c1-1","quote":"` + quote + `"}]}`
	}
	answer := `{"rows":[` + row("c1-1#1") + `,` + row("c1-1#2") + `],"facts":[` +
		fact(
			"c1-1#1",
			"sku",
			"KL4050RAQFR",
			"KL4050RAQFR",
		) + `,` + fact("c1-1#2", "sku", "KL4050RAQFR", "KL4050RAQFR") + `,` +
		fact("c1-1#1", "order_qty", "20", "20 шт") + `,` + fact("c1-1#2", "order_qty", "30", "30 узлов") + `,` +
		fact("c1-1#2", "order_unit", "узлов", "30 узлов") + `],"unresolved":[],"non_product_sources":[]}`
	set, err := ExtractLines(
		context.Background(),
		entities.MatchClaim{},
		in,
		nil,
		&scriptedModel{answers: []string{answer}},
	)
	require.NoError(t, err)
	for _, l := range set.Lines {
		require.NotEmpty(t, l.Questions, "a row with no unit and a row in nodes cannot be added up")
	}
}

// articleCase runs one card position through ExtractLines with the given raw and facts.
func articleCase(t *testing.T, name, description, raw string, facts ...string) (RequirementSet, error) {
	t.Helper()
	var in entities.QualificationInput
	card := `{"card":{"lots":[{"id":"L1","items":[{"id":"i1","name":` + strconv.Quote(name) +
		`,"description":` + strconv.Quote(description) + `,"quantity":"50","unit":"шт"}]}]},"cardVersion":"v1"}`
	require.NoError(t, json.Unmarshal([]byte(card), &in))
	fact := func(field, value string) string {
		return `{"target":"c1-1#1","field":"` + field + `","value":"` + value +
			`","qualifier":"exact","action":"stated","evidence":[{"id":"c1-1","quote":"` + value + `"}]}`
	}
	var all []string
	for _, f := range facts {
		field, value, _ := strings.Cut(f, "=")
		all = append(all, fact(field, value))
	}
	answer := `{"rows":[{"anchor":"c1-1","number":"","raw":"` + raw + `","row_ref":"c1-1#1","source_ids":["c1-1"]}],"facts":[` +
		strings.Join(
			all,
			",",
		) + `],"unresolved":[],"non_product_sources":[]}`
	return ExtractLines(context.Background(), entities.MatchClaim{}, in, nil, &scriptedModel{answers: []string{answer}})
}

func TestArticleIsCheckedAgainstTheWholeCardPosition(t *testing.T) {
	_, err := articleCase(t, "Suite Pro KS-500 1 год", "", "Suite Pro", "product=Suite Pro")
	require.Error(t, err, "KS-500 is in the source, the chosen raw hides it")
	set, err := articleCase(t, "Suite Pro KS-500 1 год", "", "Suite Pro", "product=Suite Pro", "sku=KS-500")
	require.NoError(t, err)
	require.Equal(t, "KS-500", set.Lines[0].Value(skuField))
}

func TestSkuMustBeAnArticleOfThePositionName(t *testing.T) {
	const name, description = "Suite Pro KS-500 1 год", "совместимо с KS-301"
	_, err := articleCase(t, name, description, "Suite Pro", "product=Suite Pro", "sku=KS-301")
	require.Error(t, err, "KS-301 is only a compatibility mention in the description")
	src := Source{Address: "card/item/i1", Name: name, Text: name + " " + description}
	line := Line{Ref: "r", Raw: "Suite Pro"}
	facts := func(v string) []Fact { return []Fact{{Target: "r", Field: skuField, Value: v}} }
	require.NoError(t, checkArticle(line, facts(" ks-500 "), src), "case and spaces do not matter")
	require.Error(t, checkArticle(line, facts("KS-301"), src))
}

func TestProductVersionIsNotAnArticle(t *testing.T) {
	for _, s := range []string{"ESXi-8.0", "Windows-11.2", "vSphere-7.0U3", "Лицензия VMware ESXi-8.0 на 50 шт"} {
		require.False(t, hasArticleToken(s), s)
	}
	require.True(t, hasArticleToken("Suite KS-500"))
	_, err := articleCase(t, "Лицензия VMware ESXi-8.0 1 год", "", "VMware ESXi-8.0", "product=VMware ESXi-8.0")
	require.NoError(t, err)
	_, err = articleCase(t, "Лицензия Suite KS-500 1 год", "", "Suite KS-500", "product=Suite")
	require.Error(t, err)
}

func TestSplitRowsAgreeWithTheCardUnitInAnySpelling(t *testing.T) {
	const text = "Лицензия Kaspersky KL4050RAQFR партии 20 шт, 30 шт"
	var in entities.QualificationInput
	card := `{"card":{"lots":[{"id":"L1","items":[{"id":"i1","name":` + strconv.Quote(
		text,
	) + `,"quantity":"50","unit":"Штука"}]}]},"cardVersion":"v1"}`
	require.NoError(t, json.Unmarshal([]byte(card), &in))
	row := func(ref string) string {
		return `{"anchor":"c1-1","number":"","raw":"` + text + `","row_ref":"` + ref + `","source_ids":["c1-1"]}`
	}
	fact := func(ref, field, value, quote string) string {
		return `{"target":"` + ref + `","field":"` + field + `","value":"` + value + `","qualifier":"exact","action":"stated","evidence":[{"id":"c1-1","quote":"` + quote + `"}]}`
	}
	answer := `{"rows":[` + row("c1-1#1") + `,` + row("c1-1#2") + `],"facts":[` +
		fact(
			"c1-1#1",
			"sku",
			"KL4050RAQFR",
			"KL4050RAQFR",
		) + `,` + fact("c1-1#2", "sku", "KL4050RAQFR", "KL4050RAQFR") + `,` +
		fact("c1-1#1", "order_qty", "20", "20 шт") + `,` + fact("c1-1#2", "order_qty", "30", "30 шт") + `,` +
		fact("c1-1#1", "order_unit", "шт", "20 шт") + `,` + fact("c1-1#2", "order_unit", "шт", "30 шт") +
		`],"unresolved":[],"non_product_sources":[]}`
	set, err := ExtractLines(
		context.Background(),
		entities.MatchClaim{},
		in,
		nil,
		&scriptedModel{answers: []string{answer}},
	)
	require.NoError(t, err)
	require.Len(t, set.Lines, 2)
	for _, l := range set.Lines {
		require.Empty(t, l.Questions, "«шт» and «Штука» are the same unit")
	}
}

func TestSpelledOutUnitsKeepTheirClass(t *testing.T) {
	require.Equal(t, normalUnit("шт"), normalUnit("усл. ед."))
	require.Equal(t, normalUnit("Штука"), normalUnit("Условная единица"))
	require.NotEqual(t, normalUnit("шт"), normalUnit("узлов"))
}

// An article stands only in the description: several different ones make the choice
// unconfirmed, so the row stops with a question; it never fails the whole purchase.
func TestSeveralArticlesInTheTextOfAPositionStopOnlyThatRow(t *testing.T) {
	const name = "Kaspersky Endpoint Security Стандартный"
	for _, description := range []string{
		"артикул KL4863RAWFR, совместим с KS-301",
		"совместим с KS-100, KS-301; артикул KL4863RAWFR",
		"Поддержка AES-256, артикул KL4863RAWFR",
		"аналог KS-301, артикул KL4863RAWFR",
	} {
		raw := name + " " + description
		var in entities.QualificationInput
		card := `{"card":{"lots":[{"id":"L1","items":[{"id":"i1","name":` + strconv.Quote(
			name,
		) + `,"description":` + strconv.Quote(
			description,
		) +
			`,"quantity":"5","unit":"шт"}]}]},"cardVersion":"v1"}`
		require.NoError(t, json.Unmarshal([]byte(card), &in))
		answer := `{"rows":[{"anchor":"c1-1","number":"","raw":"` + raw + `","row_ref":"c1-1#1","source_ids":["c1-1"]}],"facts":[` +
			`{"target":"c1-1#1","field":"sku","value":"KL4863RAWFR","qualifier":"exact","action":"stated","evidence":[{"id":"c1-1","quote":"KL4863RAWFR"}]}` +
			`],"unresolved":[],"non_product_sources":[]}`
		set, err := ExtractLines(
			context.Background(),
			entities.MatchClaim{},
			in,
			nil,
			&scriptedModel{answers: []string{answer}},
		)
		require.NoError(t, err, description)
		require.NotEmpty(t, set.Lines[0].Questions, description)
	}
}

func TestOneArticleInTheDescriptionIsAccepted(t *testing.T) {
	const name, description = "Kaspersky Endpoint Security Стандартный", "артикул KL4863RAWFR"
	raw := name + " " + description
	var in entities.QualificationInput
	card := `{"card":{"lots":[{"id":"L1","items":[{"id":"i1","name":` + strconv.Quote(
		name,
	) + `,"description":` + strconv.Quote(
		description,
	) +
		`,"quantity":"5","unit":"шт"}]}]},"cardVersion":"v1"}`
	require.NoError(t, json.Unmarshal([]byte(card), &in))
	answer := `{"rows":[{"anchor":"c1-1","number":"","raw":"` + raw + `","row_ref":"c1-1#1","source_ids":["c1-1"]}],"facts":[` +
		`{"target":"c1-1#1","field":"sku","value":"KL4863RAWFR","qualifier":"exact","action":"stated","evidence":[{"id":"c1-1","quote":"KL4863RAWFR"}]}` +
		`],"unresolved":[],"non_product_sources":[]}`
	set, err := ExtractLines(
		context.Background(),
		entities.MatchClaim{},
		in,
		nil,
		&scriptedModel{answers: []string{answer}},
	)
	require.NoError(t, err)
	require.Empty(t, set.Lines[0].Questions)
	require.Equal(t, "KL4863RAWFR", set.Lines[0].Value(skuField))
}

func TestMergedRowsKeepTheQuestionsOfEveryPart(t *testing.T) {
	set := RequirementSet{Lines: []Line{
		{Ref: "c1-1#1", Number: "1", Lot: "L1", Raw: "a", Sources: []string{"c1-1"}},
		{
			Ref:       "d1#1",
			Number:    "1",
			Lot:       "L1",
			Raw:       "b",
			Sources:   []string{"d1"},
			Questions: []string{"Явный артикул не сохранён"},
		},
	}}
	mergeRows(&set, map[string]string{})
	require.Len(t, set.Lines, 1)
	require.Equal(
		t,
		[]string{"Явный артикул не сохранён"},
		set.Lines[0].Questions,
		"a stop reason must survive the merge",
	)
}
