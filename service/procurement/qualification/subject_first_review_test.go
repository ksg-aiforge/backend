package qualification

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	proxyv1 "git.limits.run/ksg/ai_forge/backend/gen/proxy/v1"
)

func noVerdictFor(fragments []EvidenceFragment, quote string) entities.QualificationCheck {
	set := EvidenceSet{Complete: true, Fragments: fragments}
	return ApplyFindings(unknownSoftware("1"), set, noFinding("e1", quote, "1")).Conditions[softwareIndex]
}

func TestSubjectFirstNoRejectsGenericTitles(t *testing.T) {
	for _, title := range []string{
		"Оказание услуг", "Выполнение работ", "Поставка товара", "Поставка товаров", "Закупка",
		"Оказание услуг по выполнению работ", "Поставка продукции для нужд заказчика",
	} {
		t.Run(title, func(t *testing.T) {
			check := noVerdictFor([]EvidenceFragment{{ID: "e1", Source: cardTitleSource, Text: title}}, title)
			require.Equal(t, entities.QualificationUnknown, check.Verdict)
			require.Contains(t, check.Note, subjectFirstCohortNote)
		})
	}
	// A subject word beside the generic noun is enough.
	check := noVerdictFor([]EvidenceFragment{{ID: "e1", Source: cardTitleSource, Text: "Поставка бумаги офисной"}},
		"Поставка бумаги офисной")
	require.Equal(t, entities.QualificationNo, check.Verdict)
}

func TestSubjectFirstNoKeepsNonQuantityBrackets(t *testing.T) {
	const line = "Техническая поддержка информационной системы (ЕИС Закупки)"
	fragments := []EvidenceFragment{{ID: "e1", Source: cardTitleSource, Text: line}}
	for _, quote := range []string{line, "Техническая поддержка информационной системы"} {
		require.Equal(t, entities.QualificationUnknown, noVerdictFor(fragments, quote).Verdict, quote)
	}
	require.Contains(t, cleanSubjectQuote(line), "еисзакупки")
	for _, tail := range []string{"(60 шт)", "(2 ед.)", "(1 компл.)", "( 12,5 кг )", "(3 упак)", "(10 л)"} {
		require.Equal(t, "бумагаофисная", cleanSubjectQuote("Бумага офисная "+tail), tail)
		check := noVerdictFor([]EvidenceFragment{{ID: "e1", Source: "card.lots.items", LotID: "1",
			Text: "Бумага офисная " + tail}}, "Бумага офисная")
		require.Equal(t, entities.QualificationNo, check.Verdict, tail)
	}
}

func TestSubjectEvidenceAddsOnlyTheNameOfASingleLot(t *testing.T) {
	card := entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{Title: "Оказание услуг"},
		Lots:               []entities.ProcurementLot{{ID: "1", Subject: "Поставка программного обеспечения"}},
	}
	set := EvidenceSet{Fragments: []EvidenceFragment{{ID: "e1", Source: cardTitleSource, Text: "Оказание услуг"}}}
	extended := SubjectEvidence(set, card, "v1")
	require.Len(t, extended.Fragments, 2)
	require.Len(t, set.Fragments, 1, "the original set is not modified")
	require.Equal(t, EvidenceFragment{ID: "e2", Source: lotSubjectSource, Version: "v1", LotID: "1",
		Text: "Поставка программного обеспечения"}, extended.Fragments[1])
	text, _ := subjectText(extended, "1")
	require.Contains(t, text, "название лота: Поставка программного обеспечения")

	for name, mutate := range map[string]func(*entities.ProcurementCard){
		"same as title":  func(c *entities.ProcurementCard) { c.Lots[0].Subject = "оказание  услуг" },
		"location title": func(c *entities.ProcurementCard) { c.Lots[0].Subject = "Юг. Сочи" },
		"empty":          func(c *entities.ProcurementCard) { c.Lots[0].Subject = " " },
		"no lot id":      func(c *entities.ProcurementCard) { c.Lots[0].ID = "" },
		"several lots": func(c *entities.ProcurementCard) {
			c.Lots = append(c.Lots, entities.ProcurementLot{ID: "2", Subject: "Другой лот"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed := card
			changed.Lots = append([]entities.ProcurementLot(nil), card.Lots...)
			mutate(&changed)
			require.Len(t, SubjectEvidence(set, changed, "v1").Fragments, 1)
		})
	}
}

func TestSubjectFirstNoHeldForUnreadDocumentsOfTheLot(t *testing.T) {
	card := entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{Title: "Кровельные работы на здании"},
		Lots:               []entities.ProcurementLot{{ID: "1"}, {ID: "2"}},
	}
	build := func(docLot string, limited bool) EvidenceSet {
		doc := DocumentText{
			File: entities.QualificationDocument{
				File:   entities.ProcurementFile{ID: "d", Name: "tz.docx", LotID: docLot},
				Object: &entities.ProcurementObject{SHA256: "x"},
			},
			Text: "Кровля", Limited: limited,
		}
		return BuildEvidence(entities.QualificationInput{Card: card, CardVersion: "v1"}, []DocumentText{doc})
	}
	title := func(set EvidenceSet) string {
		for _, fragment := range set.Fragments {
			if fragment.Source == cardTitleSource {
				return fragment.ID
			}
		}
		return ""
	}
	for name, tc := range map[string]struct {
		docLot  string
		limited bool
		want    entities.QualificationVerdict
	}{
		"own document unread":    {"1", true, entities.QualificationUnknown},
		"common document unread": {"", true, entities.QualificationUnknown},
		"other lot unread":       {"2", true, entities.QualificationNo},
		"all read":               {"1", false, entities.QualificationNo},
	} {
		t.Run(name, func(t *testing.T) {
			set := build(tc.docLot, tc.limited)
			facts := ApplyFindings(unknownSoftware("1"), set, noFinding(title(set), "Кровельные работы на здании", "1"))
			check := facts.Conditions[softwareIndex]
			require.Equal(t, tc.want, check.Verdict)
			if tc.want == entities.QualificationUnknown {
				require.Equal(t, entities.QualificationIncompleteSource, check.ReasonCode)
				require.Contains(t, check.Note, subjectFirstCohortNote)
			}
		})
	}
}

func TestSubjectClassifierEstimatesCostFromTokens(t *testing.T) {
	reply := func(context.Context, *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error) {
		response := validChatResponse()
		response.Content = `{"software_subject":"unknown","mixed":false,"reason":"неясно","evidence":""}`
		response.Usage = &proxyv1.Usage{PromptTokens: 2000, CompletionTokens: 1000}
		return response, nil
	}
	request := ModelRequest{Evidence: subjectEvidence(), Criteria: []string{entities.QualificationSoftware}, LotID: "1"}
	priced, err := NewSubjectClassifier(testChatClient(t, reply), testKey, SubjectSettings{
		Model: testModel, Reasoning: "low", MaxTokens: 2800, PriceInputPer1M: 0.1, PriceOutputPer1M: 0.5,
	})
	require.NoError(t, err)
	_, usage, err := priced.Classify(t.Context(), request)
	require.NoError(t, err)
	require.NotNil(t, usage.CostEstimate)
	require.InDelta(t, 0.0007, *usage.CostEstimate, 1e-12)
	require.Nil(t, usage.Cost, "the provider cost stays unknown")
	info := priced.Info()
	require.Equal(t, SubjectInfo{Model: testModel, Reasoning: "low", MaxTokens: 2800, Version: info.Version}, info)
	require.Len(t, info.Version, 64)

	plain, err := NewSubjectClassifier(testChatClient(t, reply), testKey,
		SubjectSettings{Model: testModel, Reasoning: "low", MaxTokens: 2800})
	require.NoError(t, err)
	_, usage, err = plain.Classify(t.Context(), request)
	require.NoError(t, err)
	require.Nil(t, usage.CostEstimate)
	_, err = NewSubjectClassifier(testChatClient(t, reply), testKey,
		SubjectSettings{Model: testModel, Reasoning: "low", MaxTokens: 1, PriceInputPer1M: -1})
	require.Error(t, err)
}

func TestSubjectFirstInformationSystemIsCheckedInTheQuote(t *testing.T) {
	for line, want := range map[string]entities.QualificationVerdict{
		"Услуги по уборке информационного центра":           entities.QualificationNo,
		"Сопровождение ЕИС":                                 entities.QualificationUnknown,
		"Администрирование АИС закупок":                     entities.QualificationUnknown,
		"Поддержка ГИС и ИС заказчика":                      entities.QualificationUnknown,
		"Сопровождение информационной системы кадры":        entities.QualificationUnknown,
		"Уборка помещений, информационная служба":           entities.QualificationNo,
		"Сопровождение информационно-аналитической системы": entities.QualificationUnknown,
		"Эксплуатация информационно-справочные системы":     entities.QualificationUnknown,
		"Развитие информационной аналитической системы":     entities.QualificationUnknown,
	} {
		check := noVerdictFor([]EvidenceFragment{{ID: "e1", Source: cardTitleSource, Text: line}}, line)
		require.Equal(t, want, check.Verdict, line)
	}
}

func TestSubjectFirstGenericWordsInAllCases(t *testing.T) {
	for _, title := range []string{
		"Оказания услуг", "Выполнения работ", "Приобретения товаров", "Услугами и работами", "Работам и услугам",
		"Закупки товаров", "Поставке продукции",
	} {
		check := noVerdictFor([]EvidenceFragment{{ID: "e1", Source: cardTitleSource, Text: title}}, title)
		require.Equal(t, entities.QualificationUnknown, check.Verdict, title)
	}
	// "для нужд X" names no subject: organisation words are general (recall first, round 10).
	for _, title := range []string{"Поставка для нужд учреждения", "Закупка для предприятия", "Услуги организации"} {
		check := noVerdictFor([]EvidenceFragment{{ID: "e1", Source: cardTitleSource, Text: title}}, title)
		require.Equal(t, entities.QualificationUnknown, check.Verdict, title)
	}
	check := noVerdictFor(
		[]EvidenceFragment{{ID: "e1", Source: cardTitleSource, Text: "Поставка бумаги для нужд учреждения"}},
		"Поставка бумаги для нужд учреждения",
	)
	require.Equal(t, entities.QualificationNo, check.Verdict)
}

func TestSubjectQuoteTailDropsOnlyQuantityUnits(t *testing.T) {
	for _, tail := range []string{"(60 шт.)", "(2 т)", "(5 м2)", "(1 пог. м)", "(100 г)", "(3 экз.)", "(1 компл.)", "( 2 л )"} {
		require.Equal(t, "бумага", cleanSubjectQuote("Бумага "+tail), tail)
	}
	for tail, rest := range map[string]string{
		"(100 лицензий)": "100лицензий", "(12 месяцев)": "12месяцев", "(2 года)": "2года", "(3 тарифа)": "3тарифа",
		"(шт)": "шт", "(2 штуки)": "2штуки",
	} {
		require.Contains(t, cleanSubjectQuote("Подписка "+tail), rest, tail)
	}
}

func TestSubjectFirstHeldNoKeepsTheOriginalNote(t *testing.T) {
	card := entities.ProcurementCard{Lots: []entities.ProcurementLot{{ID: "1"}}}
	doc := DocumentText{
		File: entities.QualificationDocument{
			File:   entities.ProcurementFile{ID: "d", Name: "tz.docx", LotID: "1"},
			Object: &entities.ProcurementObject{SHA256: "x"},
		},
		Limited: true,
	}
	set := BuildEvidence(entities.QualificationInput{Card: card, CardVersion: "v"}, []DocumentText{doc})
	set.Fragments = append(
		set.Fragments,
		EvidenceFragment{ID: "e9", Source: cardTitleSource, Text: "Кровельные работы"},
	)
	facts := ApplyFindings(unknownSoftware("1"), set, noFinding("e9", "Кровельные работы", "1"))
	note := facts.Conditions[softwareIndex].Note
	require.Contains(t, note, subjectFirstNoNote)
	require.Contains(t, note, "недоступны или прочитаны не полностью")
	require.Contains(t, note, subjectFirstCohortNote)
}

func TestSubjectEvidenceSplitsALongLotName(t *testing.T) {
	card := entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{Title: "Оказание услуг"},
		Lots:               []entities.ProcurementLot{{ID: "1", Subject: strings.Repeat("слово ", 600)}},
	}
	extended := SubjectEvidence(EvidenceSet{}, card, "v1")
	require.Greater(t, len(extended.Fragments), 2)
	for _, fragment := range extended.Fragments {
		require.LessOrEqual(t, len(fragment.Text), fragmentMaxBytes)
		require.Equal(t, "1", fragment.LotID)
		require.Equal(t, lotSubjectSource, fragment.Source)
	}
}
