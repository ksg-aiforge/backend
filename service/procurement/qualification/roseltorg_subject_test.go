package qualification

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func roseltorgLot(title, procedure string, items ...entities.ProcurementItem) entities.ProcurementCard {
	const number = "B2011261653551"
	return entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{
			Key:   entities.ProcurementKey{Source: "roseltorg", ExternalID: number + "/1"},
			Title: title, Number: number, Status: entities.ProcurementStatusOpen,
		},
		Lots: []entities.ProcurementLot{{ID: "1", Subject: title, Items: items}},
		Properties: map[string]string{
			"Информация о процедуре": "Номер процедуры " + number + " Наименование процедуры " +
				procedure + " Описание процедуры Условия. Торговая секция Росэлторг.Бизнес",
		},
	}
}

func TestRoseltorgLotUsesApplicableProcedureSubject(t *testing.T) {
	const fire = "Ремонт и восстановление существующих систем пожарной сигнализации"
	const repair = "Тендер на оказание услуг по ремонту и сервису Разливного оборудования в 2027 г."
	const licenses = "Поставка программного обеспечения для резервного копирования"
	work := entities.ProcurementItem{Name: "Ремонт и восстановление"}
	for _, tc := range []struct {
		title, procedure  string
		items             []entities.ProcurementItem
		want              entities.QualificationVerdict
		inheritsProcedure bool
	}{
		{"Юг. Севастополь", repair, nil, entities.QualificationNo, true},
		{"Москва-Центр. Белгород", repair, nil, entities.QualificationNo, true},
		{"СЗФО. Архангельск", repair, nil, entities.QualificationNo, true},
		{"Сибирь и ДВ. Омск", repair, nil, entities.QualificationNo, true},
		{"Урал-Положье. Казань", repair, nil, entities.QualificationNo, true},
		{"Звездный,4", fire, []entities.ProcurementItem{work}, entities.QualificationNo, true},
		{"Братьев Столетовых 1", fire, []entities.ProcurementItem{work}, entities.QualificationNo, true},
		{"б-р Дружбы 1, корп. 2", fire, nil, entities.QualificationNo, true},
		{"П Уюта, 1 корп 1", fire, []entities.ProcurementItem{work}, entities.QualificationNo, true},
		{"Юг. Сочи", licenses, []entities.ProcurementItem{
			{Name: "Юг. Сочи"},
		}, entities.QualificationYes, true},
		{"Лицензия Kaspersky Endpoint Security", fire, nil, entities.QualificationYes, false},
		{"Киберщит 1", fire, nil, entities.QualificationUnknown, false},
		{"Вывод сигналов на КПП № 1", fire, nil, entities.QualificationUnknown, false},
		{"Программирование и пусконаладка", fire, []entities.ProcurementItem{
			{Name: "Настройка программного обеспечения рабочего места КПП № 1."},
		}, entities.QualificationUnknown, false},
		{"Юг. Сочи", fire, []entities.ProcurementItem{
			work, {Name: "Настройка программного обеспечения рабочего места КПП № 1."},
		}, entities.QualificationUnknown, false},
	} {
		t.Run(tc.title, func(t *testing.T) {
			card := roseltorgLot(tc.title, tc.procedure, tc.items...)
			check := CheckCard(card, time.Time{}).Conditions[softwareIndex]
			require.Equal(t, tc.want, check.Verdict)
			if tc.inheritsProcedure {
				require.Len(t, check.Evidence, 1)
				require.Equal(t, "card.procedure_subject", check.Evidence[0].Source)
				require.Equal(t, tc.procedure, check.Evidence[0].Quote)
				require.Equal(t, "1", check.Evidence[0].LotID)
			}
		})
	}
}

func TestRoseltorgProcedureSubjectCitationIsLotScoped(t *testing.T) {
	const subject = "Измерение уровня производственного шума"
	card := roseltorgLot("Юг. Сочи", subject)
	evidence := BuildEvidence(entities.QualificationInput{Card: card, CardVersion: "card-v1"}, nil)
	facts := CheckCard(card, time.Time{})
	require.Equal(t, entities.QualificationUnknown, facts.Conditions[softwareIndex].Verdict)
	var dedicated, raw EvidenceFragment
	for _, fragment := range evidence.Fragments {
		switch fragment.Source {
		case "card.procedure_subject":
			dedicated = fragment
		case "card.Информация о процедуре":
			raw = fragment
		}
	}
	require.NotEmpty(t, dedicated.ID)
	require.NotEmpty(t, raw.ID)
	require.Equal(t, "card-v1", dedicated.Version)
	require.Equal(t, "1", dedicated.LotID)

	finding := ModelFinding{
		Code: entities.QualificationSoftware, Verdict: entities.QualificationNo, LotID: "1",
		Evidence: []ModelCitation{{ID: dedicated.ID, Quote: subject}},
	}
	require.Equal(
		t,
		entities.QualificationNo,
		ApplyFindings(facts, evidence, []ModelFinding{finding}).Conditions[softwareIndex].Verdict,
	)
	finding.Evidence[0].ID = raw.ID
	require.Equal(
		t,
		entities.QualificationUnknown,
		ApplyFindings(facts, evidence, []ModelFinding{finding}).Conditions[softwareIndex].Verdict,
	)
	finding.Evidence[0].ID = dedicated.ID
	finding.LotID, facts.LotID = "2", "2"
	require.Equal(
		t,
		entities.QualificationUnknown,
		ApplyFindings(facts, evidence, []ModelFinding{finding}).Conditions[softwareIndex].Verdict,
	)
}

func TestRoseltorgModelCannotRestoreProcedureNoWithUnreadLotDocument(t *testing.T) {
	const subject = "Ремонт систем пожарной сигнализации"
	card := roseltorgLot("Юг. Сочи", subject)
	doc := entities.QualificationDocument{File: entities.ProcurementFile{LotID: "1", ID: "spec"}}
	evidence := BuildEvidence(
		entities.QualificationInput{
			Card: card, CardVersion: "card-v1", Documents: []entities.QualificationDocument{doc},
		},
		[]DocumentText{{File: doc, Limited: true}},
	)
	var id string
	for _, fragment := range evidence.Fragments {
		if fragment.Source == "card.procedure_subject" {
			id = fragment.ID
		}
	}
	require.NotEmpty(t, id)
	facts := CheckCard(card, time.Time{})
	require.Equal(t, entities.QualificationNo, facts.Conditions[softwareIndex].Verdict)
	result := ApplyFindings(facts, evidence, []ModelFinding{{
		Code: entities.QualificationSoftware, Verdict: entities.QualificationNo, LotID: "1",
		Evidence: []ModelCitation{{ID: id, Quote: subject}},
	}})
	require.Equal(t, entities.QualificationUnknown, result.Conditions[softwareIndex].Verdict)
	require.Equal(t, entities.QualificationIncompleteSource, result.Conditions[softwareIndex].ReasonCode)
}
