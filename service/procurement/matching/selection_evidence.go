package matching

import (
	"math"
	"regexp"
	"slices"
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

type conditionDimension int

const (
	acquisition conditionDimension = iota
	deliverable
	carrier
	duration
	dimensionCount
)

type conditions [dimensionCount][]int64

func (c *conditions) add(d conditionDimension, value int64) {
	if value > 0 && !slices.Contains(c[d], value) {
		c[d] = append(c[d], value)
	}
}

var durationPhrase = regexp.MustCompile(
	`[0-9]+(?:[ \x{00a0}\x{202f}][0-9]{3})*(?:[.,]0+)?\s*` +
		`(год(?:а|ов)?|лет|мес(?:яц(?:а|ев)?)?|д(?:ень|ня|ней)|недел\p{L}*|years?|months?|days?|weeks?)`,
)
var perpetualPhrase = regexp.MustCompile(`бессроч\p{L}*|\bperpetual\b`)
var negatedKindPrefix = regexp.MustCompile(`(?:^|[\s(:])(?:не|без|not|without)\s+(?:(?:является|требуется|is)\s+)?$`)

var (
	acquisitionPhrases = regexp.MustCompile(
		`(нов(?:ая|ой|ую|ые|ых) лиценз|базов(?:ая|ой|ую|ые|ых) лиценз|первичн\S* лиценз|base license|new licen)` +
			`|(продлен|renewal)|(расширен|upgrade)`,
	)
	deliverablePhrases = regexp.MustCompile(
		`(прав[оа] (?:на )?(?:использован|пользован)|right to use|license right)` +
			`|(дистрибутив|distribution kit)|(подписк|subscription)` +
			`|(технич\S* поддержк|техподдержк|technical support)|(услуга|услуг[уи]|service only)`,
	)
	carrierPhrases = regexp.MustCompile(
		`(носител|\bdvd\b|\bcd-rom\b|physical media)` +
			`|(электронн\S* (?:постав|форм|ключ)|digital delivery|download only)`,
	)
)

func readConditions(text string) conditions {
	return conditionsWithPolarity(text, false)
}

func conditionsWithPolarity(text string, negative bool) conditions {
	var out conditions
	text = strings.ReplaceAll(strings.ToLower(text), "ё", "е")
	out.readKinds(acquisition, acquisitionPhrases, text, negative)
	out.readKinds(deliverable, deliverablePhrases, text, negative)
	out.readKinds(carrier, carrierPhrases, text, negative)
	for _, match := range durationPhrase.FindAllStringSubmatchIndex(text, -1) {
		if negatedKindPrefix.MatchString(text[:match[0]]) == negative {
			out.add(duration, durationValue(text[match[0]:match[1]], text[match[2]:match[3]]))
		}
	}
	for _, match := range perpetualPhrase.FindAllStringIndex(text, -1) {
		if negatedKindPrefix.MatchString(text[:match[0]]) == negative {
			out.add(duration, math.MaxInt64)
		}
	}
	return out
}

// Day-based terms cannot be converted to calendar months without a start date.
const dayDuration = int64(1) << 62

func durationValue(phrase, unit string) int64 {
	n := oneInt(phrase)
	if n <= 0 || n > math.MaxInt32 {
		return 0
	}
	switch {
	case strings.HasPrefix(unit, "недел") || strings.HasPrefix(unit, "week"):
		return dayDuration + 7*n
	case strings.HasPrefix(unit, "д") || strings.HasPrefix(unit, "day"):
		return dayDuration + n
	default:
		return months(phrase)
	}
}

func (c *conditions) readKinds(d conditionDimension, pattern *regexp.Regexp, text string, negative bool) {
	// Each capturing group is one kind in the given dimension.
	for _, match := range pattern.FindAllStringSubmatchIndex(text, -1) {
		if negatedKindPrefix.MatchString(text[:match[0]]) != negative {
			continue
		}
		for i := 2; i < len(match); i += 2 {
			if match[i] >= 0 {
				c.add(d, int64(i/2))
			}
		}
	}
}

func splitConditionsAssigned(source, row string) bool {
	return splitConditionValuesAssigned(readConditions(source), readConditions(row)) &&
		splitConditionValuesAssigned(conditionsWithPolarity(source, true), conditionsWithPolarity(row, true))
}

func splitConditionValuesAssigned(all, own conditions) bool {
	for dimension, values := range all {
		if len(values) != 0 && (len(own[dimension]) != 1 || !slices.Contains(values, own[dimension][0])) {
			return false
		}
	}
	return true
}

func expectedConditions(line Line) conditions {
	want := readConditions(line.requestText())
	for _, fact := range line.Facts {
		if fact.Field != licenseTypeField && fact.Field != termField {
			continue
		}
		parsed := readConditions(fact.Value)
		for dimension, values := range parsed {
			if len(values) != 0 && (fact.Action == amendedFact || len(want[dimension]) == 0) {
				want[dimension] = values
			}
		}
	}
	return want
}

func rawTermQualifier(line Line) string {
	for _, f := range line.Facts {
		if f.Field == termField {
			return f.Qualifier
		}
	}
	return exactValue
}

func conditionVerdict(want, got conditions, qualifier, verdict string) bool {
	for dimension, expected := range want {
		if len(expected) == 0 {
			continue
		}
		actual := got[dimension]
		unambiguous := len(expected) == 1 && len(actual) == 1
		if dimension == int(duration) && unambiguous {
			unambiguous = comparableDuration(actual[0], expected[0])
		}
		agrees := unambiguous && conditionAgrees(dimension, actual[0], expected[0], qualifier)
		if verdict == yesVerdict && !agrees {
			return false
		}
		if verdict == noVerdict && unambiguous && !agrees {
			return true
		}
	}
	return verdict == yesVerdict
}

func comparableDuration(actual, expected int64) bool {
	return actual == math.MaxInt64 || expected == math.MaxInt64 || (actual >= dayDuration) == (expected >= dayDuration)
}

func conditionAgrees(dimension int, actual, expected int64, qualifier string) bool {
	if dimension == int(duration) {
		return within(actual, expected, qualifier)
	}
	return actual == expected
}

var ambiguousCatalogWording = regexp.MustCompile(`(?i)(?:^|[\s(:])(?:не|без|not|without)\s|\s(?:или|or)\s`)

var catalogueReference = regexp.MustCompile(
	`(?i)(совместим|compatib|требуется|\brequires?\b|возможност|возможно|можно |опциональ|доступн|\bavailable\b)`,
)
var shipmentContext = regexp.MustCompile(`(?i)(срок поставк|срок доставк|delivery (?:term|period)|shipping)`)
var supportContext = regexp.MustCompile(`(?i)(поддержк|support)`)
var warrantyContext = regexp.MustCompile(`(?i)(гаранти|warranty)`)
var updateContext = regexp.MustCompile(`(?i)(обновлен|обновлён|updates?|maintenance)`)

var durationLabel = regexp.MustCompile(
	`(?i)^\s*(?:срок|период|длительность|(?:license |subscription )?term|duration)(?:\s|$)`,
)
var licensePeriodLabel = regexp.MustCompile(
	`(?i)^\s*(?:(?:срок|период|длительность)(?:\s+(?:действия|лицензии|подписки|права))*` +
		`|(?:license |subscription )?term|duration)\s*$`,
)
var licensePeriodStatement = regexp.MustCompile(`(?i)(лицензи|подписк|licen[cs]|subscription|продлен|renewal)`)

func catalogConditions(quotes []Evidence, fields map[string]string, want conditions) conditions {
	var got conditions
	var listed conditions
	for _, text := range fields {
		for dimension, values := range catalogFieldConditions(text, want) {
			for _, value := range values {
				listed.add(conditionDimension(dimension), value)
			}
		}
	}
	for _, evidence := range quotes {
		text := fields[evidence.ID]
		quoted := readConditions(evidence.Quote)
		full := catalogFieldConditions(text, want)
		if _, value, labelled := strings.Cut(text, ":"); labelled &&
			(strings.EqualFold(compact(evidence.Quote), compact(value)) ||
				strings.EqualFold(compact(evidence.Quote), compact(text))) {

			quoted = full
		}
		for dimension, values := range full {
			if len(listed[dimension]) == 1 && len(values) == 1 && slices.Contains(quoted[dimension], values[0]) {
				got.add(conditionDimension(dimension), values[0])
			}
		}
	}
	return got
}

func catalogFieldConditions(text string, want conditions) conditions {
	if ambiguousCatalogWording.MatchString(text) || catalogueReference.MatchString(text) {
		return conditions{}
	}
	values := readConditions(text)
	applyCatalogEnum(&values, text)
	if !durationDescribesOffer(text, want) {
		values[duration] = nil
	}
	return values
}

func applyCatalogEnum(values *conditions, text string) {
	label, value, ok := strings.Cut(strings.ToLower(text), ":")
	if !ok {
		return
	}
	value = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(value), "."))
	switch strings.TrimSpace(label) {
	case "тип лицензии", "вид лицензии", "license type":
		switch value {
		case "базовая", "новая", "первичная", "base", "new":
			values.add(acquisition, 1)
		}
	case "способ доставки", "форма поставки", "delivery method":
		switch value {
		case "электронный", "электронная", "электронная поставка", "electronic", "digital":
			values.add(carrier, 2)
		case "физический", "физическая", "на носителе", "physical":
			values.add(carrier, 1)
		}
	}
}

func durationDescribesOffer(text string, want conditions) bool {
	const technicalSupport = 4 // Capturing group for support in deliverablePhrases.
	if warrantyContext.MatchString(text) || shipmentContext.MatchString(text) || updateContext.MatchString(text) {
		return false
	}
	if supportContext.MatchString(text) {
		return len(want[acquisition]) == 0 && slices.Equal(want[deliverable], []int64{technicalSupport})
	}
	if label, _, hasLabel := strings.Cut(text, ":"); hasLabel && durationLabel.MatchString(label) {
		return licensePeriodLabel.MatchString(label)
	}
	return licensePeriodStatement.MatchString(text)
}

var alternativeCondition = regexp.MustCompile(`(?i)\s(?:или|or)\s`)

func hasAmbiguousLicenseRequest(text string) bool {
	positive := readConditions(text)
	for dimension, excluded := range conditionsWithPolarity(text, true) {
		if len(excluded) > 0 && (len(positive[dimension]) != 1 || slices.Contains(excluded, positive[dimension][0])) {
			return true
		}
	}
	return alternativeCondition.MatchString(text) && slices.ContainsFunc(positive[:], func(values []int64) bool {
		return len(values) != 0
	})
}

var explicitOrder = regexp.MustCompile(
	`(?i)(?:^|[\s|,:(])([0-9]+(?:[ \x{00a0}\x{202f}][0-9]{3})*(?:[.,]0+)?)\s*(шт\.?|штук\S*|лицензи[йия]|pcs\b|licenses?\b|упаков(?:ка|ки|ок|ку))(?:$|[\s|,;.)])`,
)

var explicitCapacity = regexp.MustCompile(
	`(?i)(?:^|[\s|,:(])([0-9]+(?:[ \x{00a0}\x{202f}][0-9]{3})*(?:[.,]0+)?` +
		`(?:\s*(?:[-–—]|до)\s*[0-9]+(?:[ \x{00a0}\x{202f}][0-9]{3})*)?)\s*` +
		`((?:устройств|уз[ле]|пользоват|сервер|devices?|nodes?|users?|servers?)\p{L}*)`,
)

var catalogPackWording = regexp.MustCompile(`(?i)(упаковк|фасовк|pack (?:of|size)|per pack)`)

func rawOrderSupported(line Line, option Option) bool {
	text := line.requestText()
	order := explicitOrder.FindAllStringSubmatch(text, -1)
	capacity := explicitCapacity.FindAllStringSubmatch(text, -1)
	if len(order) == 0 && len(capacity) == 0 {
		return true
	}
	quote, ok := quoteOption(line, option.Items)
	if !ok {
		return false
	}
	for _, part := range order {
		if !orderedQuantitySupported(line, option, quote.Components[0].Quantity, part[1], part[2]) {
			return false
		}
	}
	return quoteCapacitySupports(line, quote.Coverage, capacity)
}

func orderedQuantitySupported(line Line, option Option, priced int64, quantity, unit string) bool {
	n := oneInt(line.Value(orderQuantityField))
	if n == 0 || n != priced || slices.ContainsFunc(option.Items, func(p entities.CatalogProduct) bool {
		return slices.ContainsFunc(catalogCard(p).Fields, func(f Field) bool {
			return catalogPackWording.MatchString(f.Text)
		})
	}) {

		return false
	}
	if strings.HasPrefix(strings.ToLower(unit), "упаков") && !hasAmendedField(line, orderUnitField) {
		return false
	}
	return hasAmendedField(line, orderQuantityField) || n == oneInt(quantity)
}

func quoteCapacitySupports(line Line, priced int64, requirements [][]string) bool {
	if len(requirements) == 0 {
		return true
	}
	demand, ok := demandFor(line)
	if !ok || demand.minimum <= 0 || priced <= 0 {
		return false
	}
	for _, part := range requirements {
		if metric(part[2]) != demand.metric || !capacityFits(line, demand, priced, part[1]) {
			return false
		}
	}
	return true
}

func capacityFits(line Line, demand licenseDemand, priced int64, requested string) bool {
	if hasAmendedField(line, coverageField) ||
		(hasAmendedField(line, orderQuantityField) && normalUnit(line.Value(orderUnitField)) == demand.metric &&
			line.Value(coverageField) == "") {

		return true
	}
	if lo, hi, ranged := intRange(requested); ranged {
		return priced >= lo && priced <= hi
	}
	n := oneInt(requested)
	return n > 0 && (demand.minimum == n || demand.maximum == n)
}

func hasAmendedField(line Line, field string) bool {
	return slices.ContainsFunc(line.Facts, func(f Fact) bool {
		return f.Field == field && f.Action == amendedFact
	})
}

func typedEvidenceSupports(
	check Check, fact Fact, line Line, option Option, quotes []Evidence, fields map[string]string,
) bool {

	if len(quotes) == 0 {
		return false
	}
	if check.ID == rawConsistency {
		expected := expectedConditions(line)
		return !hasAmbiguousLicenseRequest(line.requestText()) &&
			(check.Verdict != yesVerdict || rawOrderSupported(line, option)) && conditionVerdict(
			expected, catalogConditions(quotes, fields, expected), rawTermQualifier(line), check.Verdict,
		)
	}
	switch fact.Field {
	case termField, licenseTypeField:
		return licenseEvidenceSupports(check.Verdict, fact, line, quotes, fields)
	case coverageField, "metric":
		if fact.Field == coverageField && metric(fact.Value) == "" {
			return check.Verdict == yesVerdict && unitlessTierEvidence(line, option, fact, quotes, fields)
		}
		return capacityEvidenceSupports(check.Verdict, fact, quotes, fields)
	case skuField:
		return skuEvidenceSupports(check.Verdict, fact.Value, option, quotes, fields)
	case productField:
		return check.Verdict == yesVerdict && productEvidenceSupports(fact.Value, line, option, quotes, fields)
	case otherField:
		return check.Verdict == yesVerdict && slices.ContainsFunc(quotes, func(e Evidence) bool {
			field := fields[e.ID]
			return !ambiguousCatalogWording.MatchString(field) && !negativeCatalogStatement.MatchString(field) &&
				!catalogueReference.MatchString(field) &&
				evidenceContains(e.Quote, fact.Value)
		})
	case bundleField:
		return check.Verdict == yesVerdict && bundleEvidenceSupports(check.ID, line, option, quotes, fields)
	default:
		return false
	}
}

func licenseEvidenceSupports(verdict string, fact Fact, line Line, quotes []Evidence, fields map[string]string) bool {
	if hasAmbiguousLicenseRequest(fact.Value) {
		return false
	}
	want := readConditions(fact.Value)
	if fact.Field == termField {
		if len(want[duration]) == 0 {
			return false
		}
	} else if len(want[acquisition])+len(want[deliverable])+len(want[carrier]) == 0 {
		return false
	}
	got := catalogConditions(quotes, fields, expectedConditions(line))
	return conditionVerdict(want, got, fact.Qualifier, verdict)
}

var evidenceWord = regexp.MustCompile(`[\p{L}\p{N}]+`)

var negativeCatalogStatement = regexp.MustCompile(
	`(?i)(?:^|[\s:])(?:нет|отсутствует|недоступн\p{L}*|no)(?:$|[\s[:punct:]])`,
)

func evidenceContains(text, want string) bool {
	normalized := func(value string) string {
		value = strings.ReplaceAll(strings.ToLower(value), "ё", "е")
		return strings.Join(evidenceWord.FindAllString(value, -1), " ")
	}
	value := normalized(want)
	return value != "" && strings.Contains(" "+normalized(text)+" ", " "+value+" ")
}

func productEvidenceSupports(want string, line Line, option Option, quotes []Evidence, fields map[string]string) bool {
	if len(option.Cards) == 0 {
		return false
	}
	id := option.Cards[0].ID + ".name"
	return slices.ContainsFunc(quotes, func(e Evidence) bool {
		if e.ID != id || ambiguousCatalogWording.MatchString(fields[id]) {
			return false
		}
		return evidenceContains(e.Quote, want) ||
			(option.Mode == equivalentField && equivalentHasRequirements(line) && compact(fields[id]) == compact(e.Quote))
	})
}

func equivalentHasRequirements(line Line) bool {
	return slices.ContainsFunc(requirements(line), func(r Requirement) bool {
		return r.Field != skuField && r.Field != productField
	})
}

var addedRightsLabel = regexp.MustCompile(`(?i)^\s*(?:дополнительные права|права расширения|added rights)\s*:`)

func bundleEvidenceSupports(
	checkID string,
	line Line,
	option Option,
	quotes []Evidence,
	fields map[string]string,
) bool {

	if len(option.Items) != 2 || len(option.Cards) != 2 || !compatible(option.Items[0], option.Items[1]) {
		return false
	}
	prefix := option.Cards[1].ID + ".param"
	return slices.ContainsFunc(quotes, func(e Evidence) bool {
		if !strings.HasPrefix(e.ID, prefix) {
			return false
		}
		text := fields[e.ID]
		switch checkID {
		case "bundle_compatibility":
			name, value, _ := strings.Cut(text, ":")
			declared := baseSKU(entities.CatalogProduct{Params: []entities.CatalogParam{{Name: name, Value: value}}})
			return strings.EqualFold(declared, option.Items[0].SKU) && evidenceContains(e.Quote, declared)
		case "added_rights":
			return extensionRightsEvidence(line, option, text, e.Quote)
		default:
			return false
		}
	})
}

func extensionRightsEvidence(line Line, option Option, text, quote string) bool {
	if ambiguousCatalogWording.MatchString(text) || catalogueReference.MatchString(text) {
		return false
	}
	label, value, _ := strings.Cut(text, ":")
	if addedRightsLabel.MatchString(text) && evidenceContains(quote, value) {
		return true
	}
	demand, ok := demandFor(line)
	if !ok || demand.metric == "" || !countedCatalogParameter(label) || metric(text) != demand.metric {
		return false
	}
	count := capacity(option.Items[1], demand.metric)
	if count == 0 || oneInt(value) != count || oneInt(quote) != count {
		return false
	}
	q, ok := quoteOption(line, option.Items)
	return ok && q.Coverage > capacity(option.Items[0], demand.metric)
}

func unitlessTierEvidence(line Line, option Option, fact Fact, quotes []Evidence, fields map[string]string) bool {
	lo, hi, ranged := intRange(fact.Value)
	if !ranged || len(option.Items) != 1 || len(option.Cards) != 1 ||
		!slices.Contains(cardTiers(option.Items[0]), [2]int64{lo, hi}) {

		return false
	}
	if _, ok := quoteOption(line, option.Items); !ok {
		return false
	}
	return slices.ContainsFunc(quotes, func(e Evidence) bool {
		if !strings.HasPrefix(e.ID, option.Cards[0].ID+".param") {
			return false
		}
		label, value, _ := strings.Cut(fields[e.ID], ":")
		fullLo, fullHi, full := intRange(value)
		quoteLo, quoteHi, quoted := intRange(e.Quote)
		return countedCatalogParameter(label) && full && quoted &&
			fullLo == lo && fullHi == hi && quoteLo == lo && quoteHi == hi
	})
}

func skuEvidenceSupports(verdict, want string, option Option, quotes []Evidence, fields map[string]string) bool {
	if len(option.Cards) == 0 {
		return false
	}
	field := option.Cards[0].ID + ".sku"
	return slices.ContainsFunc(quotes, func(e Evidence) bool {
		if e.ID != field || strings.TrimSpace(e.Quote) != strings.TrimSpace(fields[field]) {
			return false
		}
		return strings.EqualFold(strings.TrimSpace(e.Quote), strings.TrimSpace(want)) == (verdict == yesVerdict)
	})
}

func capacityEvidenceSupports(verdict string, fact Fact, quotes []Evidence, fields map[string]string) bool {
	wantMetric := metric(fact.Value)
	wantLo, wantHi, ranged := intRange(fact.Value)
	if !ranged {
		wantLo, wantHi = oneInt(fact.Value), oneInt(fact.Value)
	}
	return slices.ContainsFunc(quotes, func(e Evidence) bool {
		gotMetric := metric(e.Quote)
		if wantMetric == "" || gotMetric != wantMetric {
			return false
		}
		if fact.Field == "metric" {
			return verdict == yesVerdict
		}
		n := oneInt(e.Quote)
		if n == 0 || wantLo == 0 || n != oneInt(fields[e.ID]) {
			return false
		}
		ok := within(n, wantLo, fact.Qualifier)
		if ranged {
			ok = n >= wantLo && n <= wantHi
		}
		return ok == (verdict == yesVerdict)
	})
}
