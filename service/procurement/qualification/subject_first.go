package qualification

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"git.limits.run/ksg/ai_forge/backend/entities"
	proxyv1 "git.limits.run/ksg/ai_forge/backend/gen/proxy/v1"
)

const (
	subjectTextRunes     = 12000
	subjectTruncatedMark = "\n[…обрезано]"
	subjectSchemaName    = "software_subject"

	subjectQuoteMaxMin      = 40
	subjectQuoteFloor       = 8
	subjectYesMinRunes      = 4
	lotItemsSource          = "card.lots.items"
	lotSubjectSource        = "card.lot.subject"
	subjectModelPrefix      = "openai/gpt-oss-"
	subjectLabelDescription = "описание"
	subjectLabelSubject     = "предмет закупки"
	subjectStageUnknown     = string(entities.QualificationUnknown)
)

// subjectPrompt is replaceable: only this file changes when the prompt is revised.
//
//go:embed subject_first_prompt.txt
var subjectPrompt string

const subjectSchema = `{"type":"object","additionalProperties":false,` +
	`"required":["software_subject","mixed","reason","evidence"],"properties":{` +
	`"software_subject":{"type":"string","enum":["yes","no","unknown"]},` +
	`"mixed":{"type":"boolean"},"reason":{"type":"string"},"evidence":{"type":"string"}}}`

// SubjectSettings configures the subject-first classifier. The model must be the one
// configured for the qualification stage: NeuralProxy echoes it back and it is checked.
type SubjectSettings struct {
	Provider    string
	Model       string
	Reasoning   string
	MaxTokens   int32
	CallTimeout time.Duration
	// Optional prices per 1M tokens: they only feed the cost estimate in the log.
	PriceInputPer1M  float64
	PriceOutputPer1M float64
}

// SubjectInfo describes the call settings and the version of the subject path for logs.
type SubjectInfo struct {
	Model     string
	Reasoning string
	MaxTokens int32
	Version   string
	// CallTimeout is the longest the short call may take; the manager sizes the lease budget with it.
	CallTimeout time.Duration
}

// SubjectClassifier decides the software_subject criterion from the short text of a lot
// (title, positions, description) with its own prompt, without documents.
type SubjectClassifier struct {
	client      proxyv1.NeuralProxyAPIClient
	key         string
	model       string
	reasoning   proxyv1.ReasoningEffort
	maxTokens   int32
	callTimeout time.Duration
	session     string
	system      string

	effortName string
	version    string
	priceIn    float64
	priceOut   float64
}

func NewSubjectClassifier(
	client proxyv1.NeuralProxyAPIClient, key string, settings SubjectSettings,
) (*SubjectClassifier, error) {

	model := strings.TrimSpace(settings.Model)
	if model == "" || settings.MaxTokens <= 0 {
		return nil, errors.New("subject classifier requires a model and a positive maxTokens")
	}
	// The short call is built and measured for open-source gpt-oss models through OpenRouter only.
	if settings.Provider != ProviderOpenRouter || !strings.HasPrefix(model, subjectModelPrefix) {
		return nil, errors.New("subject classifier needs an openai/gpt-oss-* model through openrouter")
	}
	if strings.TrimSpace(key) == "" {
		return nil, errors.New("subject classifier provider key is empty")
	}
	if settings.CallTimeout < 0 {
		return nil, errors.New("subject classifier call timeout cannot be negative")
	}
	timeout := settings.CallTimeout
	if timeout == 0 {
		timeout = neuralCallTimeout
	}
	effort, err := reasoningEffort(settings.Reasoning)
	if err != nil {
		return nil, err
	}
	system := strings.TrimSpace(subjectPrompt)
	if system == "" {
		return nil, errors.New("subject classifier prompt is empty")
	}
	identity := fmt.Sprintf("subject-first-v3\x00%s\x00%s\x00%q\x00%d\x00%s\x00%s",
		ProviderOpenRouter, model, effort, settings.MaxTokens, system, subjectSchema)
	if settings.PriceInputPer1M < 0 || settings.PriceOutputPer1M < 0 {
		return nil, errors.New("subject classifier prices cannot be negative")
	}
	version := fingerprintNeuralSettings(identity)
	return &SubjectClassifier{
		client: client, key: key, model: model, reasoning: effort, maxTokens: settings.MaxTokens,
		callTimeout: timeout, system: system, effortName: settings.Reasoning, version: version,
		priceIn: settings.PriceInputPer1M, priceOut: settings.PriceOutputPer1M,
		session: fingerprintNeuralSettings("ai-forge-procurement-subject\x00" + version),
	}, nil
}

// Info returns the settings and the version of the subject path.
func (c *SubjectClassifier) Info() SubjectInfo {
	return SubjectInfo{
		Model: c.model, Reasoning: c.effortName, MaxTokens: c.maxTokens, Version: c.version, CallTimeout: c.callTimeout,
	}
}

// CanaryGroup is the 0..99 group of a procurement; it is in the canary when group < percent.
func CanaryGroup(key entities.ProcurementKey) int {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(key.Source + ":" + key.ExternalID))
	return int(hash.Sum32() % 100)
}

// InCanary reports whether a procurement belongs to the subject-first sample.
func InCanary(key entities.ProcurementKey, percent int) bool {
	if percent <= 0 {
		return false
	}
	if percent >= 100 {
		return true
	}
	return CanaryGroup(key) < percent
}

type subjectAnswer struct {
	SoftwareSubject string `json:"software_subject"`
	Mixed           bool   `json:"mixed"`
	Reason          string `json:"reason"`
	Evidence        string `json:"evidence"`
}

// Classify repeats about 40 lines of NeuralProxy.assess (request, call, error mapping);
// a shared Chat helper is left for the next MR to keep this one out of neural_proxy.go.
//
// Classify has the same contract as NeuralProxy.Assess for the software_subject criterion.
func (c *SubjectClassifier) Classify(
	ctx context.Context, input ModelRequest,
) ([]ModelFinding, ModelUsage, error) {

	usage := ModelUsage{Model: c.model}
	if len(input.Criteria) != 1 || input.Criteria[0] != entities.QualificationSoftware {
		return nil, usage, errors.New("subject classifier checks only software_subject")
	}
	text, fragments := subjectText(input.Evidence, input.LotID)
	if text == "" {
		return nil, usage, ErrNoSubjectText
	}
	user, err := subjectUserMessage(input.LotID, text)
	if err != nil {
		return nil, usage, err
	}
	request := &proxyv1.ChatRequest{
		Provider:        proxyv1.Provider_PROVIDER_OPENROUTER,
		Model:           c.model,
		SessionId:       proto.String(c.session),
		ReasoningEffort: c.reasoning,
		MaxTokens:       proto.Int32(c.maxTokens),
		Messages: []*proxyv1.Message{
			{Role: proxyv1.Role_ROLE_SYSTEM, Content: c.system},
			{Role: proxyv1.Role_ROLE_USER, Content: user},
		},
		ResponseFormat: &proxyv1.ResponseFormat{
			Kind: proxyv1.ResponseFormat_KIND_JSON_SCHEMA, Name: subjectSchemaName, Schema: subjectSchema,
		},
		Strictness: &proxyv1.Strictness{StructuredOutput: proxyv1.StrictnessLevel_STRICTNESS_LEVEL_REQUIRE},
	}
	ctx, cancel := context.WithTimeout(ctx, c.callTimeout)
	defer cancel()
	outgoing := metadata.AppendToOutgoingContext(ctx, "x-provider-key", c.key)
	response, err := c.client.Chat(outgoing, request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, usage, ctx.Err()
		}
		code := status.Code(err)
		if code == codes.DeadlineExceeded {
			return nil, usage, context.DeadlineExceeded
		}
		return nil, usage, fmt.Errorf("calling subject chat through NeuralProxy: %s", code)
	}
	if response.GetModel() != c.model {
		return nil, usage, errors.New("NeuralProxy returned a different subject model")
	}
	usage = neuralUsage(response)
	c.estimateCost(&usage)
	if response.GetFinishReason() != proxyv1.FinishReason_FINISH_REASON_STOP ||
		!response.GetStructuredOutput().GetValid() {

		return nil, usage, errors.New("NeuralProxy did not complete a valid subject response")
	}
	finding, err := subjectFinding(response.GetContent(), input.LotID, fragments)
	if err != nil {
		return nil, usage, err
	}
	return []ModelFinding{finding}, usage, nil
}

func (c *SubjectClassifier) estimateCost(usage *ModelUsage) {
	if (c.priceIn == 0 && c.priceOut == 0) || usage.PromptTokens == nil || usage.CompletionTokens == nil {
		return
	}
	estimate := (float64(*usage.PromptTokens)*c.priceIn + float64(*usage.CompletionTokens)*c.priceOut) / 1e6
	usage.CostEstimate = &estimate
}

// subjectFinding turns the model answer into a finding. Policy: yes/no keep their verdict
// and carry the quote as a citation; applyFinding then accepts them only when the quote is
// a verbatim substring of an applicable lot fragment. unknown and mixed stay unclear.
func subjectFinding(content, lotID string, fragments []EvidenceFragment) (ModelFinding, error) {
	var answer subjectAnswer
	decoder := json.NewDecoder(strings.NewReader(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&answer); err != nil {
		return ModelFinding{}, errors.New("invalid subject response")
	}
	reason := strings.TrimSpace(answer.Reason)
	if reason == "" {
		return ModelFinding{}, errors.New("subject response has no reason")
	}
	finding := ModelFinding{
		Code: entities.QualificationSoftware, LotID: lotID, Reason: reason, Stage: subjectStageUnknown,
		Evidence: []ModelCitation{}, Origin: OriginSubjectFirst, Mixed: answer.Mixed,
		displayedSubject: fragments,
	}
	switch answer.SoftwareSubject {
	case "yes", "no":
	case string(entities.QualificationUnknown):
		finding.Verdict = entities.QualificationUnknown
		return finding, nil
	default:
		return ModelFinding{}, errors.New("invalid subject verdict")
	}
	if answer.Mixed {
		finding.Verdict = entities.QualificationUnknown
		return finding, nil
	}
	finding.Verdict = entities.QualificationVerdict(answer.SoftwareSubject)
	// With no matching fragment the citation has an empty ID, so verification fails
	// and the subject stays unknown with an unverified_finding reason.
	finding.Evidence = []ModelCitation{{ID: quoteFragmentID(answer.Evidence, fragments), Quote: answer.Evidence}}
	return finding, nil
}

// ErrNoSubjectText means the lot has no title, positions or description to classify.
var ErrNoSubjectText = errors.New("lot has no subject text")

// SubjectEvidence adds the name of the single lot of the card (Lot.Subject) to the evidence of
// the short call, tied to that lot. The common model keeps the evidence it had before: only the
// subject path uses this set, for the prompt, the quote check and the veto. Roseltorg-style
// location titles ("Юг. Сочи") and a name equal to the card title are not added.
func SubjectEvidence(set EvidenceSet, card entities.ProcurementCard, version string) EvidenceSet {
	if len(card.Lots) != 1 || card.Lots[0].ID == "" {
		return set
	}
	lot := card.Lots[0]
	subject := strings.TrimSpace(strings.ToValidUTF8(lot.Subject, " "))
	if subject == "" || subjectLoose(subject) == subjectLoose(card.Title) || placeholderSubject(subject) ||
		roseltorgLocationTitle(subject, lot.Items) {

		return set
	}
	builder := evidenceBuilder{result: EvidenceSet{
		Fragments: slices.Clone(set.Fragments), Complete: set.Complete,
		incompleteDocumentLots: slices.Clone(set.incompleteDocumentLots),
	}}
	builder.add(lotSubjectSource, version, lot.ID, subject)
	extended := builder.result
	return extended
}

// FinishSubjectFallback records the recheck in the note shown to the user.
func FinishSubjectFallback(check *entities.QualificationCheck) {
	if !strings.Contains(check.Note, subjectFirstFallbackNote) {
		check.Note += subjectFirstFallbackNote
	}
}

// GuardCanarySubjectNo keeps a model refusal pending when the evidence does not cover the subject.
func GuardCanarySubjectNo(check *entities.QualificationCheck, evidence EvidenceSet, lotID string, ambiguous bool) bool {
	if check.Verdict != entities.QualificationNo {
		return false
	}
	holdNoForUnreadDocuments(check, evidence, lotID)
	if check.Verdict == entities.QualificationUnknown {
		return true
	}
	namedLot, lotMarker := addedLotSubject(evidence, lotID)
	if lotMarker || SubjectFirstVeto(ModelFinding{Verdict: entities.QualificationNo, LotID: lotID}, evidence) {
		check.Verdict, check.ReasonCode = entities.QualificationUnknown, entities.QualificationUnverifiedFinding
		check.Note = "Данные закупки содержат признаки ПО."
		return true
	}
	if !ambiguous && hasSubjectNoProof(check.Evidence, lotID, namedLot) {
		return false
	}
	markSubjectUnverified(check, ambiguous)
	return true
}

// The common request omits the added lot name, which may describe a different subject from the card title.
func addedLotSubject(evidence EvidenceSet, lotID string) (bool, bool) {
	present := false
	for _, fragment := range evidence.Fragments {
		if fragment.Source == lotSubjectSource && applicableFragment(fragment, lotID) {
			present = true
			if subjectTextMarker(fragment.Text) {
				return true, true
			}
		}
	}
	return present, false
}

func hasSubjectNoProof(proofs []entities.QualificationEvidence, lotID string, requireLotProof bool) bool {
	return slices.ContainsFunc(proofs, func(proof entities.QualificationEvidence) bool {
		return (!requireLotProof || proof.LotID == lotID || proof.FileID != "") && hasConcreteSubject(proof.Quote)
	})
}

func markSubjectUnverified(check *entities.QualificationCheck, ambiguous bool) {
	check.Verdict, check.ReasonCode = entities.QualificationUnknown, entities.QualificationUnverifiedFinding
	check.Note = "Цитата не подтверждает конкретный предмет закупки."
	if ambiguous {
		check.Note = "Ответ модели не подтверждает предмет каждого лота объединённой закупки."
	}
}

// HasSubjectText reports whether the subject classifier has anything to read for the lot.
func HasSubjectText(set EvidenceSet, lotID string) bool {
	return len(subjectFragments(set, lotID)) > 0
}

// SubjectFirstVeto reports whether signs of software in any source of the lot reject a "no".
func SubjectFirstVeto(finding ModelFinding, set EvidenceSet) bool {
	return finding.Verdict == entities.QualificationNo &&
		contradictingEvidence(softwareIndex, finding, set)
}

var (
	// \s of RE2 has no no-break spaces: they are listed explicitly in every class.
	subjectQuoteLabel = regexp.MustCompile(
		`(?i)^[\s\x{00A0}\x{2007}\x{202F}]*(?:название|позиция|лот|предмет процедуры)` +
			`[\s\x{00A0}\x{2007}\x{202F}]*:[\s\x{00A0}\x{2007}\x{202F}]*`)
	// Only a recognised quantity suffix is dropped: "(60 шт.)", "(2 ед.)", "(1 компл.)", "(5 м2)";
	// other brackets, like "(ЕИС Закупки)", "(12 месяцев)", "(100 лицензий)", name the subject and stay.
	// A unit is matched whole and must stand right before the closing bracket.
	subjectQuoteTail = regexp.MustCompile(
		`(?i)[\s\x{00A0}\x{2007}\x{202F}]*\([\s\x{00A0}\x{2007}\x{202F}]*[0-9]+(?:[.,][0-9]+)?` +
			`[\s\x{00A0}\x{2007}\x{202F}]*(?:шт|ед|компл|комплект|упак|уп|л|мл|кг|г|т|м|м2|м3|пог\.?\s*м|рул|пар|пара|` +
			`набор|лист|тыс|экз|бут|пач|кор)\.?[\s\x{00A0}\x{2007}\x{202F}]*\)` +
			`[\s\x{00A0}\x{2007}\x{202F}]*$`)
	subjectQuoteSkip = regexp.MustCompile(`[\s\x{00A0}\x{2007}\x{202F}"'«»“”„‘’]+`)
)

// subjectCompact lowercases text and removes every space and quote character, so that a quote
// matches a line whatever the model did with the quotes inside the value ("relaxed3").
func subjectCompact(text string) string {
	return subjectQuoteSkip.ReplaceAllString(strings.ToLower(text), "")
}

// cleanSubjectQuote prepares a "no" quote: label prefix and trailing quantity brackets are
// removed, then it is compacted and dots are trimmed from the edges.
func cleanSubjectQuote(quote string) string {
	return strings.Trim(subjectCompact(stripSubjectQuote(quote)), ".")
}

func stripSubjectQuote(quote string) string {
	return subjectQuoteTail.ReplaceAllString(subjectQuoteLabel.ReplaceAllString(quote, ""), "")
}

// subjectLoose keeps only letters and digits as words: case, quotes, punctuation and all kinds
// of spaces no longer matter. It is used for the negation check.
func subjectLoose(text string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), " ")
}

func subjectFirstCitations(finding ModelFinding, set EvidenceSet) []entities.QualificationEvidence {
	if finding.Verdict == entities.QualificationNo {
		return subjectNameCitations(finding, set)
	}
	return subjectYesCitations(finding, set)
}

// subjectYesCitations accepts a "yes" quote that is a substring of one line of a lot fragment
// (documents excluded) when spaces and quotes are ignored.
func subjectYesCitations(finding ModelFinding, set EvidenceSet) []entities.QualificationEvidence {
	proofs, _ := subjectYesCitationsReason(finding, set)
	return proofs
}

func subjectYesCitationsReason(finding ModelFinding, set EvidenceSet) ([]entities.QualificationEvidence, string) {
	return matchSubjectCitationsReason(finding, set, subjectCompact,
		func(_ EvidenceFragment, line string) (string, bool) { return subjectCompact(line), true })
}

// subjectNameCitations accepts a "no" quote only from a name line of the lot (title, Roseltorg
// procedure subject of this lot, or a position name; compacted like the quote, without trailing
// quantity brackets), as a substring of that line, with a length of at least min(8, len(line)) and
// min(ceil(len(line)/2), 40) runes. A service phrase, a description or a short fragment fails.
func subjectNameCitations(finding ModelFinding, set EvidenceSet) []entities.QualificationEvidence {
	result, _ := subjectNameCitationsReason(finding, set)
	return result
}

func subjectNameCitationsReason(finding ModelFinding, set EvidenceSet) ([]entities.QualificationEvidence, string) {
	// One sign of software anywhere in the text of the lot sends it to the common path: a "no"
	// quote that is harmless in itself may hide software in another position or the description.
	// The marker is the most specific reason, so it is checked before ambiguity.
	if lotTextHasMarker(set, finding.LotID) {
		return nil, quoteRejectedMarker
	}
	if ambiguousLots(set, finding.LotID) {
		return nil, quoteRejectedAmbiguous
	}
	return matchSubjectCitationsReason(finding, set, cleanSubjectQuote,
		func(fragment EvidenceFragment, line string) (string, bool) {
			if !isSubjectNameLine(finding.LotID, fragment, line) {
				return "", false
			}
			return subjectCompact(subjectQuoteTail.ReplaceAllString(line, "")), true
		})
}

// lotTextHasMarker screens every line of every subject fragment of the lot (title, subject,
// all positions and their descriptions).
func lotTextHasMarker(set EvidenceSet, lotID string) bool {
	for _, fragment := range subjectFragments(set, lotID) {
		for i, line := range strings.Split(fragment.Text, "\n") {
			if i == 0 {
				line = subjectPropertyValue(fragment, line)
			}
			if subjectTextMarker(subjectQuoteTail.ReplaceAllString(line, "")) {
				return true
			}
		}
	}
	return false
}

// subjectPropertyValue drops the property label ("description: ") the evidence builder puts in
// front of a card property: the label is not text of the lot and must not be read as a Latin word.
func subjectPropertyValue(fragment EvidenceFragment, line string) string {
	label := subjectSourceLabel(fragment.Source)
	if fragment.startsMidLine || (label != subjectLabelDescription && label != subjectLabelSubject) ||
		fragment.Source == lotItemsSource {

		return line
	}
	return trimPropertyLabel(fragment.Source, line)
}

// trimPropertyLabel cuts exactly the "<property>: " prefix of the source "card.<property>" and
// nothing else: a continuation of a long value has no label, and its own "Windows: 10" stays.
func trimPropertyLabel(source, line string) string {
	if key, ok := strings.CutPrefix(source, "card."); ok {
		if value, found := strings.CutPrefix(line, key+": "); found {
			return value
		}
	}
	return line
}

// Reasons a "no" quote is not accepted (quote_rejected in the fallback log), most specific first:
// marker > stoplist > ambiguous > negated > nomatch. "veto" and "unread_docs" explain a "no" whose
// quotes were accepted but which still goes to the common path.
const (
	quoteRejectedMarker     = "marker"      // an IT marker in the quote or in the whole name line
	quoteRejectedStoplist   = "stoplist"    // only service words and numbers: proves nothing
	quoteRejectedAmbiguous  = "ambiguous"   // several lots and the finding is not tied to one
	quoteRejectedNegated    = "negated"     // the quote is negated in the line
	quoteRejectedNoMatch    = "nomatch"     // the quote fits no name line of the lot
	quoteRejectedVeto       = "veto"        // signs of software in a source of the lot
	quoteRejectedUnreadDocs = "unread_docs" // the lot documents are not read
	quoteRejectedLotScope   = "lot_scope"   // the quote concerns only the general card title
)

// quoteRejectionRank orders the reasons: a bigger rank is the more specific one.
func quoteRejectionRank(reason string) int {
	switch reason {
	case quoteRejectedMarker:
		return 5
	case quoteRejectedStoplist:
		return 4
	case quoteRejectedAmbiguous:
		return 3
	case quoteRejectedNegated:
		return 2
	case quoteRejectedNoMatch:
		return 1
	default:
		return 0
	}
}

func moreSpecificRejection(current, candidate string) string {
	if quoteRejectionRank(candidate) > quoteRejectionRank(current) {
		return candidate
	}
	return current
}

// SubjectQuoteRejection reports why a short-path answer with a quote needs a recheck.
func SubjectQuoteRejection(finding ModelFinding, set EvidenceSet) string {
	if !finding.subjectFirst() {
		return ""
	}
	switch finding.Verdict {
	case entities.QualificationYes:
		proofs, reason := subjectYesCitationsReason(finding, set)
		if len(proofs) == 0 && reason == "" {
			return quoteRejectedNoMatch
		}
		return reason
	case entities.QualificationNo:
		return subjectNoQuoteRejection(finding, set)
	case entities.QualificationUnknown:
		return ""
	default:
		return ""
	}
}

func subjectNoQuoteRejection(finding ModelFinding, set EvidenceSet) string {
	proofs, reason := subjectNameCitationsReason(finding, set)
	namedLot, _ := addedLotSubject(set, finding.LotID)
	switch {
	case len(proofs) == 0 && reason == "":
		return quoteRejectedNoMatch // a "no" without quotes
	case len(proofs) == 0:
		return reason
	case SubjectFirstVeto(finding, set):
		return quoteRejectedVeto
	case incompleteDocumentsFor(set, finding.LotID):
		return quoteRejectedUnreadDocs
	case namedLot && !hasSubjectNoProof(proofs, finding.LotID, true):
		return quoteRejectedLotScope
	default:
		return ""
	}
}

// matchSubjectCitationsReason also returns, when no citation was accepted, the most specific
// rejection reason over all citations, lines and fragments.
func matchSubjectCitationsReason(
	finding ModelFinding, set EvidenceSet, prepareQuote func(string) string,
	prepareLine func(EvidenceFragment, string) (string, bool),
) ([]entities.QualificationEvidence, string) {

	var result []entities.QualificationEvidence
	fragments := finding.displayedSubject
	if fragments == nil {
		fragments = set.Fragments
	}
	bestReason := ""
	for _, citation := range finding.Evidence {
		quote := prepareQuote(citation.Quote)
		reason := quoteRejectedNoMatch
		accepted := false
		for _, fragment := range fragments {
			if !subjectFragmentEligible(finding, citation.ID, fragment) {
				continue
			}
			line, lineReason := matchSubjectLine(finding, citation.Quote, quote, fragment, prepareLine)
			if lineReason == "" {
				result = append(result, entities.QualificationEvidence{
					Source: fragment.Source, Version: fragment.Version, LotID: fragment.LotID,
					FileID: fragment.FileID, Quote: strings.TrimSpace(line),
				})
				accepted = true
				break
			}
			reason = moreSpecificRejection(reason, lineReason)
			if finding.Verdict != entities.QualificationNo {
				break // a yes quote is bound to the fragment the model named
			}
		}
		if !accepted {
			bestReason = moreSpecificRejection(bestReason, reason)
		}
	}
	if len(result) > 0 {
		bestReason = ""
	}
	return result, bestReason
}

// subjectFragmentEligible: a yes is checked in the fragment the quote names; a no is checked
// against every name line of the lot (the quote may sit in the title and in a short position
// name, and only the line it fully fits counts).
func subjectFragmentEligible(finding ModelFinding, id string, fragment EvidenceFragment) bool {
	if finding.Verdict == entities.QualificationNo {
		return applicableFragment(fragment, finding.LotID) && !fragment.document
	}
	return citableFragment(fragment, id, finding)
}

// matchSubjectLine returns the matching line with an empty reason, or an empty line and why the
// quote was rejected ("nomatch" when it fits no line).
func matchSubjectLine(
	finding ModelFinding, rawQuote, quote string, fragment EvidenceFragment,
	prepareLine func(EvidenceFragment, string) (string, bool),
) (string, string) {

	reason := quoteRejectedNoMatch
	for _, line := range fragment.intactLines() {
		compact, usable := prepareLine(fragment, line)
		if !usable || !subjectQuoteFits(finding.Verdict, quote, compact) {
			continue
		}
		if finding.Verdict == entities.QualificationNo {
			if rejected := nonSoftwareSubjectRejection(stripSubjectQuote(rawQuote)); rejected != "" {
				return "", rejected
			}
			// The quote may be a harmless part of a line that names software ("Хостинг сайта: аренда
			// мощностей"): the whole line is screened, not only the quote.
			if subjectTextMarker(subjectQuoteTail.ReplaceAllString(line, "")) {
				return "", quoteRejectedMarker
			}
		}
		if subjectNegated(line, quoteText(finding.Verdict, rawQuote)) {
			reason = moreSpecificRejection(reason, quoteRejectedNegated)
			continue
		}
		return line, ""
	}
	return "", reason
}

// quoteText is the model quote as the matching sees it: a "no" quote loses label and brackets.
func quoteText(verdict entities.QualificationVerdict, quote string) string {
	if verdict == entities.QualificationNo {
		return stripSubjectQuote(quote)
	}
	return quote
}

var genericSubjectInflection = regexp.MustCompile(
	`^(?:(?:оказани|выполнени|приобретени|проведени|осуществлени)(?:е|я|ю|ем|и)|` +
		`организаци(?:я|и|ю|ей|ею|й|ям|ями|ях)|` +
		`комплекс(?:а|у|ом|е|ы|ов|ам|ами|ах)?|` +
		`(?:полн|комплексн|необходим|разов|проч|различн|сопутствующ)` +
		`(?:ый|ой|ий|ая|яя|ое|ее|ые|ие|ого|его|ому|ему|ую|юю|ою|ею|ей|ым|им|ыми|ими|ых|их|ом|ем))$`)

// Generic procurement actions, quantities and modifiers do not identify what is being bought.
func genericSubjectWord(word string) bool {
	switch word {
	case "услуг", "услуги", "услуга", "услугу", "услуге", "услугой", "услугам", "услугами", "услугах",
		"работ", "работы", "работа", "работу", "работе", "работой", "работам", "работами", "работах", "поставка", "поставки",
		"поставку", "поставке", "поставкой", "товар", "товара", "товаров", "товары", "товару", "товарам",
		"товарами", "товарах", "продукции", "продукция", "продукцию", "продукцией", "закупка", "закупки",
		"закупку", "закупке", "закупкой", "закупок",
		"для", "нужд", "нужды", "по", "на", "и", "в", "во", "из", "с", "со", "к", "ко", "о", "об",
		"от", "до", "без", "при", "под", "над", "между", "или", "либо",
		"года", "год", "г", "лот", "лота", "заказчика", "учреждения", "предприятия":
		return true
	default:
		return genericSubjectInflection.MatchString(word)
	}
}

// weakSubjectStems are the word stems that start a service, support or access phrase
// ("сопровождению", "подписка", "информационных", "сертификат", "обслуживание", "права").
// They are not signs of software: they prove nothing either way, so a quote made only of them
// (and of general title words) says nothing about the subject. The signs of software are
// hasSoftwareClues in rules.go and subjectSoftwareMarkers below. Stems are matched by prefix on
// every word of a hyphenated compound.
//
//nolint:gochecknoglobals // Fixed read-only lookup of the subject-first rules, never modified.
var weakSubjectStems = [...]string{
	"сопровожд", "поддерж", "информацион", "доступ", "подписк", "продлен", "сертификат", "сервис", "лиценз",
	"обновлен", "консультац", "настройк", "администрир", "облачн", "платформ", "техническ", "предоставлен",
	"программ", "обслуживан", "абонентск", "прав", "использован", "неисключительн", "сайт", "хостинг",
	"систем", "доработк", "технологическ", "ключ", "активаци", "электронн", "подпис", "сэд", "эдо", "эцп", "передач",
}

func softwareLikeWord(word string) bool {
	for _, stem := range weakSubjectStems {
		if strings.HasPrefix(word, stem) {
			return true
		}
	}
	return false
}

func hasSubjectWord(loose string) bool {
	for _, word := range strings.Fields(loose) {
		if genericSubjectWord(word) || softwareLikeWord(word) || strings.Trim(word, "0123456789") == "" {
			continue
		}
		return true
	}
	return false
}

var subjectBoilerplateTail = regexp.MustCompile(
	`(?:^| )(?:(?:в соответствии с|согласно|на основании|в рамках|по) ` +
		`(?:тз|техническ\S* задан\S*|документац\S*|спецификац\S*|заявк\S*|договор\S*)|для нужд)(?: |$).*$`)

const informationSystemPhrase = `информационн\S*(?: \S+){0,2} систем\S*`

var informationSystemSubject = regexp.MustCompile(`(?:^| )` + informationSystemPhrase + `(?: |$)`)

func hasConcreteSubject(line string) bool {
	line = stripSubjectQuote(line)
	if subject, _ := labeledSubject(normalized(line)); subject != "" {
		line = subject
	}
	subject := subjectBoilerplateTail.ReplaceAllString(subjectLoose(line), "")
	return !placeholderSubject(line) && !informationSystemSubject.MatchString(subject) && hasSubjectWord(subject)
}

// subjectSoftwareMarkers are explicit IT markers in the loose form of a text (lower case, words
// separated by one space). One marker sends the lot to the general path. Stems cover whole families
// of names; products are listed only where no other sign (Latin letters, capital abbreviation)
// catches them. Bare weak words ("подписка", "система", "ключ", "программа") are not markers.
var subjectSoftwareMarkers = regexp.MustCompile(`(?:^| )(?:` + strings.Join([]string{
	`эвм`, `1[сc]`, `сервер\S*`, `баз\S* данн\S*`,
	`антивирус\S*`, `антиспам\S*`, `касперск\S*`, `лиценз\S*`, `хостинг\S*`, `сайт\S*`,
	`документооборот\S*`, `облачн\S*`, `консультантплюс`, `консультант плюс`, `консультант(?:а|у|ом)?`,
	`гарант(?:а|у|ом|е)?`, `справочно правов\S*`, `электронн\S* подпис\S*`, `подпис\S* электронн\S*`,
	`ключ\S* активаци\S*`, `криптопро`, `доменн\S* им\S*`, `домен(?:а|ов|ы|у|ом)?`,
	informationSystemPhrase, `информационн\S* ресурс\S*`, `автоматизированн\S*`,
	`справочн\S*(?: \S+){0,2} систем\S*`, `электронн\S* журнал\S*`, `библиотечн\S*`, `торгов\S* площадк\S*`,
	`доступ\S* к систем\S*`, `приложени\S*`, `портал\S*`, `веб\S*`, `виртуальн\S*`, `конфигурац\S*`,
	`нейросет\S*`, `дата центр\S*`, `колокац\S*`, `телефони\S*`, `рутокен\S*`, `ред ос`, `мой ?офис\S*`,
	`р7`, `битрикс\S*`, `сбис\S*`, `тензор\S*`, `яндекс\S*`, `гранд смет\S*`, `астрал\S*`, `контур\S*`,
	`антиплагиат\S*`, `лань`,
	// stem families of IT, information security, data and automation work
	`автоматизац\S*`, `цифров\S*`, `операцион\S*`, `дистрибутив\S*`, `защит\S* информац\S*`,
	`информацион\S* безопасн\S*`, `межсетев\S*`, `криптограф\S*`, `резервн\S* копир\S*`, `хранилищ\S*`,
	`хранени\S* данн\S*`, `искусственн\S* интеллект\S*`, `нейрон\S*`, `чат ?бот\S*`, `аналитик\S*`,
	`видеоаналитик\S*`, `машинн\S* обучени\S*`, `мониторинг\S*`, `госуслуг\S*`, `личн\S* кабинет\S*`,
	`видеоконференц\S*`, `вычислительн\S*`, `програм\S*`, `интернет\S*`, `онлайн\S*`, `информатизац\S*`,
	`токен\S*`, `ключ\S* продукт\S*`, `облак\S*`, `удален\S* рабоч\S* стол\S*`, `терминальн\S* доступ\S*`,
	`обработк\S* персональн\S* данн\S*`, `персональн\S* данн\S*`, `платформ\S* (?:цифров|обуч|дистанц)\S*`,
	`корпоративн\S* почт\S*`, `электронн\S* почт\S*`, `неисключительн\S* прав\S*`, `электронн\S* систем\S*`,
	`смэв\S*`, `испдн\S*`, `егисз\S*`, `есиа\S*`,
	`асу`, `эцп`, `эдо`, `сэд`, `ис`, `еис`, `аис`, `гис`, `фгис`, `мис`, `арм`, `атс`, `суфд`, `эбс`, `этп`,
	`цод`, `кэп`, `укэп`, `скзи`, `егаис\S*`,
}, "|") + `)(?: |$)`)

// A quoted proper name next to a support or delivery word ("Сопровождение «Парус-Бюджет»",
// "модуля «Зарплата»") is the name of a software product: one such quote is a marker.
var subjectQuotedProduct = regexp.MustCompile(
	`(?:сопровожден|поддержк|доработк|внедрен)\S*(?: [^ «"“„]+){0,3} ?[«"“„]|` +
		`постав\S* (?:систем|модул|программ)\S*(?: [^ «"“„]+){0,2} ?[«"“„]|модул\S*(?: [^ «"“„]+)? ?[«"“„]`)

// subjectNonProgramPhrases are the only "програм" words that are not software.
var subjectNonProgramPhrases = regexp.MustCompile(`програм\S* (?:обучени|питани|мероприят)\S*`)

// subjectMarkerLoose is the loose form the stems are read from: "ё" is "е".
func subjectMarkerLoose(text string) string {
	return subjectNonProgramPhrases.ReplaceAllString(strings.ReplaceAll(subjectLoose(text), "ё", "е"), " ")
}

// safeLatinTokens are Latin words that are not signs of software (units of measure).
//
//nolint:gochecknoglobals // Fixed read-only lookup of the subject-first rules, never modified.
var safeLatinTokens = map[string]bool{"kg": true, "mm": true, "cm": true, "ml": true, "pcs": true}

// capitalITAbbreviations are the only Cyrillic capital abbreviations read as a sign of software.
// An abbreviation outside the list is not a sign: on a golden sample the general rule "any unknown
// 2-5 capital letters" gave 71% false hits on non-software cards (ТЗ, ЗИП, МФУ, ОГАУЗ, МБДОУ, КП, ФЗ...).
//
//nolint:gochecknoglobals // Fixed read-only lookup of the subject-first rules, never modified.
var capitalITAbbreviations = map[string]bool{
	"ПО": true, "ИТ": true, "ЭП": true, "ОС": true, "СЗИ": true, "СУБД": true, "САПР": true, "ВКС": true,
	"СКУД": true, "АСУТП": true, "ЛВС": true, "СКС": true, "ИИ": true, "ЦОД": true, "КЭП": true, "ЭЦП": true,
	"УКЭП": true, "ЭДО": true, "СЭД": true, "ЕИС": true, "ГИС": true, "МИС": true, "АРМ": true, "АТС": true,
	"ЭТП": true, "ЭБС": true, "СУФД": true, "СКЗИ": true, "ЕГАИС": true, "АИС": true, "ИС": true,
	"ИСПДН": true, "СМЭВ": true, "ЕСИА": true, "СХД": true, "ККТ": true, "ЭДМ": true, "ИСУ": true,
	"ЕСМЭВ": true, "РИС": true, "РМИС": true, "ЕБС": true, "ЕИАС": true,
	"ЕГИСЗ": true, "ИБ": true, "КИИ": true, "ЭБ": true, "ЕРП": true, "СБИС": true, "ФГИС": true, "ПК": true,
}

// subjectTokenMarker reports the signs read from the original case: a Latin word (two or more
// Latin letters), or a capital abbreviation of 2-5 letters from capitalITAbbreviations ("ПО", "ИС",
// "ЕИС", "СУФД"; the lower-case preposition "по" is not a sign). The same list is applied to an
// all-capital title, where ordinary words look like abbreviations.
func subjectTokenMarker(text string) bool {
	for _, token := range strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) }) {
		latin, upper, size := 0, true, 0
		for _, r := range token {
			size++
			if r < unicode.MaxASCII && unicode.IsLetter(r) {
				latin++
			}
			upper = upper && unicode.IsUpper(r)
		}
		if latin >= 2 && !safeLatinTokens[strings.ToLower(token)] {
			return true
		}
		if upper && size >= 2 && size <= 5 && capitalITAbbreviations[token] {
			return true
		}
		if latin == 0 && capitalITAbbreviation(token) {
			return true
		}
	}
	return false
}

// abbreviationEndings are the lower-case case endings that may follow an upper-case abbreviation
// ("СМЭВу", "АРМов", "ЕГАИСе", "АТСки").
//
//nolint:gochecknoglobals // Fixed read-only lookup of the subject-first rules, never modified.
var abbreviationEndings = [...]string{"ом", "ов", "ки", "у", "а", "е", "ы", "и"}

// upperAbbreviationEndings are the case endings read after an abbreviation inside an all-capital
// word ("ДОРАБОТКА АРМОВ", "ОБНОВЛЕНИЕ ГИСА"). Only a base of 3 or more letters takes them: a
// two-letter base would turn "ОСИ", "ЭПУ", "ПКИ", "ЭБУ" into signs.
//
//nolint:gochecknoglobals // Fixed read-only lookup of the subject-first rules, never modified.
var upperAbbreviationEndings = [...]string{"ОМ", "ОВ", "КИ", "А", "У", "Е", "Ы", "И"}

// upperEndingExcluded lists "base|ending" pairs that are ordinary words in capitals: "АРМА" (army,
// ООО "АРМА"), "МИСИ", "МИСКИ" (dishes), "РИСА" (rice). Only "АРМОВ" is read for the base АРМ.
//
//nolint:gochecknoglobals // Fixed read-only lookup of the subject-first rules, never modified.
var upperEndingExcluded = map[string]bool{
	"АРМ|ОМ": true,
	"АРМ|КИ": true,
	"АРМ|А":  true,
	"АРМ|У":  true,
	"АРМ|Е":  true,
	"АРМ|Ы":  true,
	"АРМ|И":  true,
	"МИС|И":  true,
	"МИС|КИ": true,
	"РИС|ОМ": true,
	"РИС|ОВ": true,
	"РИС|КИ": true,
	"РИС|А":  true,
	"РИС|У":  true,
	"РИС|Е":  true,
	"РИС|Ы":  true,
	"РИС|И":  true,
}

// mixedCaseITAbbreviations are the official spellings that mix cases inside the abbreviation.
//
//nolint:gochecknoglobals // Fixed read-only lookup of the subject-first rules, never modified.
var mixedCaseITAbbreviations = map[string]bool{"ИСПДн": true}

// capitalITAbbreviation reads a token of 3-7 letters that starts with two capitals: either the
// whole token in capitals that exactly equals an entry of capitalITAbbreviations ("СМЭВ"), or such
// an entry in capitals followed by one lower-case case ending ("СМЭВу", "АРМов", "АТСки"), or a
// mixed-case official spelling ("ИСПДн"). Whole upper-case words outside the list ("ОСИ", "АРМА")
// and capitalised words ("ПОставка", "ИСтория") are not read.
func capitalITAbbreviation(token string) bool {
	runes := []rune(token)
	if len(runes) < 3 || len(runes) > 7 || !unicode.IsUpper(runes[0]) || !unicode.IsUpper(runes[1]) {
		return false
	}
	if mixedCaseITAbbreviations[token] || capitalITAbbreviations[token] {
		return true
	}
	for _, ending := range abbreviationEndings {
		base, found := strings.CutSuffix(token, ending)
		if found && base == strings.ToUpper(base) && capitalITAbbreviations[base] {
			return true
		}
	}
	for _, ending := range upperAbbreviationEndings {
		base, found := strings.CutSuffix(token, ending)
		if found && len([]rune(base)) >= 3 && capitalITAbbreviations[base] && !upperEndingExcluded[base+"|"+ending] {
			return true
		}
	}
	return false
}

// subjectTextMarker reports whether a quote or a whole name line carries any sign of software.
func subjectTextMarker(text string) bool {
	if subjectTokenMarker(text) || subjectSoftwareMarkers.MatchString(subjectMarkerLoose(text)) {
		return true
	}
	quoted := strings.ReplaceAll(strings.ToLower(strings.Join(strings.Fields(text), " ")), "ё", "е")
	return subjectQuotedProduct.MatchString(quoted)
}

// nonSoftwareSubjectRejection screens the quote itself: it returns "" when the quote may prove a
// non-software subject, "marker" when it holds any sign of software, "stoplist" when it holds only
// general and weak words.
func nonSoftwareSubjectRejection(quote string) string {
	switch {
	case subjectTextMarker(quote):
		return quoteRejectedMarker
	case !hasConcreteSubject(quote):
		return quoteRejectedStoplist
	default:
		return ""
	}
}

func describesNonSoftwareSubject(quote string) bool {
	return nonSoftwareSubjectRejection(quote) == ""
}

func subjectQuoteFits(verdict entities.QualificationVerdict, quote, line string) bool {
	size, lineSize := utf8.RuneCountInString(quote), utf8.RuneCountInString(line)
	if size == 0 || !strings.Contains(line, quote) {
		return false
	}
	if verdict != entities.QualificationNo {
		return size >= subjectYesMinRunes
	}
	return size >= min(subjectQuoteFloor, lineSize) && size >= subjectQuoteMinRunes(lineSize)
}

// subjectNegated applies the usual negation check to the loose forms of the line and the quote
// (case, quotes, punctuation and spaces ignored), so a quote matched only after normalisation
// is checked too. A quote not found even in loose form (matched only by dropping the spaces
// between words) has no wording to check.
func subjectNegated(line, quote string) bool {
	looseLine, looseQuote := subjectLoose(line), subjectLoose(quote)
	return looseQuote != "" && strings.Contains(looseLine, looseQuote) && quoteNegated(looseLine, looseQuote)
}

// subjectQuoteMinRunes is ceil(lineRunes/2) capped at 40: model quotes are short, so a long
// title can still be cited by 40 runes.
func subjectQuoteMinRunes(lineRunes int) int {
	return min((lineRunes+1)/2, subjectQuoteMaxMin)
}

func isSubjectNameLine(lotID string, fragment EvidenceFragment, line string) bool {
	switch {
	case fragment.document:
		return false
	case fragment.Source == cardTitleSource:
		return true
	case fragment.procedureSubject, fragment.Source == lotSubjectSource:
		return fragment.LotID != "" && fragment.LotID == lotID
	case fragment.Source == lotItemsSource:
		head, _, _ := strings.Cut(fragment.Text, "\n")
		return !fragment.startsMidLine && !fragment.descriptionOnly && fragment.LotID == lotID && line == head
	default:
		return false
	}
}

// ambiguousLots is true when the card has several lots but the finding is not tied to one.
func ambiguousLots(set EvidenceSet, lotID string) bool {
	if lotID != "" {
		return false
	}
	lots := map[string]struct{}{}
	for _, fragment := range set.Fragments {
		if fragment.Source == lotItemsSource && fragment.LotID != "" {
			lots[fragment.LotID] = struct{}{}
		}
	}
	return len(lots) > 1
}

func quoteFragmentID(quote string, fragments []EvidenceFragment) string {
	plain, cleaned := subjectCompact(quote), cleanSubjectQuote(quote)
	for _, fragment := range fragments {
		for _, line := range fragment.intactLines() {
			compact := subjectCompact(line)
			if (plain != "" && strings.Contains(compact, plain)) ||
				(cleaned != "" && strings.Contains(compact, cleaned)) {

				return fragment.ID
			}
		}
	}
	return ""
}

// subjectFragments selects the short subject text of a lot: title, procedure subject,
// positions and description. Documents are not used.
func subjectFragments(set EvidenceSet, lotID string) []EvidenceFragment {
	var result []EvidenceFragment
	for _, fragment := range set.Fragments {
		if fragment.document || !applicableFragment(fragment, lotID) || subjectSourceLabel(fragment.Source) == "" {
			continue
		}
		result = append(result, fragment)
	}
	return result
}

func subjectSourceLabel(source string) string {
	switch source {
	case cardTitleSource:
		return "название"
	case roseltorgProcedureSubjectSource:
		return "предмет процедуры"
	case lotItemsSource:
		return "позиция"
	case lotSubjectSource:
		return "название лота"
	}
	if name, ok := strings.CutPrefix(source, "card."); ok {
		switch normalized(name) {
		case descriptionProperty, subjectLabelDescription:
			return subjectLabelDescription
		case subjectLabelSubject:
			return subjectLabelSubject
		}
	}
	return ""
}

// subjectText renders the input and keeps the full lines that can support a citation.
func subjectText(set EvidenceSet, lotID string) (string, []EvidenceFragment) {
	fragments := subjectFragments(set, lotID)
	visible := make([]EvidenceFragment, 0, len(fragments))
	var out strings.Builder
	remaining := subjectTextRunes
	for _, fragment := range fragments {
		shown, truncated := writeSubjectFragment(&out, fragment, &remaining)
		if shown.Text != "" {
			visible = append(visible, shown)
		}
		if truncated {
			out.WriteString(subjectTruncatedMark)
			break
		}
	}
	return out.String(), visible
}

func writeSubjectFragment(out *strings.Builder, fragment EvidenceFragment, remaining *int) (EvidenceFragment, bool) {
	var lines []string
	truncated := false
	label := subjectSourceLabel(fragment.Source)
	for i, line := range strings.Split(fragment.Text, "\n") {
		lineLabel := label
		switch {
		case fragment.Source == lotItemsSource && (i > 0 || fragment.startsMidLine || fragment.descriptionOnly):
			lineLabel = subjectLabelDescription
		case (label == subjectLabelDescription || label == subjectLabelSubject) && !fragment.startsMidLine:
			line = trimPropertyLabel(fragment.Source, line)
		}
		line = strings.TrimSpace(line)
		if line != "" {
			rendered := lineLabel + ": " + line
			if out.Len() != 0 {
				rendered = "\n" + rendered
			}
			size := utf8.RuneCountInString(rendered)
			if size > *remaining {
				out.WriteString(string([]rune(rendered)[:*remaining]))
				truncated = true
				break
			}
			*remaining -= size
			out.WriteString(rendered)
		}
		lines = append(lines, line)
	}
	fragment.Text = strings.Join(lines, "\n")
	if truncated {
		fragment.endsMidLine = false
	}
	return fragment, truncated
}

// subjectUserMessage is {"id":...,"text":...} without spaces and HTML escaping,
// byte-identical to the experiment runner with compact separators.
func subjectUserMessage(id, text string) (string, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	}{ID: id, Text: text}); err != nil {
		return "", fmt.Errorf("encoding subject input: %w", err)
	}
	return strings.TrimSuffix(buffer.String(), "\n"), nil
}
