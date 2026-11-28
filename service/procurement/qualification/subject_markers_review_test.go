package qualification

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

// reviewCard builds a card with a neutral title and one lot whose positions carry the given
// (name, description) pairs; description keeps a card-level description property.
func reviewCard(title, description string, items ...[2]string) entities.ProcurementCard {
	card := entities.ProcurementCard{}
	card.Title = title
	card.Key.Source, card.Key.ExternalID = "t", title
	if description != "" {
		card.Properties = map[string]string{"description": description}
	}
	lot := entities.ProcurementLot{ID: "1"}
	for _, item := range items {
		lot.Items = append(lot.Items, entities.ProcurementItem{Name: item[0], Description: item[1]})
	}
	card.Lots = []entities.ProcurementLot{lot}
	return card
}

func reviewSet(card entities.ProcurementCard) EvidenceSet {
	return SubjectEvidence(BuildEvidence(entities.QualificationInput{Card: card, CardVersion: "v"}, nil), card, "v")
}

// Software that is named only in a description or in a later part of a position (the name is
// neutral) must still send the lot to the common path: a "no" on the neutral name is not final.
func TestSoftwareOnlyInDescriptionIsAMarker(t *testing.T) {
	cases := map[string]entities.ProcurementCard{
		"office suite": reviewCard(
			"Поставка товара",
			"",
			[2]string{"Офисный пакет", "Microsoft Office 2021 Professional Plus"},
		),
		"vmware": reviewCard(
			"Поставка оборудования",
			"",
			[2]string{"Комплект оборудования", "VMware vSphere Standard, 2 CPU"},
		),
		"veeam support": reviewCard(
			"Техническая поддержка оборудования",
			"",
			[2]string{"Поддержка", "Veeam Backup & Replication"},
		),
		"secret net": reviewCard(
			"Поставка средств защиты",
			"",
			[2]string{"Средство защиты", "Secret Net Studio 8.10, бессрочно"},
		),
		"microsoft 365": reviewCard(
			"Обеспечение деятельности",
			"",
			[2]string{"Продление", "Microsoft 365 E3, 50 пользователей"},
		),
		"trueconf": reviewCard(
			"Поставка оборудования",
			"",
			[2]string{"Комплект", "TrueConf Server, 25 пользователей"},
		),
		"eset": reviewCard(
			"Поставка товара",
			"",
			[2]string{"Продукт", "ESET NOD32 Antivirus Business Edition"},
		),
		"autocad": reviewCard("Поставка товара", "", [2]string{"Комплект", "AutoCAD LT 2025, подписка 1 год"}),
		"scada":   reviewCard("Поставка товара", "", [2]string{"Комплект", "SCADA Trace Mode 7, 512 точек"}),
		"ebs": reviewCard(
			"Поставка товара для библиотеки",
			"",
			[2]string{"Комплект", "доступ к ЭБС Юрайт на 1 год"},
		),
		"vps": reviewCard("Оказание услуг", "", [2]string{"Размещение", "VPS 4 vCPU, 8 GB RAM, Ubuntu"}),
		"virtual server": reviewCard(
			"Оказание услуг",
			"",
			[2]string{"Аренда", "аренда виртуального сервера в облаке"},
		),
		"ais and gis": reviewCard(
			"Оказание услуг по настройке",
			"",
			[2]string{"Настройка", "развёртывание АИС Контингент и ГИС ЖКХ"},
		),
		"fgis":             reviewCard("Поставка товара", "", [2]string{"Комплект", "подключение к ФГИС «Цена»"}),
		"mis":              reviewCard("Поставка товара", "", [2]string{"Комплект", "внедрение МИС в поликлинике"}),
		"card description": reviewCard("Закупка для отдела кадров", "description: Приобретение Microsoft Office 2021"),
		"nameless item": reviewCard(
			"Поставка товара по спецификации",
			"",
			[2]string{"", "Microsoft Office 2021 Professional Plus"},
		),
		"long position": reviewCard("Поставка оборудования", "", [2]string{
			"Моноблок",
			strings.Repeat(
				"Процессор Intel Core i5, ОЗУ 16 ГБ, накопитель 512 ГБ. ",
				40,
			) + "Предустановлено: Microsoft Windows 11 Pro",
		}),
	}
	for name, card := range cases {
		require.True(t, lotTextHasMarker(reviewSet(card), "1"), name)
	}
}

// Words that are common in descriptions of ordinary purchases stay quiet: "office" alone, makers,
// units and the Latin words outside the strong list.
func TestOrdinaryDescriptionsStayQuiet(t *testing.T) {
	for _, description := range []string{
		"Бумага Svetocopy, формат A4, office paper 80 г/м2", "Michelin X Multi D 315/70 R22.5", "картриджи HP 85A",
		"Светильник LED, IP65, 36 Вт", "Размер XL, цвет white, Made in China",
	} {
		set := reviewSet(reviewCard("Поставка товара", "", [2]string{"Товар", description}))
		require.False(t, lotTextHasMarker(set, "1"), description)
	}
}

// A tag is only a known HTML tag: an angle-bracketed product name in the text is not removed.
func TestOnlyKnownHTMLTagsAreStripped(t *testing.T) {
	require.True(t, subjectTextMarker(`Поставка <Microsoft Office 2021>`))
	require.True(t, subjectTextMarker(`Поставка <Kaspersky>`))
	require.False(t, subjectTextMarker(`<p style="x"><strong>Бумага</strong></p><br/><span>Ремонт</span><Table>`))
	require.False(t, subjectTextMarker(`цена <500 руб за пачку, &lt; 600`))
}

// Short Latin words of a position name that are software: formats, clouds, version control.
func TestShortSoftwareTokensInNames(t *testing.T) {
	for _, name := range []string{"WPS", "Сопровождение Git", "Хостинг AWS", "Аренда VDS", "Платформа IoT", "PDF редактор", "Модуль ML"} {
		require.True(t, subjectTextMarker(name), name)
	}
	for _, name := range []string{"Кабель 2 м, 50 мл", "Раствор 5 литров"} {
		require.False(t, subjectTextMarker(name), name)
	}
}
