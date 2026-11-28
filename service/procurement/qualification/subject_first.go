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
	subjectStageUnknown     = "unknown"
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
	identity := fmt.Sprintf("subject-first-v1\x00%s\x00%s\x00%q\x00%d\x00%s\x00%s",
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
	if len(fragments) == 0 {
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
	}
	switch answer.SoftwareSubject {
	case "yes", "no":
	case "unknown":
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

// FinishSubjectFallback closes the common-path recheck of a canary procurement: a "no" that the
// common model gave while the lot documents are unread stays unknown, and the note carries the
// fallback marker so that the cohort can be told from the control whatever the verdict is.
func FinishSubjectFallback(check *entities.QualificationCheck, evidence EvidenceSet, lotID string) {
	holdNoForUnreadDocuments(check, evidence, lotID)
	if !strings.Contains(check.Note, subjectFirstFallbackNote) {
		check.Note += subjectFirstFallbackNote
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
	return matchSubjectCitations(finding, set, subjectCompact,
		func(_ EvidenceFragment, line string) (string, bool) { return subjectCompact(line), true })
}

// subjectNameCitations accepts a "no" quote only from a name line of the lot (title, Roseltorg
// procedure subject of this lot, or a position name; compacted like the quote, without trailing
// quantity brackets), as a substring of that line, with a length of at least min(8, len(line)) and
// min(ceil(len(line)/2), 40) runes. A service phrase, a description or a short fragment fails.
func subjectNameCitations(finding ModelFinding, set EvidenceSet) []entities.QualificationEvidence {
	if ambiguousLots(set, finding.LotID) {
		return nil
	}
	return matchSubjectCitations(finding, set, cleanSubjectQuote,
		func(fragment EvidenceFragment, line string) (string, bool) {
			if !isSubjectNameLine(finding.LotID, fragment, line) {
				return "", false
			}
			return subjectCompact(subjectQuoteTail.ReplaceAllString(line, "")), true
		})
}

// matchSubjectCitations resolves citations against intact lines. prepare turns the model quote
// and line into comparable strings; a "no" additionally needs the length thresholds.
func matchSubjectCitations(
	finding ModelFinding, set EvidenceSet, prepareQuote func(string) string,
	prepareLine func(EvidenceFragment, string) (string, bool),
) []entities.QualificationEvidence {

	var result []entities.QualificationEvidence
	for _, citation := range finding.Evidence {
		quote := prepareQuote(citation.Quote)
		for _, fragment := range set.Fragments {
			if !subjectFragmentEligible(finding, citation.ID, fragment) {
				continue
			}
			if line, found := matchSubjectLine(finding, citation.Quote, quote, fragment, prepareLine); found {
				result = append(result, entities.QualificationEvidence{
					Source: fragment.Source, Version: fragment.Version, LotID: fragment.LotID,
					FileID: fragment.FileID, Quote: strings.TrimSpace(line),
				})
				break
			}
			if finding.Verdict != entities.QualificationNo {
				break // a yes quote is bound to the fragment the model named
			}
		}
	}
	return result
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

func matchSubjectLine(
	finding ModelFinding, rawQuote, quote string, fragment EvidenceFragment,
	prepareLine func(EvidenceFragment, string) (string, bool),
) (string, bool) {

	for _, line := range fragment.intactLines() {
		compact, usable := prepareLine(fragment, line)
		if usable && subjectQuoteFits(finding.Verdict, quote, compact) &&
			(finding.Verdict != entities.QualificationNo ||
				describesNonSoftwareSubject(stripSubjectQuote(rawQuote))) &&
			!subjectNegated(line, quoteText(finding.Verdict, rawQuote)) {

			return line, true
		}
	}
	return "", false
}

// quoteText is the model quote as the matching sees it: a "no" quote loses label and brackets.
func quoteText(verdict entities.QualificationVerdict, quote string) string {
	if verdict == entities.QualificationNo {
		return stripSubjectQuote(quote)
	}
	return quote
}

// genericSubjectWord reports the words of a general title ("Оказание услуг", "Поставка товара").
// A "no" quote needs at least one word that is not among them (and not a bare number).
func genericSubjectWord(word string) bool {
	switch word {
	case "оказание", "оказания", "оказанию", "оказанием", "услуг", "услуги", "услуга", "услугу", "услуге",
		"услугам", "услугами", "услугах", "выполнение", "выполнения", "выполнению", "выполнением",
		"работ", "работы", "работа", "работу", "работам", "работами", "работах", "поставка", "поставки",
		"поставку", "поставке", "поставкой", "товар", "товара", "товаров", "товары", "товару", "товарам",
		"товарами", "товарах", "продукции", "продукция", "продукцию", "продукцией", "закупка", "закупки",
		"закупку", "закупке", "закупок", "приобретение", "приобретения", "приобретению", "приобретением",
		"для", "нужд", "нужды", "по", "на", "и", "в", "из", "года", "год", "г", "лот", "лота", "заказчика",
		"организации", "учреждения", "предприятия", "разовая", "разовой":
		return true
	default:
		return false
	}
}

// softwareLikeWord reports words that start a service, support or access phrase and may hide
// software ("сопровождению", "подписка", "информационных", "сертификат", "обслуживание", "права"):
// by the prompt they are not evidence of a non-software subject on their own. Stems are matched
// by prefix on every word of a hyphenated compound, so they are deliberately broad: a miss only
// sends the lot to the general path.
func softwareLikeWord(word string) bool {
	for _, stem := range [...]string{
		"сопровожд", "поддерж", "информацион", "доступ", "подписк", "продлен", "сертификат", "сервис", "лиценз",
		"обновлен", "консультац", "настройк", "администрир", "облачн", "платформ", "техническ", "предоставлен",
		"программ", "обслуживан", "абонентск", "прав", "использован", "неисключительн", "сайт", "хостинг",
		"систем", "доработк", "технологическ", "ключ", "активаци", "электронн", "подпис", "сэд", "эдо", "эцп", "передач",
	} {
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

var informationSystemWords = regexp.MustCompile(
	`(?:^| )(?:информационн\S*(?: \S+){0,2} систем\S*|ис|еис|аис|гис)(?: |$)`,
)

// describesNonSoftwareSubject screens the quote itself: a general title or an information system
// (the phrase "информационная система" or the words ИС, ЕИС, АИС, ГИС) does not prove a
// non-software subject. "Информационный центр" is not a system.
func describesNonSoftwareSubject(quote string) bool {
	loose := subjectLoose(quote)
	return hasSubjectWord(loose) && !informationSystemWords.MatchString(loose)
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
		case "description", subjectLabelDescription:
			return subjectLabelDescription
		case subjectLabelSubject:
			return subjectLabelSubject
		}
	}
	return ""
}

// subjectText renders the fragments into the runner's text format and returns the fragments used.
func subjectText(set EvidenceSet, lotID string) (string, []EvidenceFragment) {
	fragments := subjectFragments(set, lotID)
	var out strings.Builder
	for _, fragment := range fragments {
		writeSubjectFragment(&out, fragment)
	}
	text := strings.TrimSpace(out.String())
	if runes := []rune(text); len(runes) > subjectTextRunes {
		text = string(runes[:subjectTextRunes]) + subjectTruncatedMark
	}
	return text, fragments
}

func writeSubjectFragment(out *strings.Builder, fragment EvidenceFragment) {
	label := subjectSourceLabel(fragment.Source)
	if fragment.Source == lotItemsSource {
		head, rest, _ := strings.Cut(fragment.Text, "\n")
		if fragment.startsMidLine || fragment.descriptionOnly {
			head, rest = "", fragment.Text
		}
		writeSubjectLine(out, label, head)
		for _, line := range strings.Split(rest, "\n") {
			writeSubjectLine(out, subjectLabelDescription, line)
		}
		return
	}
	for _, line := range strings.Split(fragment.Text, "\n") {
		if label == subjectLabelDescription || label == subjectLabelSubject {
			// property fragments are rendered as "key: value"; drop the key
			if _, value, found := strings.Cut(line, ": "); found && !fragment.startsMidLine {
				line = value
			}
		}
		writeSubjectLine(out, label, line)
	}
}

func writeSubjectLine(out *strings.Builder, label, line string) {
	if line = strings.TrimSpace(line); line == "" {
		return
	}
	out.WriteString(label + ": " + line + "\n")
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
