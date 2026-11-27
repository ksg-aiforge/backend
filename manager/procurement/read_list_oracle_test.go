//nolint:goconst // Compact sort keys and wire values intentionally remain beside the rules they select.
package procurement

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
)

type tenderListCandidate struct {
	procedure *entities.ProcurementReadProcedure
	admission entities.QualificationAdmission

	source      string
	number      string
	title       string
	customer    string
	status      string
	publishedAt time.Time
	deadlineAt  time.Time
	archived    bool
	nmc         *float64
	score       int
	hasScore    bool
	submitYes   bool
	paymentKind string
	paymentDays *int
	vendors     []string
	lotNumber   string
}

func appendTenderListCandidates(
	result []tenderListCandidate,
	procedure *entities.ProcurementReadProcedure,
	qualificationVersion string,
	now time.Time,
	query TenderReadQuery,
	deadlineFrom *time.Time,
	deadlineTo *time.Time,
) []tenderListCandidate {

	if procedure.Card.Status != entities.ProcurementStatusOpen &&
		procedure.Card.Status != entities.ProcurementStatusUnknown || procedure.Card.Deadline == nil {

		return result
	}
	appendAdmission := func(admission entities.QualificationAdmission) {
		pending := tenderQualificationPending(*procedure, qualificationVersion, admission)
		if admission.State == entities.QualificationExcluded && !pending {
			return
		}
		candidate, ok := newTenderListCandidate(procedure, admission, pending, now)
		if ok && candidate.matches(query, deadlineFrom, deadlineTo) {
			result = append(result, candidate)
		}
	}
	if tenderProcedurePending(*procedure, qualificationVersion) {
		for _, lot := range qualification.AdmissionLotIDs(procedure.Card, procedure.SeparateLots) {
			appendAdmission(entities.QualificationAdmission{
				LotID: lot, EvaluationState: entities.QualificationEvaluationPending,
			})
		}
		return result
	}
	if len(procedure.Admissions) == 0 {
		appendAdmission(entities.QualificationAdmission{
			EvaluationState: entities.QualificationEvaluationPending,
		})
		return result
	}
	for _, admission := range procedure.Admissions {
		appendAdmission(admission)
	}
	return result
}

func newTenderListCandidate(
	procedure *entities.ProcurementReadProcedure,
	admission entities.QualificationAdmission,
	pending bool,
	now time.Time,
) (tenderListCandidate, bool) {

	card := fixtureUnit(procedure.Card, admission.LotID)
	if card.Deadline == nil {
		return tenderListCandidate{}, false
	}
	facts := tenderReadFacts(card, procedure.Facts[admission.LotID])
	deadlineTZVerified := tenderDeadlineTZVerified(procedure.Key.Source)
	verdicts := tenderScoreVerdictsFor(facts, deadlineTZVerified, *card.Deadline, now)
	nmc := fixtureNMC(card, admission)
	customer := fixtureCustomer(procedure.Card, admission.LotID)
	candidate := tenderListCandidate{
		procedure:   procedure,
		admission:   admission,
		source:      fixtureSource(procedure.Key.Source),
		number:      card.Number,
		title:       fixtureTitle(procedure.Card, admission.LotID),
		customer:    customer.Name,
		status:      "new",
		publishedAt: fixturePublishedAt(card, procedure.LastSeen),
		deadlineAt:  card.Deadline.UTC(),
		archived:    !card.Deadline.UTC().Add(archiveAge).After(now),
		nmc:         nmc.AmountRub,
		submitYes:   verdicts.submit == "yes",
		paymentKind: facts.PaymentKind,
		paymentDays: facts.PaymentDays,
		vendors:     procedure.Vendors[admission.LotID],
	}
	if pending {
		candidate.status = "processing"
	} else if admission.State == entities.QualificationAdmitted {
		candidate.score = verdicts.score()
		candidate.hasScore = true
	}
	if lotNumber := fixtureLotNumber(procedure.Card, admission.LotID); lotNumber != nil {
		candidate.lotNumber = *lotNumber
	}
	return candidate, true
}

//nolint:gocognit // The predicate mirrors the public list filter contract field by field.
func (c tenderListCandidate) matches(
	query TenderReadQuery,
	deadlineFrom *time.Time,
	deadlineTo *time.Time,
) bool {

	needle := strings.ToLower(strings.TrimSpace(query.Text))
	if needle != "" {
		haystack := strings.ToLower(strings.Join([]string{c.title, c.customer, c.number}, " "))
		if !strings.Contains(haystack, needle) {
			return false
		}
	}
	if len(query.Sources) > 0 && !containsString(query.Sources, c.source) {
		return false
	}
	if len(query.Statuses) > 0 && !containsString(query.Statuses, c.status) {
		return false
	}
	if c.archived && !query.IncludeArchived {
		return false
	}
	if deadlineFrom != nil && c.deadlineAt.Before(*deadlineFrom) {
		return false
	}
	if deadlineTo != nil && c.deadlineAt.After(*deadlineTo) {
		return false
	}
	if query.NMCMin != nil && (c.nmc == nil || *c.nmc < *query.NMCMin) {
		return false
	}
	if query.NMCMax != nil && (c.nmc == nil || *c.nmc > *query.NMCMax) {
		return false
	}
	if len(query.Vendors) > 0 && !candidateVendorIntersects(c.vendors, query.Vendors) {
		return false
	}
	if len(query.Scores) > 0 {
		value := "none"
		if c.hasScore {
			value = strconv.Itoa(c.score)
		}
		if !containsString(query.Scores, value) {
			return false
		}
	}
	return true
}

func tenderListSort(items []tenderListCandidate, requested TenderSort, now time.Time) {
	var collator *collate.Collator
	if requested.Key == "title" || requested.Key == "vendor" || requested.Key == "customer" ||
		requested.Key == "source" {

		collator = collate.New(language.Russian, collate.Loose, collate.Numeric)
	}
	sort.SliceStable(items, func(i, j int) bool {
		if requested.Key == "" {
			return compareTenderListQueue(items[i], items[j], now) < 0
		}
		comparison, nullOrder := compareTenderListKey(collator, items[i], items[j], requested.Key)
		if nullOrder != 0 {
			return nullOrder < 0
		}
		if requested.Direction == "desc" {
			comparison = -comparison
		}
		if comparison == 0 {
			comparison = compareTenderListQueue(items[i], items[j], now)
		}
		return comparison < 0
	})
}

func compareTenderListKey(
	collator *collate.Collator,
	a tenderListCandidate,
	b tenderListCandidate,
	key string,
) (int, int) {

	switch key {
	case "score":
		return compareCandidateScore(a, b)
	case "deadline":
		return compareTime(a.deadlineAt, b.deadlineAt), 0
	case "nmc":
		return compareNullableFloat(a.nmc, b.nmc)
	case "offer":
		return 0, 0
	case "published":
		return compareTime(a.publishedAt, b.publishedAt), 0
	case "title":
		return compareRussian(collator, a.title, b.title), 0
	case "vendor":
		return compareCandidateVendor(collator, a.vendors, b.vendors)
	case "customer":
		return compareRussian(collator, a.customer, b.customer), 0
	case "source":
		return compareRussian(collator, tenderSourceLabel(a.source), tenderSourceLabel(b.source)), 0
	case "status":
		return compareInt(statusRank(a.status), statusRank(b.status)), 0
	default:
		return 0, 0
	}
}

func compareTenderListQueue(a, b tenderListCandidate, now time.Time) int {
	if comparison := compareInt(candidateScoreValue(b), candidateScoreValue(a)); comparison != 0 {
		return comparison
	}
	if comparison := compareInt(candidateSubmitTier(a, now), candidateSubmitTier(b, now)); comparison != 0 {
		return comparison
	}
	if comparison := compareInt(candidatePaymentRisk(a), candidatePaymentRisk(b)); comparison != 0 {
		return comparison
	}
	if comparison := compareInt(candidateVendorRisk(a.vendors), candidateVendorRisk(b.vendors)); comparison != 0 {
		return comparison
	}
	if comparison := compareFloat(nmcValue(b.nmc), nmcValue(a.nmc)); comparison != 0 {
		return comparison
	}
	if comparison := compareTime(a.deadlineAt, b.deadlineAt); comparison != 0 {
		return comparison
	}
	if comparison := strings.Compare(a.source, b.source); comparison != 0 {
		return comparison
	}
	if comparison := strings.Compare(a.number, b.number); comparison != 0 {
		return comparison
	}
	return strings.Compare(a.lotNumber, b.lotNumber)
}

func compareCandidateScore(a, b tenderListCandidate) (int, int) {
	if !a.hasScore && !b.hasScore {
		return 0, 0
	}
	if !a.hasScore {
		return 0, 1
	}
	if !b.hasScore {
		return 0, -1
	}
	return compareInt(a.score, b.score), 0
}

func candidateScoreValue(value tenderListCandidate) int {
	if !value.hasScore {
		return -1
	}
	return value.score
}

func candidateSubmitTier(item tenderListCandidate, now time.Time) int {
	if !item.submitYes {
		return 2
	}
	left := item.deadlineAt.Sub(now)
	if left >= 0 && left <= 24*time.Hour {
		return 0
	}
	return 1
}

func candidatePaymentRisk(item tenderListCandidate) int {
	if item.paymentKind == "prepay" {
		return 0
	}
	if item.paymentKind == "postpay" && item.paymentDays != nil {
		if *item.paymentDays <= 7 {
			return 1
		}
		return 2
	}
	return 3
}

func candidateVendorRisk(values []string) int {
	if len(values) == 0 {
		return 1
	}
	for _, value := range values {
		if tenderVendorValue(value) == "other" {
			return 1
		}
	}
	return 0
}

func candidateVendorIntersects(values, requested []string) bool {
	for _, value := range values {
		if containsString(requested, tenderVendorValue(value)) {
			return true
		}
	}
	return false
}

func compareCandidateVendor(collator *collate.Collator, left, right []string) (int, int) {
	leftLabel, leftOK := candidateVendorLabel(left)
	rightLabel, rightOK := candidateVendorLabel(right)
	if !leftOK && !rightOK {
		return 0, 0
	}
	if !leftOK {
		return 0, 1
	}
	if !rightOK {
		return 0, -1
	}
	return compareRussian(collator, leftLabel, rightLabel), 0
}

func candidateVendorLabel(values []string) (string, bool) {
	if len(values) == 0 {
		return "", false
	}
	value := tenderVendorValue(values[0])
	label := tenderVendorLabel(&value)
	return *label, true
}

func tenderVendorValue(value string) string {
	switch value {
	case "astra_rusbitech", "contentai", "cryptopro", "cyberprotect", "drweb", "kaspersky", "pro32",
		"usergate", "yandex", "basalt_spo", "positive_technologies", "redsoft", "other":
		return value
	default:
		return "other"
	}
}
