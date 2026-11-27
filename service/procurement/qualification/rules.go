package qualification

import (
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/tektorg"
)

const (
	softwareIndex = iota
	nmcIndex
	submissionIndex
	smbIndex
)

var money = regexp.MustCompile(`^[0-9]+(?:[.,][0-9]{1,2})?$`)

const softwareProduct = `(?:kaspersky(?: endpoint security)?|касперский(?: endpoint security)?|dr[. ]?web|доктор веб|` +
	`(?:1с|1c)(?::(?:предприятие|бухгалтерия|итс))?|нормы времени|контур[. ]+экстерн|ptaf(?: ngfw)?|` +
	`astra linux|астра линукс|firewall checkpoint|pix robotics)`

var softwareProductSubject = regexp.MustCompile(
	`^(?:(?:(?:поставка|продление|закупка|приобретение) )?лицензи[яиюй] (?:на )?)?` +
		`[«"]?` + softwareProduct + `(?:[[:space:][:punct:]]|$)`,
)

var softwareProductMention = regexp.MustCompile(`(?:^[[:space:]]*|[[:space:][:punct:]])` +
	softwareProduct + `(?:[[:space:][:punct:]]|$)`)

var softwareRightsSubject = regexp.MustCompile(
	`^(?:услуга по )?предоставлени[ею] (?:неисключительных )?прав(?:а)? на ` +
		`(?:использование )?(?:по|программного обеспечения)(?:[[:space:][:punct:]]|$)`,
)

func CheckCard(card entities.ProcurementCard, at time.Time) entities.QualificationFacts {
	facts := entities.QualificationFacts{Status: card.Status, EvidenceComplete: !card.Partial}
	if card.SubmissionClosed(at) {
		facts.Status = entities.ProcurementStatusClosed
	}

	facts.Conditions[softwareIndex], facts.MixedSubject = subjectCheck(card)
	facts.Conditions[nmcIndex], facts.PriceAbsent = priceCheck(card)
	facts.Conditions[submissionIndex] = submissionCheck(card)
	facts.Conditions[smbIndex] = smbCheck(card)
	if len(card.Lots) == 1 {
		facts.LotID = card.Lots[0].ID
	}

	return facts
}

func subjectCheck(card entities.ProcurementCard) (entities.QualificationCheck, bool) {
	title, field := cardSubject(card)
	var software, other, uncertain, clues bool
	for _, lot := range card.Lots {
		for _, item := range lot.Items {
			if isDuplicateLocationItem(item, card.Title, field) {
				continue
			}
			clues = clues || hasSoftwareClues(item.Name) || hasSoftwareClues(item.Description)
			switch {
			case strings.HasPrefix(item.OKPD2, "58.29.") || softwareSubject(item.Name):
				software = true
			case outOfScopeCode(item.OKPD2) || nonSoftwareSubject(item.Name):
				other = true
			default:
				uncertain = true
			}
		}
	}
	if other && (software || clues || hasSoftwareClues(title)) {
		return check(entities.QualificationSoftware, entities.QualificationUnknown,
			"В составе закупки есть позиции ПО и другие товары. Состав требует проверки.", "", ""), true
	}
	switch {
	case software && uncertain:
		return check(entities.QualificationSoftware, entities.QualificationUnknown,
			"В составе заявки разные позиции. Возможность отдельной поставки ПО требует проверки.", "", ""), true
	case software:
		return check(entities.QualificationSoftware, entities.QualificationYes,
			"Позиции закупки содержат лицензии или программное обеспечение.", "card.lots.items", ""), false
	case other && !uncertain && !card.Partial:
		return check(entities.QualificationSoftware, entities.QualificationNo,
			"Позиции закупки относятся к товарам вне категории ПО.", "card.lots.items", ""), false
	case !software && !clues && nonSoftwareSubject(title):
		return subjectCheckFromTitle(card, entities.QualificationNo,
			"В названии указан предмет закупки вне категории ПО.", field, title), false
	case !other && !uncertain && softwareSubject(title):
		return subjectCheckFromTitle(card, entities.QualificationYes,
			"В названии прямо указана закупка ПО или права его использования.", field, title), false
	default:
		return check(entities.QualificationSoftware, entities.QualificationUnknown,
			"Предмет закупки ПО требует подтверждения по позициям или документам.", "", ""), false
	}
}

var genericLotTitle = regexp.MustCompile(`^(?:лот(?: [№#]?\s*[0-9]+)?|г[.] [^,]+|[^,]+ д[.]\s*[0-9].*)$`)

func placeholderSubject(title string) bool {
	title = normalized(title)
	return title == "" || genericLotTitle.MatchString(title)
}

func softwareSubject(value string) bool {
	text := strings.ReplaceAll(normalized(value), " (лицензий)", "")
	if subject, _ := labeledSubject(text); subject != "" {
		text = subject
	}
	return softwareProductSubject.MatchString(text) || softwareRightsSubject.MatchString(text) ||
		strings.HasPrefix(text, "поставка программного обеспечения") ||
		softwareSupportSubject.MatchString(text) ||
		strings.HasPrefix(text, "закупка лицензий") ||
		strings.Contains(text, "прав на использование программного обеспечения") ||
		strings.Contains(text, "право использования программного обеспечения") ||
		strings.Contains(text, "предоставление неисключительных прав на использование программы для эвм")
}

var softwareSupportSubject = regexp.MustCompile(
	`^(?:оказание услуг по )?(?:(?:техническ(?:ая|ой) )?поддержк[ае]|сопровождени[ею]|продление|подписка)` +
		` (?:программ(?:ы для эвм|ного обеспечения).*|[«"]?` + softwareProduct + `(?:[[:space:][:punct:]]|$))`,
)

var outsideSoftware = regexp.MustCompile(
	`(?:^|[\s\p{P}])(?:` +
		`уборк[ае] зерновых|комбайн|расходомер|суперкомпьютер|мини[ -]пк|ноутбук|планшет|коммутатор|` +
		`замена линолеума|ремонт[ау]? (?:кровел|здани|помещени|редуктор)|строительств[аоу] объект|огнетушител|` +
		`шпател|щеток для уборки|запчаст[ие]|уплотнител|лакокрасочн|снегоход|` +
		`манжета|подножка|автовышка|подшипник|рулетк|ленты [0-9]|` +
		`лекарственн|медицинских издели|изделий медицинского назначения|термометр|` +
		`перевозок грузов|доставк[аеи] автомобилей|силовых верхних приводов|` +
		`ремонт[ау]? (?:и сервис[ау]? )?разливного оборудования|` +
		`пенного пожаротушения|систем пожарной сигнализации|вакуумной очистки|защиты глаз|холодильного оборудования|` +
		`охране объектов недвижимости|утилизации выведенных из эксплуатации|светодиодного неона|` +
		`строительных материалов|проектно-сметной документации|проектной документации объекта|` +
		`оборудования индивидуального теплового пункта|хоккейных кортов|канцелярских товаров|` +
		`поставка инвентаря|офисной мебели|методическая литература|продажа аккумуляторн|cpa-сети)`,
)

func nonSoftwareSubject(value string) bool {
	text := normalized(value)
	return !hasSoftwareClues(text) && outsideSoftware.MatchString(text)
}

func hasSoftwareClues(value string) bool {
	text := normalized(value)
	return strings.Contains(text, "программн") || strings.Contains(text, "программы для эвм") ||
		strings.Contains(text, "системного по") || strings.Contains(text, "лицензи") ||
		softwareRightsSubject.MatchString(text) || softwareProductMention.MatchString(text)
}

const genericNameLabel = "наименование"

func labeledSubject(line string) (string, string) {
	label, subject, _ := strings.Cut(line, ":")
	label = strings.TrimSpace(label)
	switch label {
	case "предмет закупки", "наименование закупки", genericNameLabel:
		return strings.TrimSpace(subject), label
	default:
		return "", ""
	}
}

func outOfScopeCode(code string) bool {
	// Equipment can include a license in the specification.
	return slices.ContainsFunc([]string{"01.", "10.", "17.", "31."},
		func(prefix string) bool { return strings.HasPrefix(code, prefix) })
}

func priceCheck(card entities.ProcurementCard) (entities.QualificationCheck, bool) {
	value, field := property(card.Properties, "нмц", "начальная (максимальная) цена")
	initial, initialField := initialPrice(card)
	if initial != nil {
		if field != "" && contradictsListedPrice(*initial, value, card.Currency) {
			result := check(entities.QualificationNMC, entities.QualificationUnknown,
				"Опубликованные сведения о НМЦ расходятся.", initialField, *initial)
			result.Evidence = append(result.Evidence, entities.QualificationEvidence{Source: field, Quote: value})
			result.Conflict, result.ReasonCode = true, entities.QualificationConflictingEvidence
			return result, false
		}
		if verdict := CheckAmount(*initial, card.Currency); verdict != entities.QualificationUnknown {
			return check(entities.QualificationNMC, verdict, priceNote(verdict, *initial),
				initialField, *initial), false
		}
		return check(entities.QualificationNMC, entities.QualificationUnknown,
			"Значение или валюта НМЦ требуют подтверждения.", initialField, *initial), false
	}
	if field != "" {
		switch normalized(value) {
		case "без нмц", "не указана", "не указано", "не установлена":
			result := check(entities.QualificationNMC, entities.QualificationUnknown,
				unpublishedCardPriceNote, field, value)
			result.ReasonCode = entities.QualificationPriceAbsent
			return result, true
		default:
			verdict := CheckAmount(value, card.Currency)
			if verdict != entities.QualificationUnknown {
				return check(entities.QualificationNMC, verdict, priceNote(verdict, value), field, value), false
			}
		}
	}
	note := "НМЦ не подтверждена."
	if card.Price != nil {
		note = "В карточке есть общая цена, но её назначение как НМЦ не подтверждено."
	}
	return check(entities.QualificationNMC, entities.QualificationUnknown, note, "", ""), false
}

func initialPrice(card entities.ProcurementCard) (*string, string) {
	if card.InitialPrice == nil && card.Key.Source == tektorg.ID && len(card.Lots) == 1 {
		// The connector maps the XML startPrice to the lot price.
		return card.Lots[0].Price, "card.lots.price"
	}
	return card.InitialPrice, "card.initialPrice"
}

func contradictsListedPrice(listed, field, currency string) bool {
	if absentNMC("нмц " + normalized(field)) {
		return CheckAmount(listed, currency) != entities.QualificationUnknown
	}
	if CheckAmount(listed, currency) == entities.QualificationUnknown ||
		CheckAmount(field, currency) == entities.QualificationUnknown {

		return false
	}
	return !equalAmount(listed, field)
}

func CheckAmount(value, currency string) entities.QualificationVerdict {
	switch normalized(currency) {
	case "rub", "rur", "₽", "руб", "руб.", "российский рубль":
	default:
		return entities.QualificationUnknown
	}

	amount := strings.Join(strings.Fields(value), "")
	if !money.MatchString(amount) {
		return entities.QualificationUnknown
	}
	valueRat, ok := new(big.Rat).SetString(strings.ReplaceAll(amount, ",", "."))
	if !ok || valueRat.Sign() <= 0 {
		return entities.QualificationUnknown
	}
	if valueRat.Cmp(big.NewRat(1000000, 1)) > 0 {
		return entities.QualificationNo
	}
	return entities.QualificationYes
}

func priceNote(verdict entities.QualificationVerdict, value string) string {
	if verdict == entities.QualificationNo {
		return "НМЦ " + value + " ₽ превышает лимит 1 млн ₽."
	}
	return "Подтверждённая НМЦ " + value + " ₽ укладывается в лимит 1 млн ₽."
}

func competitiveProcedure(kind string) bool {
	return strings.HasPrefix(kind, "аукцион") || strings.HasPrefix(kind, "электронный аукцион") ||
		strings.HasPrefix(kind, "открытый аукцион") || strings.HasPrefix(kind, "закрытый аукцион") ||
		strings.HasPrefix(kind, "конкурс") || strings.HasPrefix(kind, "открытый конкурс") ||
		strings.HasPrefix(kind, "закрытый конкурс")
}

func submissionCheck(card entities.ProcurementCard) entities.QualificationCheck {
	value, field := property(card.Properties, "способ проведения", "способ закупки", "тип процедуры")
	if field == "" {
		value, field = card.Kind, "card.kind"
	}
	if competitiveProcedure(normalized(value)) {
		return check(entities.QualificationSubmission, entities.QualificationNo,
			"Площадка указала конкурсную процедуру.", field, value)
	}
	if value, field = property(card.Properties, "обеспечение заявки"); normalized(value) == "требуется" ||
		normalized(value) == "предусмотрено" {

		return check(entities.QualificationSubmission, entities.QualificationNo,
			"Для участия требуется обеспечение заявки.", field, value)
	}
	if value, field = property(card.Properties, "состав заявки", "порядок подачи"); field != "" {
		switch normalized(value) {
		case "только коммерческое предложение", "для участия достаточно коммерческого предложения":
			return check(entities.QualificationSubmission, entities.QualificationYes,
				"Площадка прямо указывает, что для участия достаточно КП.", field, value)
		}
	}
	return check(entities.QualificationSubmission, entities.QualificationUnknown,
		"Упрощённая подача КП требует подтверждения.", "", "")
}

func smbCheck(card entities.ProcurementCard) entities.QualificationCheck {
	summary, details := card.SmallBusinessesOnly, card.SmallFirms
	if summary != nil && details != nil && *summary != *details {
		result := check(entities.QualificationSMB, entities.QualificationUnknown,
			"Отметки об ограничении МСП в списке и карточке расходятся.", "", "")
		result.Conflict, result.ReasonCode = true, entities.QualificationConflictingEvidence
		result.Evidence = []entities.QualificationEvidence{
			{Source: "card.smallBusinessesOnly", Quote: strconv.FormatBool(*summary)},
			{Source: "card.smallFirms", Quote: strconv.FormatBool(*details)},
		}
		return result
	}
	field := "card.smallFirms"
	if details == nil {
		details, field = summary, "card.smallBusinessesOnly"
	}
	if details == nil {
		return check(entities.QualificationSMB, entities.QualificationUnknown,
			"Условия участия поставщиков вне МСП не подтверждены.", "", "")
	}
	if *details {
		return check(entities.QualificationSMB, entities.QualificationNo,
			"Площадка ограничила участие субъектами МСП.", field, "true")
	}
	return check(entities.QualificationSMB, entities.QualificationYes,
		"Площадка явно указала отсутствие ограничения по МСП.", field, "false")
}

func check(code string, verdict entities.QualificationVerdict, note, field, quote string) entities.QualificationCheck {
	result := entities.QualificationCheck{Code: code, Verdict: verdict, Note: note}
	if verdict == entities.QualificationUnknown {
		result.ReasonCode = entities.QualificationMissingEvidence
	}
	if field != "" {
		result.Evidence = []entities.QualificationEvidence{{Source: field, Quote: quote}}
	}
	return result
}

func property(properties map[string]string, labels ...string) (string, string) {
	for _, label := range labels {
		for name, value := range properties {
			if normalized(name) == label {
				return value, name
			}
		}
	}
	return "", ""
}

func normalized(text string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(text)), "ё", "е")
}

func SeparateLots(card entities.ProcurementCard) bool {
	value, _ := property(card.Properties, "порядок подачи предложений", "подача по лотам", "порядок подачи")
	switch normalized(value) {
	case "разрешена подача по отдельным лотам", "допускается подача по отдельным лотам", "по отдельным лотам":
		return true
	default:
		return false
	}
}

func ContractFormat(properties map[string]string) string {
	customerTemplate, supplierTemplate, byInvoice := false, false, false
	for key, value := range properties {
		text := normalized(key + " " + value)
		customerTemplate = customerTemplate || strings.Contains(text, "договор") &&
			(strings.Contains(text, "заказчик") || strings.Contains(text, "покупател"))
		supplierTemplate = supplierTemplate || strings.Contains(text, "договор") &&
			(strings.Contains(text, "поставщик") || strings.Contains(text, "наш шаблон"))
		byInvoice = byInvoice || strings.Contains(text, "по счет") ||
			(strings.Contains(text, "счет") && strings.Contains(text, "без договор"))
	}
	switch {
	case customerTemplate:
		return "customer_template"
	case supplierTemplate:
		return "supplier_template"
	case byInvoice:
		return "by_invoice"
	default:
		return "unknown"
	}
}

// AdmissionLotIDs returns the public qualification units produced for the current card.
func AdmissionLotIDs(card entities.ProcurementCard, separateLots bool) []string {
	if len(card.Lots) == 1 {
		return []string{card.Lots[0].ID}
	}
	if len(card.Lots) == 0 || !separateLots {
		return []string{""}
	}
	result := make([]string, 0, len(card.Lots))
	for _, lot := range card.Lots {
		result = append(result, lot.ID)
	}
	return result
}

func LotProperties(properties map[string]string) map[string]string {
	result := make(map[string]string, len(properties))
	for key, value := range properties {
		switch normalized(key) {
		case "нмц", "начальная (максимальная) цена":
			continue
		default:
			result[key] = value
		}
	}
	return result
}

// MatchingCeiling recovers the confirmed lot amount from the same evidence used for admission.
func MatchingCeiling(card entities.ProcurementCard, decision entities.QualificationAdmission) *string {
	var candidates []string
	confirmed := false
	for _, c := range decision.Conditions {
		if c.Code != entities.QualificationNMC || c.Verdict != entities.QualificationYes {
			continue
		}
		confirmed = true
		for _, proof := range c.Evidence {
			v := proof.Quote
			if fields := inlineNMC.FindStringSubmatch(normalized(v)); len(fields) > 1 {
				v = fields[1]
			}
			if CheckAmount(v, "RUB") == entities.QualificationYes {
				candidates = append(candidates, v)
			}
		}
	}
	if !confirmed {
		return nil
	}
	if len(candidates) == 0 {
		v, _ := initialPrice(card)
		if v == nil || CheckAmount(*v, "RUB") != entities.QualificationYes {
			return nil
		}
		candidates = append(candidates, *v)
	}
	for _, v := range candidates[1:] {
		if !equalAmount(candidates[0], v) {
			return nil
		}
	}
	value := strings.ReplaceAll(strings.Join(strings.Fields(candidates[0]), ""), ",", ".")
	return &value
}
