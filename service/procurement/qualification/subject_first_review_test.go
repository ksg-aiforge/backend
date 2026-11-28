package qualification

import (
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func noVerdictFor(fragments []EvidenceFragment, id, quote string) entities.QualificationCheck {
	set := EvidenceSet{Complete: true, Fragments: fragments}
	return ApplyFindings(unknownSoftware("1"), set, noFinding(id, quote, "1")).Conditions[softwareIndex]
}

func TestSubjectFirstNoRejectsGenericTitles(t *testing.T) {
	for _, title := range []string{
		"Оказание услуг", "Выполнение работ", "Поставка товара", "Поставка товаров", "Закупка",
		"Оказание услуг по выполнению работ", "Поставка продукции для нужд заказчика",
	} {
		t.Run(title, func(t *testing.T) {
			check := noVerdictFor([]EvidenceFragment{{ID: "e1", Source: cardTitleSource, Text: title}}, "e1", title)
			require.Equal(t, entities.QualificationUnknown, check.Verdict)
			require.Contains(t, check.Note, subjectFirstCohortNote)
		})
	}
	// A subject word beside the generic noun is enough.
	check := noVerdictFor([]EvidenceFragment{{ID: "e1", Source: cardTitleSource, Text: "Поставка бумаги офисной"}},
		"e1", "Поставка бумаги офисной")
	require.Equal(t, entities.QualificationNo, check.Verdict)
}

func TestSubjectFirstNoKeepsNonQuantityBrackets(t *testing.T) {
	const line = "Техническая поддержка информационной системы (ЕИС Закупки)"
	fragments := []EvidenceFragment{{ID: "e1", Source: cardTitleSource, Text: line}}
	for _, quote := range []string{line, "Техническая поддержка информационной системы"} {
		require.Equal(t, entities.QualificationUnknown, noVerdictFor(fragments, "e1", quote).Verdict, quote)
	}
	require.Contains(t, cleanSubjectQuote(line), "еисзакупки")
	for _, tail := range []string{"(60 шт)", "(2 ед.)", "(1 компл.)", "( 12,5 кг )", "(3 упак)", "(10 л)"} {
		require.Equal(t, "бумагаофисная", cleanSubjectQuote("Бумага офисная "+tail), tail)
		check := noVerdictFor([]EvidenceFragment{{ID: "e1", Source: "card.lots.items", LotID: "1",
			Text: "Бумага офисная " + tail}}, "e1", "Бумага офисная")
		require.Equal(t, entities.QualificationNo, check.Verdict, tail)
	}
}
