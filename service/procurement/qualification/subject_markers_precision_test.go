package qualification

import (
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

// Names of software that must stay signs of software in a name (real titles of the golden set and
// the offline slice, plus the vendors the owner named).
//
//nolint:gochecknoglobals // Fixed read-only test fixture.
var softwareMarkerNames = []string{
	"Право на использование (неисключительная лицензия) программы для ЭВМ Kaspersky security для почтовых серверов",
	"Поставка простой лицензии программного обеспечения Антивирус Kaspersky Standard (1год, 5 ПК)",
	"Microsoft Windows 11 Pro", "Microsoft Office 2021", "Adobe Acrobat Pro", "Oracle Database", "SAP ERP",
	"Astra Linux Special Edition", "Postgres Pro", "ViPNet Coordinator HW", "Saby Report", "Pixso Creator",
	"Deckhouse Kubernetes", "Лицензия SQL Server", "VPN-шлюз", "CRM система", "Продление СЗИ от НСД",
	"СКЗИ КриптоПро CSP", "1С:Предприятие 8", "Сопровождение СУБД",
}

// Names of lots that are not software and carried a sign only because of equipment makers, units,
// model codes or HTML (real titles and positions of the golden set and the held-out set).
//
//nolint:gochecknoglobals // Fixed read-only test fixture.
var plainMarkerNames = []string{
	"Поставка накопителя данных внутренний SSD", "Поставка FPV аппаратуры управления",
	"Модуль силовой S120 Siemens 6SL3120-1TE24-5AA3", "СТРОПА aB K50+K20 NL",
	"Поставка шинокомплекта для автомобиля Погрузчик TL-155 и ободной ленты",
	"Замена ходовой части вентилятора удаления пара FQ1251 N12S LG 315",
	"Кабель USB HDMI 2 м", "Светильник LED 36 Вт IP54", "Клапан DN50 PN16", "Принтер Kyocera",
	"Коммутатор Cisco 24 порта", "Ноутбук Lenovo 15,6 дюйма", "Системный блок Dell", "Монитор HP LCD 24 дюйма",
}

func TestSoftwareNamesStayMarkers(t *testing.T) {
	for _, name := range softwareMarkerNames {
		require.True(t, subjectTextMarker(name), name)
		set := EvidenceSet{Fragments: []EvidenceFragment{{Source: "card.lots.items", LotID: "1", Text: name}}}
		require.True(t, lotTextHasMarker(set, "1"), name)
	}
}

func TestEquipmentMakersUnitsAndCodesAreNotMarkers(t *testing.T) {
	for _, name := range plainMarkerNames {
		require.False(t, subjectTextMarker(name), name)
		set := EvidenceSet{Fragments: []EvidenceFragment{{Source: "card.lots.items", LotID: "1", Text: name}}}
		require.False(t, lotTextHasMarker(set, "1"), name)
	}
}

func TestHTMLIsNotReadAsLatinWords(t *testing.T) {
	for _, text := range []string{
		`<p><strong>Предмет закупки:&nbsp;</strong>Ролик натяжения<br></p>`,
		`<span style="color: rgb(0, 0, 0); background: var(--rte-red);">Ремонт</span>&nbsp;`,
		`<p style="text-align: justify;"><strong>Бумага</strong></p><!-- note --><br/>`,
	} {
		require.False(t, subjectTextMarker(text), text)
		set := EvidenceSet{Fragments: []EvidenceFragment{
			{Source: "card.lots.items", LotID: "1", Text: "Ролик натяжения\n" + text}}}
		require.False(t, lotTextHasMarker(set, "1"), text)
	}
	require.True(t, subjectTextMarker(`<b>Лицензия</b> Kaspersky&nbsp;`))
}

// A description is long free text: makers, models, e-mail, the trading platform and the file formats
// of the sale conditions are not signs of software there, while the strong signs still are.
func TestDescriptionKeepsOnlyStrongMarkers(t *testing.T) {
	for _, text := range []string{
		"Заявки подаются на ЭТП Bidzaar, вопросы на email", "Размер 50*70 см, формат PDF или Excel",
		"Производитель Great Wolf GW, IP54, DN50", "ИТ оборудование не требуется", "Доступ в интернет и мониторинг",
	} {
		set := EvidenceSet{Fragments: []EvidenceFragment{
			{Source: "card.lots.items", LotID: "1", Text: "Поставка бумаги\n" + text}}}
		require.False(t, lotTextHasMarker(set, "1"), text)
	}
	for _, text := range []string{
		"Лицензия на ПО", "Требуется СЗИ", "в составе программного обеспечения", "База данных СУБД",
		"неисключительные права", "1С:Предприятие 8", "сертификат ЭЦП",
	} {
		set := EvidenceSet{Fragments: []EvidenceFragment{
			{Source: "card.lots.items", LotID: "1", Text: "Поставка бумаги\n" + text}}}
		require.True(t, lotTextHasMarker(set, "1"), text)
	}
}

// The same word is a sign in a name and not in the description ("сайт", "портал": ordinary words of
// the sale conditions): a procedure subject, a lot name and
// the first line of a position are names, the card description is not.
func TestMarkerContextOfFragments(t *testing.T) {
	for _, source := range []string{"card.title", "card.lot.subject", "card.lots.items"} {
		set := EvidenceSet{Fragments: []EvidenceFragment{{Source: source, LotID: "1", Text: "Сервер Dell Poweredge"}}}
		require.True(t, lotTextHasMarker(set, "1"), source)
	}
	set := EvidenceSet{Fragments: []EvidenceFragment{
		{Source: "card.title", Text: "Поставка бумаги"},
		{Source: "card.description", Text: "description: Принтер для печати, Poweredge, ЭТП, сайт заказчика"},
	}}
	require.False(t, lotTextHasMarker(set, "1"))
}

// A laptop with a preinstalled system: the Latin name of a system in the description is a strong
// sign (it cannot be told from a license purchase), so the "no" on the neutral name is NOT final
// and the lot goes to the common path with its documents. A deliberate cost of the screen: it is
// cheaper to recheck such a laptop than to lose a license written only in a description.
func TestPreinstalledSystemInDescriptionSendsTheLotToTheCommonPath(t *testing.T) {
	set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: "card.lots.items", LotID: "1", Text: "Поставка ноутбуков\nс ОС Windows 11 Pro"}}}
	finding := noFinding("e1", "Поставка ноутбуков", "1")
	facts := ApplyFindings(unknownSoftware("1"), set, finding)
	require.Equal(t, entities.QualificationUnknown, facts.Conditions[softwareIndex].Verdict)
	require.Equal(t, quoteRejectedMarker, SubjectNoQuoteRejection(finding[0], set))
}
