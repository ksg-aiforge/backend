package matching

import (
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
