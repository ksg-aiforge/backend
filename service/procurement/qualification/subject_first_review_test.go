package qualification

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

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
		"Оказание услуг согласно ТЗ", "Оказание услуг в соответствии с техническим заданием",
		"Выполнение работ по заявкам заказчика", "Оказание услуг с предоставлением доступа",
		"Оказание комплекса услуг", "Выполнение комплекса работ",
		"Проведение работ", "Организация работ", "Оказание полного комплекса услуг",
		"Осуществление закупки", "Выполнение необходимых работ", "Оказание комплексных услуг",
		"Комплексное оказание услуг", "Оказание прочей услуги", "Оказание сопутствующей услуги",
	} {
		t.Run(title, func(t *testing.T) {
			check := noVerdictFor([]EvidenceFragment{{ID: "e1", Source: cardTitleSource, Text: title}}, title)
			require.Equal(t, entities.QualificationUnknown, check.Verdict)
			require.Contains(t, check.Note, subjectFirstCohortNote)
		})
	}
	for _, title := range []string{
		"Поставка молока", "Оказание услуг по перевозке пассажиров согласно ТЗ", "Техническое обслуживание автомобилей",
		"Выполнение комплекса работ по ремонту зданий", "Организация перевозки пассажиров",
		"Оказание сопутствующей услуги по ремонту автомобиля",
	} {
		check := noVerdictFor([]EvidenceFragment{{ID: "e1", Source: cardTitleSource, Text: title}}, title)
		require.Equal(t, entities.QualificationNo, check.Verdict, title)
	}
}

func TestSubjectClassifierRequiresAWholeDisplayedLine(t *testing.T) {
	const quote = "Бумага офисная мелованная"
	const label = "название: "
	for name, tc := range map[string]struct {
		text string
		want entities.QualificationVerdict
	}{
		"last whole line": {strings.Repeat("я", subjectTextRunes-len([]rune(label+quote))-len([]rune(label))-1) +
			"\n" + quote + "\nПосле границы", entities.QualificationNo},
		"cut line": {strings.Repeat("я", subjectTextRunes-len([]rune(label+quote))-len([]rune(label))-1) +
			"\n" + quote + " без исключений", entities.QualificationUnknown},
		"hidden line": {strings.Repeat("я", subjectTextRunes) + "\n" + quote, entities.QualificationUnknown},
		"repeated quote is visible": {
			quote + "\n" + strings.Repeat("я", subjectTextRunes) + "\n" + quote, entities.QualificationNo,
		},
		"marker beyond request limit": {
			quote + "\n" + strings.Repeat("я", subjectTextRunes) + "\nЛицензия Windows", entities.QualificationUnknown,
		},
	} {
		t.Run(name, func(t *testing.T) {
			set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
				{ID: "e1", Source: cardTitleSource, Text: tc.text},
			}}
			classifier := newTestSubjectClassifier(t, subjectReply(
				`{"software_subject":"no","mixed":false,"reason":"бумага","evidence":"`+quote+`"}`))
			findings, _, err := classifier.Classify(t.Context(), ModelRequest{
				Evidence: set, Criteria: []string{entities.QualificationSoftware}, LotID: "1",
			})
			require.NoError(t, err)
			got := ApplyFindings(unknownSoftware("1"), set, findings)
			require.Equal(t, tc.want, got.Conditions[softwareIndex].Verdict)
		})
	}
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
		Provider:         ProviderOpenRouter,
		Model:            testModel,
		Reasoning:        "low",
		MaxTokens:        2800,
		PriceInputPer1M:  0.1,
		PriceOutputPer1M: 0.5,
	})
	require.NoError(t, err)
	_, usage, err := priced.Classify(t.Context(), request)
	require.NoError(t, err)
	require.NotNil(t, usage.CostEstimate)
	require.InDelta(t, 0.0007, *usage.CostEstimate, 1e-12)
	require.Nil(t, usage.Cost, "the provider cost stays unknown")
	info := priced.Info()
	require.Equal(
		t,
		SubjectInfo{
			Model:       testModel,
			Reasoning:   "low",
			MaxTokens:   2800,
			Version:     info.Version,
			CallTimeout: neuralCallTimeout,
		},
		info,
	)
	require.Len(t, info.Version, 64)

	plain, err := NewSubjectClassifier(testChatClient(t, reply), testKey,
		SubjectSettings{Provider: ProviderOpenRouter, Model: testModel, Reasoning: "low", MaxTokens: 2800})
	require.NoError(t, err)
	_, usage, err = plain.Classify(t.Context(), request)
	require.NoError(t, err)
	require.Nil(t, usage.CostEstimate)
	_, err = NewSubjectClassifier(
		testChatClient(t, reply),
		testKey,
		SubjectSettings{
			Provider:        ProviderOpenRouter,
			Model:           testModel,
			Reasoning:       "low",
			MaxTokens:       1,
			PriceInputPer1M: -1,
		},
	)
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

func TestSubjectFirstNoNeedsASubjectWordThatIsNotSoftwareLike(t *testing.T) {
	for _, title := range []string{
		"Оказание услуг по сопровождению", "Оказание информационных услуг", "Услуги по технической поддержке",
		"Предоставление доступа", "Подписка", "Продление", "Сертификат", "Сервис", "Услуги по обновлению",
		"Лицензии и сопровождение", "Консультационные услуги по настройке",
	} {
		check := noVerdictFor([]EvidenceFragment{{ID: "e1", Source: cardTitleSource, Text: title}}, title)
		require.Equal(t, entities.QualificationUnknown, check.Verdict, title)
		require.Contains(t, check.Note, subjectFirstCohortNote, title)
	}
	for _, title := range []string{
		"Поставка бумаги офисной", "Услуги по уборке помещений", "Ремонт кровли здания", "Поставка продуктов питания",
		"Техническая поддержка автомобилей", "Сопровождение грузов",
	} {
		check := noVerdictFor([]EvidenceFragment{{ID: "e1", Source: cardTitleSource, Text: title}}, title)
		require.Equal(t, entities.QualificationNo, check.Verdict, title)
	}
}

func TestSubjectFirstItemWithoutNameOrContinuationIsNotAPositionName(t *testing.T) {
	card := entities.QualificationInput{CardVersion: "v", Card: entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{Title: "Оказание услуг"},
		Lots: []entities.ProcurementLot{{ID: "1", Items: []entities.ProcurementItem{
			{Name: "", Description: "Кровельные работы на здании администрации"},
			{Name: "Бумага офисная", Description: strings.Repeat("плотная белая бумага для печати ", 120)},
		}}},
	}}
	set := BuildEvidence(card, nil)
	text, _ := subjectText(set, "1")
	require.NotContains(t, text, "позиция: Кровельные")
	require.Contains(t, text, "описание: Кровельные работы на здании администрации")
	for _, fragment := range set.Fragments {
		check := ApplyFindings(
			unknownSoftware("1"),
			set,
			noFinding(fragment.ID, "Кровельные работы на здании администрации", "1"),
		)
		require.Equal(t, entities.QualificationUnknown, check.Conditions[softwareIndex].Verdict)
		check = ApplyFindings(unknownSoftware("1"), set, noFinding(fragment.ID, "плотная белая бумага для печати", "1"))
		require.Equal(t, entities.QualificationUnknown, check.Conditions[softwareIndex].Verdict)
	}
	require.Equal(t, entities.QualificationNo, ApplyFindings(unknownSoftware("1"), set,
		noFinding("e2", "Бумага офисная", "1")).Conditions[softwareIndex].Verdict)
	// The old path sees the same JSON as before: the marker is not serialised.
	for _, fragment := range set.Fragments {
		require.NotContains(t, strings.ToLower(mustJSON(t, fragment)), "descriptiononly")
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return string(data)
}

func TestNewSubjectClassifierAllowsOnlyOpenSourceModelsThroughOpenRouter(t *testing.T) {
	client := testChatClient(t, subjectReply("{}"))
	for name, settings := range map[string]SubjectSettings{
		"other provider": {Provider: "anthropic", Model: testModel},
		"closed model":   {Provider: ProviderOpenRouter, Model: "anthropic/claude-opus"},
		"empty provider": {Model: testModel},
	} {
		settings.Reasoning, settings.MaxTokens = "low", 2800
		_, err := NewSubjectClassifier(client, testKey, settings)
		require.Error(t, err, name)
	}
	classifier, err := NewSubjectClassifier(client, testKey, SubjectSettings{
		Provider:    ProviderOpenRouter,
		Model:       "openai/gpt-oss-120b",
		Reasoning:   "low",
		MaxTokens:   2800,
		CallTimeout: 120 * time.Second,
	})
	require.NoError(t, err)
	require.Equal(t, 120*time.Second, classifier.Info().CallTimeout)
	plain, err := NewSubjectClassifier(client, testKey, SubjectSettings{
		Provider: ProviderOpenRouter, Model: testModel, Reasoning: "low", MaxTokens: 2800,
	})
	require.NoError(t, err)
	require.Equal(t, neuralCallTimeout, plain.Info().CallTimeout)
}

// Software that the first round of markers left open: a description line that names a directory
// service, a mail server, a PACS, a Russian office suite, and a position name with a Latin "R7"
// or "HR" beside "система".
func TestSubjectMarkersCloseTheRemainingSoftwareNames(t *testing.T) {
	for _, line := range []string{
		"Поддержка Active Directory", "Microsoft Exchange Server 2019", "Exchange Online", "MS Exchange",
		"Python 3.11", "Сервер DICOM", "Система PACS", "Токен JaCarta", "ПО Macroscop ML", "Среда Scratch",
		"Видеосвязь Jitsi", "Платформа Bitrix24", "R7 Офис", "R7-Офис Профессиональный",
		"Континент 4", "Шлюз безопасности Континент", "АПК Континент", "Континент версия 4", "HR система",
	} {
		for _, context := range []markerContext{markerInName, markerInDescription} {
			if context == markerInDescription && strings.Contains(line, "HR система") {
				continue // a name-only sign
			}
			require.True(t, subjectTextMarkerIn(line, context), "%s (context %d)", line, context)
		}
	}
	// Equipment and everyday words stay plain.
	for _, line := range []string{
		"Web-камера", "Видеокарта Radeon R7 240", "Обмен опытом exchange students",
		"Active carbon filter", "Научный Directory of books", "Hr отдел кадров",
	} {
		require.False(t, subjectTextMarkerIn(line, markerInDescription), line)
	}
	require.False(t, subjectTextMarkerIn("Web-камера", markerInName))
}

func TestSubjectMarkerRoundTwoKeepsEverydayNames(t *testing.T) {
	for _, name := range everydaySubjectNames {
		require.False(t, subjectTextMarkerIn(name, markerInName), name)
	}
}
