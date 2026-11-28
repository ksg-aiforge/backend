package matching

import (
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
	`(?i)[0-9]+(?:[ \x{00a0}\x{202f}][0-9]{3})*(?:[.,]0+)?\s*(?:год(?:а|ов)?|лет|мес(?:яц(?:а|ев)?)?|years?|months?)`,
)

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
	var out conditions
	text = strings.ReplaceAll(strings.ToLower(text), "ё", "е")
	out.readKinds(acquisition, acquisitionPhrases, text)
	out.readKinds(deliverable, deliverablePhrases, text)
	out.readKinds(carrier, carrierPhrases, text)
	for _, phrase := range durationPhrase.FindAllString(text, -1) {
		out.add(duration, months(phrase))
	}
	return out
}

func (c *conditions) readKinds(d conditionDimension, pattern *regexp.Regexp, text string) {
	// Each capturing group is one kind in the given dimension.
	for _, match := range pattern.FindAllStringSubmatch(text, -1) {
		for i, kind := range match[1:] {
			if kind != "" {
				c.add(d, int64(i+1))
			}
		}
	}
}

func splitConditionsAssigned(source, row string) bool {
	all, own := readConditions(source), readConditions(row)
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

func conditionAgrees(dimension int, actual, expected int64, qualifier string) bool {
	if dimension == int(duration) {
		return within(actual, expected, qualifier)
	}
	return actual == expected
}

var ambiguousCatalogWording = regexp.MustCompile(`(?i)(?:^|[\s(:])(?:не|без|not|without)\s|\s(?:или|or)\s`)

var catalogueReference = regexp.MustCompile(`(?i)(совместим|compatib|требуется наличие|requires a)`)
var shipmentContext = regexp.MustCompile(`(?i)(срок поставк|срок доставк|delivery (?:term|period)|shipping)`)
var supportContext = regexp.MustCompile(`(?i)(поддержк|support)`)
var warrantyContext = regexp.MustCompile(`(?i)(гаранти|warranty)`)

func catalogConditions(quotes []Evidence, fields map[string]string, want conditions) conditions {
	var got conditions
	for _, evidence := range quotes {
		text := fields[evidence.ID]
		if ambiguousCatalogWording.MatchString(text) || catalogueReference.MatchString(text) {
			continue
		}
		quoted, full := readConditions(evidence.Quote), readConditions(text)
		if !durationDescribesOffer(text, want) {
			full[duration] = nil
		}
		for dimension, values := range full {
			if len(values) == 1 && slices.Contains(quoted[dimension], values[0]) {
				got.add(conditionDimension(dimension), values[0])
			}
		}
	}
	return got
}

func durationDescribesOffer(text string, want conditions) bool {
	const technicalSupport = 4 // Capturing group for support in deliverablePhrases.
	return !warrantyContext.MatchString(text) && !shipmentContext.MatchString(text) &&
		(!supportContext.MatchString(text) || slices.Contains(want[deliverable], int64(technicalSupport)))
}

func hasAmbiguousLicenseRequest(text string) bool {
	for _, clause := range strings.FieldsFunc(text, func(r rune) bool {
		return r == ';' || r == ',' || r == '\n' || r == '|'
	}) {
		if ambiguousCatalogWording.MatchString(clause) {
			c := readConditions(clause)
			if len(c[acquisition])+len(c[deliverable])+len(c[carrier]) != 0 {
				return true
			}
		}
	}
	return false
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
	expected := expectedConditions(line)
	if check.ID == rawConsistency {
		return !hasAmbiguousLicenseRequest(line.requestText()) &&
			(check.Verdict != yesVerdict || rawOrderSupported(line, option)) && conditionVerdict(
			expected, catalogConditions(quotes, fields, expected), rawTermQualifier(line), check.Verdict,
		)
	}
	switch fact.Field {
	case termField, licenseTypeField:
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
		return conditionVerdict(want, catalogConditions(quotes, fields, expected), fact.Qualifier, check.Verdict)
	case coverageField, "metric":
		return capacityEvidenceSupports(check.Verdict, fact, quotes, fields)
	case skuField:
		return skuEvidenceSupports(check.Verdict, fact.Value, option, quotes, fields)
	default:
		return check.Verdict == yesVerdict
	}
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
		if wantMetric == "" || gotMetric == "" {
			return false
		}
		if gotMetric != wantMetric {
			return verdict == noVerdict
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
