package procurement

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

const qualificationDocumentReady = "ready"

type DocumentExtractor interface {
	Extract(context.Context, entities.QualificationDocument) (qualification.DocumentText, error)
}

type QualificationModel interface {
	Assess(context.Context, qualification.ModelRequest) ([]qualification.ModelFinding, qualification.ModelUsage, error)
}

// SubjectClassifier decides the software_subject criterion from the short lot text.
// It has the same contract as QualificationModel.Assess.
type SubjectClassifier interface {
	Classify(
		context.Context, qualification.ModelRequest,
	) ([]qualification.ModelFinding, qualification.ModelUsage, error)
	Info() qualification.SubjectInfo
}

// SubjectVerifier is the second subject stage: the same input and answer contract as
// SubjectClassifier, a stricter prompt and an open-weight model of its own.
type SubjectVerifier interface {
	Verify(
		context.Context, qualification.ModelRequest,
	) ([]qualification.ModelFinding, qualification.ModelUsage, error)
	Info() qualification.SubjectInfo
}

// markerAttrs adds the kind and the place of the sign that stopped a "no" (marker_kind,
// marker_context) to a log record; it adds nothing for another reason and never carries lot text.
func markerAttrs(rejected string, finding qualification.ModelFinding, set qualification.EvidenceSet) []any {
	if rejected != "marker" {
		return nil
	}
	kind, place := qualification.SubjectNoMarkerDetail(finding, set)
	return []any{slog.String("marker_kind", kind), slog.String("marker_context", place)}
}

const subjectSecondDisputeNote = "Спор ступеней: первая ступень определила предмет как ПО, вторая нет."

// Lease budget of the cascade. The lease is 10 minutes (work stops 20 s before it), a call takes
// about 10 s but may take as long as its timeout, and one lot can need two calls (the short one and,
// when it does not settle the subject, the common recheck with documents). So a procurement with
// more than subjectFirstMaxLots lots keeps the common path, and a lot gets the short call only while
// all the timeouts it may need (short + second stage when enabled + common, from the configuration)
// still fit before the deadline.
const (
	subjectFirstMaxLots = qualification.CascadeMaxLots
	defaultCallTimeout  = 75 * time.Second
)

type QualificationManager struct {
	store     storage.ProcurementQualification
	documents DocumentExtractor
	model     QualificationModel
	version   string
	log       *slog.Logger

	subject       SubjectClassifier
	second        SubjectVerifier
	commonTimeout time.Duration
}

// QualificationOption configures optional manager behaviour.
type QualificationOption func(*QualificationManager)

// WithSubjectFirst sends the software_subject criterion of every procurement to the subject classifier
// before the common model. A nil classifier leaves the common path alone.
func WithSubjectFirst(classifier SubjectClassifier) QualificationOption {
	return func(m *QualificationManager) {
		if classifier != nil {
			m.subject = classifier
		}
	}
}

// WithSubjectSecondStage adds the second stage to the subject-first cascade. It runs only for lots
// the first stage accepted as software, before the common recheck, and never excludes a lot: a
// "no" it gives (with an accepted quote) is a dispute and sends the lot to the common path with
// documents. It works only together with WithSubjectFirst; a nil verifier changes nothing.
func WithSubjectSecondStage(verifier SubjectVerifier) QualificationOption {
	return func(m *QualificationManager) { m.second = verifier }
}

// WithCommonCallTimeout sets the timeout of the common model call, used to size the lease budget
// of the cascade; it defaults to 75 s like the NeuralProxy default.
func WithCommonCallTimeout(timeout time.Duration) QualificationOption {
	return func(m *QualificationManager) {
		if timeout > 0 {
			m.commonTimeout = timeout
		}
	}
}

func NewQualificationManager(
	store storage.ProcurementQualification, documents DocumentExtractor, model QualificationModel,
	version string, log *slog.Logger, options ...QualificationOption,
) *QualificationManager {

	m := &QualificationManager{
		store: store, documents: documents, model: model, version: version, log: log, commonTimeout: defaultCallTimeout,
	}
	for _, option := range options {
		option(m)
	}
	return m
}

func (m *QualificationManager) Schedule(ctx context.Context) error {
	return m.store.ScheduleQualification(ctx, m.version, 100)
}

func (m *QualificationManager) ProcessNext(ctx context.Context, _ entities.ProcurementStage) (bool, error) {
	input, err := m.store.ClaimQualification(ctx, m.version)
	if err != nil || input == nil {
		return false, err
	}
	workCtx, cancel := context.WithDeadline(ctx, input.LeaseUntil.Add(-20*time.Second))
	defer cancel()

	decisions, retry := m.qualify(workCtx, *input)
	var retryAt *time.Time
	if retry && input.Attempts < 3 {
		next := time.Now().Add(time.Duration(input.Attempts) * time.Minute)
		retryAt = &next
	}
	err = m.store.SaveQualification(ctx, *input, decisions, retryAt)
	if errors.Is(err, storage.ErrStaleQualification) {
		return true, nil
	}
	if err != nil {
		return true, fmt.Errorf("saving qualification result: %w", err)
	}
	return true, nil
}

func (m *QualificationManager) qualify(
	ctx context.Context, input entities.QualificationInput,
) ([]entities.QualificationAdmission, bool) {

	scoped := qualificationInputs(input)
	decisions := make([]entities.QualificationAdmission, 0, len(scoped))
	texts := make(map[string]qualification.DocumentText)
	failed := false
	var skip *lotsSkip // reported once per procurement, by the first lot that reaches the cascade check
	if len(scoped) > subjectFirstMaxLots {
		skip = &lotsSkip{lots: len(scoped)}
	}
	for _, unit := range scoped {
		result, retry := m.qualifyScoped(ctx, unit, texts, skip == nil, skip)
		decisions = append(decisions, result)
		failed = failed || retry
	}
	return decisions, failed
}

type lotsSkip struct {
	lots   int
	logged bool
}

func (m *QualificationManager) qualifyScoped(
	ctx context.Context, unit entities.QualificationInput, texts map[string]qualification.DocumentText,
	subjectAllowed bool, skip *lotsSkip,
) (entities.QualificationAdmission, bool) {

	facts := qualificationCardFacts(unit)
	initial := qualification.Decide(facts)
	if unit.WaitingForImport() {
		return pendingQualification(unit, initial), false
	}
	if facts.Status == entities.ProcurementStatusClosed {
		return initial, false
	}
	if unit.CardUnavailable && unit.CardVersion == "" {
		return pendingQualification(unit, initial), false
	}
	if len(unit.Documents) == 0 && initial.State == entities.QualificationExcluded {
		return initial, false
	}
	if skip != nil && !skip.logged && m.subject != nil {
		skip.logged = true
		m.log.InfoContext(ctx, "qualification subject skipped",
			append(m.cascadeAttrs(unit.Key, ""), slog.String("reason", "lots"), slog.Int("lots", skip.lots),
				slog.Int("limit", subjectFirstMaxLots), slog.String("path", "common"))...)
	}
	docs, ok := m.extractDocuments(ctx, unit, texts)
	evidence := qualification.BuildEvidence(unit, docs)
	if !evidence.Complete {
		describeUnknown(&facts, entities.QualificationIncompleteSource,
			" Часть источников недоступна или прочитана не полностью.")
	}
	modelOK := m.assessEvidence(ctx, &facts, evidence, unit, subjectAllowed)
	return qualification.Decide(facts), !ok || !modelOK
}

func (m *QualificationManager) assessEvidence(
	ctx context.Context, facts *entities.QualificationFacts, evidence qualification.EvidenceSet,
	unit entities.QualificationInput, subjectAllowed bool,
) bool {

	key := unit.Key
	*facts = qualification.ApplyFindings(*facts, evidence, nil)
	if m.model == nil || len(evidence.Fragments) == 0 {
		return true
	}
	ok := true
	cascade := subjectAllowed && m.subject != nil
	for i := range facts.Conditions {
		if ctx.Err() != nil {
			describeUnknown(facts, entities.QualificationModelError, " Истёкло время на проверку закупки.")
			return false
		}
		if qualification.Decide(*facts).State == entities.QualificationExcluded {
			describeUnknown(facts, entities.QualificationNotEvaluated,
				" Дополнительная проверка пропущена после подтверждённого отказа.")
			break
		}
		check := &facts.Conditions[i]
		if !needsModel(*check, *facts) {
			continue
		}
		request := qualification.ModelRequest{Evidence: evidence, Criteria: []string{check.Code}, LotID: facts.LotID}
		// A lot with no title, positions or description has nothing for the subject classifier:
		// it takes the previous path (common model with documents).
		if cascade && check.Code == entities.QualificationSoftware {
			if handled, subjectOK := m.trySubject(ctx, facts, i, unit, request); handled {
				ok = subjectOK && ok
				continue
			}
		}
		path := "common"
		if cascade {
			path = "cascade-common"
		}
		ok = m.assessCommon(ctx, facts, i, request, append(m.cascadeAttrs(key, facts.LotID),
			slog.String("path", path), slog.String("criterion", check.Code))) && ok
	}
	return ok
}

func needsModel(check entities.QualificationCheck, facts entities.QualificationFacts) bool {
	return check.Verdict == entities.QualificationUnknown && !check.Conflict &&
		(check.Code != entities.QualificationNMC || !facts.PriceAbsent) &&
		(check.Code != entities.QualificationSoftware || !facts.MixedSubject)
}

// trySubject runs the short call for a cascade lot when the lot has text to read and the lease
// budget allows; otherwise it reports false and the lot takes the common path.
func (m *QualificationManager) trySubject(
	ctx context.Context, facts *entities.QualificationFacts, index int, unit entities.QualificationInput,
	request qualification.ModelRequest,
) (bool, bool) {

	subjectEvidence := qualification.SubjectEvidence(request.Evidence, unit.Card, unit.CardVersion)
	if !qualification.HasSubjectText(subjectEvidence, facts.LotID) {
		m.log.InfoContext(ctx, "qualification subject skipped",
			append(m.cascadeAttrs(unit.Key, facts.LotID), slog.String("reason", "no_subject_text"),
				slog.String("path", "common"))...)
		return false, false
	}
	if deadline, has := ctx.Deadline(); has && time.Until(deadline) < m.callBudget() {
		m.log.InfoContext(ctx, "qualification subject skipped",
			append(m.cascadeAttrs(unit.Key, facts.LotID), slog.String("reason", "budget"),
				slog.Duration("left", time.Until(deadline)), slog.String("path", "common"))...)
		return false, false
	}
	subjectRequest := request
	subjectRequest.Evidence = subjectEvidence
	return true, m.assessSubject(ctx, facts, index, unit.Key, subjectRequest, request)
}

// callBudget is the lease time that must remain for the short call, the second stage (when
// enabled) and the common recheck, each as long as its configured timeout.
func (m *QualificationManager) callBudget() time.Duration {
	return callTimeout(m.subject.Info()) + m.secondBudget()
}

// secondBudget is the lease time the calls after the short one may need: the second stage (when
// enabled) and the common recheck.
func (m *QualificationManager) secondBudget() time.Duration {
	budget := m.commonTimeout
	if m.second != nil {
		budget += callTimeout(m.second.Info())
	}
	return budget
}

func callTimeout(info qualification.SubjectInfo) time.Duration {
	if info.CallTimeout <= 0 {
		return defaultCallTimeout
	}
	return info.CallTimeout
}

func (m *QualificationManager) cascadeAttrs(key entities.ProcurementKey, lot string) []any {
	return []any{
		slog.String("key", key.Source+":"+key.ExternalID), slog.String("lot", lot),
	}
}

// assessCommon asks the common model; extra log attributes mark a cascade recheck.
func (m *QualificationManager) assessCommon(
	ctx context.Context, facts *entities.QualificationFacts, index int, request qualification.ModelRequest,
	extra []any,
) bool {

	check := &facts.Conditions[index]
	start := time.Now()
	findings, usage, err := m.model.Assess(ctx, request)
	m.logUsage(ctx, "qualification model usage", time.Since(start), usage, extra...)
	if err != nil {
		check.ReasonCode = entities.QualificationModelError
		check.Note += " Модель не смогла проверить условие."
		return false
	}
	if len(findings) == 1 && findings[0].Code == check.Code {
		*facts = qualification.ApplyFindings(*facts, request.Evidence, findings)
	}
	return true
}

// assessSubject runs the subject-first call of the cascade and logs its outcome:
// verdict, mixed, accepted (the quote passed verification), veto (signs of software in sources).
func (m *QualificationManager) assessSubject(
	ctx context.Context, facts *entities.QualificationFacts, index int, key entities.ProcurementKey,
	request, common qualification.ModelRequest,
) bool {

	check := &facts.Conditions[index]
	before := *facts // Conditions is an array: a real copy of the state before the first stage
	start := time.Now()
	findings, usage, err := m.subject.Classify(ctx, request)
	attrs := []any{
		slog.String("key", key.Source+":"+key.ExternalID), slog.String("lot", facts.LotID),
		slog.String("model", usage.Model), slog.String("pipeline_version", m.version),
		slog.Duration("elapsed", time.Since(start)),
		slog.Any("prompt_tokens", usage.PromptTokens), slog.Any("completion_tokens", usage.CompletionTokens),
		slog.Any("cached_tokens", usage.CachedTokens), slog.Any("cost", usage.Cost),
		slog.String("generation_id", usage.GenerationID), slog.String("path", "subject-first"),
		slog.Any("cost_estimate", usage.CostEstimate), slog.Bool("cost_estimated", usage.CostEstimate != nil),
	}
	settings := m.subject.Info()
	attrs = append(attrs, slog.String("subject_model", settings.Model),
		slog.String("subject_reasoning", settings.Reasoning),
		slog.Int("subject_max_tokens", int(settings.MaxTokens)), slog.String("subject_version", settings.Version))
	if err != nil {
		check.ReasonCode = entities.QualificationModelError
		check.Note += " Модель не смогла проверить условие."
		m.log.InfoContext(ctx, "qualification subject usage", append(attrs, slog.String("verdict", "error"))...)
		return false
	}
	if len(findings) != 1 || findings[0].Code != check.Code {
		m.log.InfoContext(ctx, "qualification subject usage",
			append(attrs, slog.String("verdict", "none"), slog.Bool("fallback", true))...)
		return m.recheckSubject(ctx, facts, index, key, common)
	}
	finding := findings[0]
	// The extended evidence (with the lot name) serves the subject only: take just that condition so
	// that the price, submission and SMB checks never see the added fragment.
	applied := qualification.ApplyFindings(*facts, request.Evidence, findings)
	facts.Conditions[index] = applied.Conditions[index]
	after := facts.Conditions[index]
	// Anything the short text did not settle (unknown, mixed, rejected quote, veto, unread
	// documents) goes back to the common path with documents, as the rollout decision says.
	fallback := after.Verdict == entities.QualificationUnknown && !after.Conflict
	if fallback {
		rejected := qualification.SubjectNoQuoteRejection(finding, request.Evidence)
		attrs = append(attrs, slog.String("quote_rejected", rejected))
		attrs = append(attrs, markerAttrs(rejected, finding, request.Evidence)...)
	}
	m.log.InfoContext(ctx, "qualification subject usage", append(attrs,
		slog.String("verdict", string(finding.Verdict)), slog.Bool("mixed", finding.Mixed),
		slog.Bool("accepted", after.Verdict == finding.Verdict && finding.Verdict != entities.QualificationUnknown),
		slog.Bool("veto", qualification.SubjectFirstVeto(finding, request.Evidence)),
		slog.Bool("fallback", fallback),
	)...)
	// The second stage looks only at a yes the first stage accepted, before any common recheck.
	if !fallback && m.second != nil && after.Verdict == entities.QualificationYes &&
		m.verifySubject(ctx, facts, index, key, request, before) {

		fallback = true
	}
	if fallback {
		return m.recheckSubject(ctx, facts, index, key, common)
	}
	return true
}

// verifySubject is the second stage over a lot the first stage accepted as software. It never
// excludes and never adds a model error: every failure keeps the first-stage yes. Its "no" is
// accepted by the same rules as the first stage (quote in a name line, no software marker anywhere
// in the lot text, no mixed subject); an accepted "no" disagrees with the first stage, so the
// condition goes back to unknown and the caller sends the lot to the common path with documents.
// A "no" that only the unread lot documents keep from being final is a dispute as well. The dispute
// itself never excludes: a lot can be excluded after it only when the common path, reading the lot
// documents, gives a verified "no" of its own (the same outcome as for the control group). The
// first-stage note and quotes are dropped, so a later "unknown" keeps only the neutral dispute
// note. It returns whether the lot is in dispute.
//
// request carries the extended evidence of the subject path: only the subject condition is taken
// from the verdict, so other criteria never see the added lot-name fragment.
func (m *QualificationManager) verifySubject(
	ctx context.Context, facts *entities.QualificationFacts, index int, key entities.ProcurementKey,
	request qualification.ModelRequest, before entities.QualificationFacts,
) bool {

	info := m.second.Info()
	attrs := append(m.cascadeAttrs(key, facts.LotID),
		slog.String("pipeline_version", m.version), slog.String("path", "subject-second"),
		slog.String("subject_second_model", info.Model), slog.String("subject_second_reasoning", info.Reasoning),
		slog.Int("subject_second_max_tokens", int(info.MaxTokens)), slog.String("subject_second_version", info.Version),
		slog.String("first_verdict", string(entities.QualificationYes)))
	if deadline, has := ctx.Deadline(); has && time.Until(deadline) < callTimeout(info)+m.commonTimeout {
		m.log.InfoContext(ctx, "qualification subject second stage", append(attrs,
			slog.String("outcome", "skipped_budget"), slog.Duration("left", time.Until(deadline)))...)
		return false
	}
	start := time.Now()
	findings, usage, err := m.second.Verify(ctx, request)
	attrs = append(attrs, slog.String("model", usage.Model), slog.Duration("elapsed", time.Since(start)),
		slog.Any("prompt_tokens", usage.PromptTokens), slog.Any("completion_tokens", usage.CompletionTokens),
		slog.Any("cached_tokens", usage.CachedTokens), slog.Any("cost", usage.Cost),
		slog.String("generation_id", usage.GenerationID),
		slog.Any("cost_estimate", usage.CostEstimate), slog.Bool("cost_estimated", usage.CostEstimate != nil))
	check := &facts.Conditions[index]
	if err != nil || len(findings) != 1 || findings[0].Code != check.Code {
		verdict := "none"
		if err != nil {
			verdict = "error"
		}
		m.log.InfoContext(ctx, "qualification subject second stage", append(attrs,
			slog.String("verdict", verdict), slog.String("outcome", "first_stage"))...)
		return false
	}
	second := findings[0]
	trial := qualification.ApplyFindings(before, request.Evidence, findings).Conditions[index]
	rejected := qualification.SubjectNoQuoteRejection(second, request.Evidence)
	accepted := second.Verdict == entities.QualificationNo && !second.Mixed &&
		(trial.Verdict == entities.QualificationNo ||
			(trial.Verdict == entities.QualificationUnknown && qualification.SubjectNoHeldForDocuments(second, request.Evidence)))
	outcome := "first_stage"
	if accepted {
		*check = entities.QualificationCheck{
			Code: check.Code, Verdict: entities.QualificationUnknown,
			ReasonCode: entities.QualificationConflictingEvidence,
			Note:       subjectSecondDisputeNote,
		}
		outcome = "dispute"
	}
	attrs = append(attrs, markerAttrs(rejected, second, request.Evidence)...)
	m.log.InfoContext(ctx, "qualification subject second stage", append(attrs,
		slog.String("verdict", string(second.Verdict)), slog.Bool("mixed", second.Mixed),
		slog.Bool("accepted", accepted), slog.String("quote_rejected", rejected),
		slog.Bool("veto", qualification.SubjectFirstVeto(second, request.Evidence)),
		slog.String("outcome", outcome))...)
	return accepted
}

// recheckSubject sends the subject back to the common model with documents. The lot is checked
// like any other (needsModel); a "no" is not final while the lot documents are unread; the note
// is marked so that cascade results stay identifiable whatever the verdict is.
func (m *QualificationManager) recheckSubject(
	ctx context.Context, facts *entities.QualificationFacts, index int, key entities.ProcurementKey,
	common qualification.ModelRequest,
) bool {

	if !needsModel(facts.Conditions[index], *facts) {
		return true
	}
	extra := append(m.cascadeAttrs(key, facts.LotID),
		slog.String("path", "subject-first-fallback"), slog.String("criterion", entities.QualificationSoftware))
	ok := m.assessCommon(ctx, facts, index, common, extra)
	qualification.FinishSubjectFallback(&facts.Conditions[index], common.Evidence, facts.LotID)
	return ok
}

func describeUnknown(facts *entities.QualificationFacts, reason entities.QualificationReasonCode, note string) {
	for i := range facts.Conditions {
		check := &facts.Conditions[i]
		if check.Verdict == entities.QualificationUnknown && check.ReasonCode == entities.QualificationMissingEvidence {
			check.ReasonCode = reason
			check.Note += note
		}
	}
}

func qualificationCardFacts(input entities.QualificationInput) entities.QualificationFacts {
	facts := qualification.CheckCard(input.Card, time.Now())
	for _, check := range facts.Conditions {
		for i := range check.Evidence {
			check.Evidence[i].Version = input.CardVersion
			check.Evidence[i].LotID = facts.LotID
		}
	}
	return facts
}

func (m *QualificationManager) extractDocuments(
	ctx context.Context, input entities.QualificationInput, cache map[string]qualification.DocumentText,
) ([]qualification.DocumentText, bool) {

	texts := make([]qualification.DocumentText, 0, len(input.Documents))
	ok := true
	for _, file := range input.Documents {
		if file.State != qualificationDocumentReady || file.Object == nil {
			texts = append(texts, qualification.DocumentText{File: file, Limited: true})
			continue
		}
		key := file.Object.SHA256 + "\x00" + file.File.Name + "\x00" + file.Object.DownloadName
		result, found := cache[key]
		if !found {
			var err error
			result, err = m.documents.Extract(ctx, file)
			if err != nil {
				ok = false
				result.Limited = true
			}
			cache[key] = result
			m.logUsage(ctx, "qualification document usage", 0, result.Usage)
		}
		result.File = file
		texts = append(texts, result)
	}
	return texts, ok
}

func (m *QualificationManager) logUsage(
	ctx context.Context,
	message string,
	elapsed time.Duration,
	u qualification.ModelUsage,
	extra ...any,
) {

	attrs := make([]any, 0, len(extra)+11)
	attrs = append(attrs, extra...)
	attrs = append(attrs,
		slog.String("model", u.Model),
		slog.String("pipeline_version", m.version),
		slog.String("generation_id", u.GenerationID),
		slog.String("provider", u.Provider),
		slog.Duration("elapsed", elapsed),
		slog.Any("prompt_tokens", u.PromptTokens),
		slog.Any("completion_tokens", u.CompletionTokens),
		slog.Any("cached_tokens", u.CachedTokens),
		slog.Any("cache_write_tokens", u.CacheWriteTokens),
		slog.Any("cost", u.Cost),
		slog.Any("cache_discount", u.CacheDiscount),
	)
	m.log.InfoContext(ctx, message, attrs...)
}

func (m *QualificationManager) GetQualification(
	ctx context.Context, key entities.ProcurementKey,
) ([]entities.QualificationAdmission, error) {

	input, saved, err := m.store.ReadQualification(ctx, key, m.version)
	if err != nil {
		return nil, err
	}
	if input.Card.Status == entities.ProcurementStatusAwaitingOpen {
		return nil, nil
	}
	if len(saved) != 0 && !input.Card.SubmissionClosed(time.Now()) {
		results := make([]entities.QualificationAdmission, len(saved))
		for i, result := range saved {
			restored := qualification.CompleteAdmission(result)
			if input.CardVersion == "" || restored.EvaluationState == entities.QualificationEvaluationPending {
				restored = pendingQualification(input, restored)
			} else if restored.EvaluationState == "" {
				restored.EvaluationState = entities.QualificationEvaluationCurrent
			}
			results[i] = restored
		}
		return results, nil
	}
	units := qualificationInputs(input)
	results := make([]entities.QualificationAdmission, 0, len(units))
	for _, unit := range units {
		results = append(results, pendingQualification(unit, qualification.Decide(qualificationCardFacts(unit))))
	}
	return results, nil
}

func pendingQualification(
	input entities.QualificationInput, result entities.QualificationAdmission,
) entities.QualificationAdmission {

	result.NeedsReview, result.ComplexSubmission = false, false
	result.PriorityPenalty, result.ReviewReasons = 0, nil
	if input.Card.Status == entities.ProcurementStatusClosed ||
		(!input.CardChanged && input.Card.SubmissionClosed(time.Now())) {

		result.State, result.Selection = entities.QualificationExcluded, entities.QualificationNone
		result.EvaluationState = entities.QualificationEvaluationCurrent
		result.Reason = "Приём предложений закрыт."
		return result
	}
	result.EvaluationState = entities.QualificationEvaluationPending
	result.State, result.Selection = entities.QualificationReview, entities.QualificationNone
	result.Reason = "Текущая версия закупки ещё не проверена."
	reason := entities.QualificationPendingCard
	switch {
	case input.CardUnavailable:
		result.EvaluationState = entities.QualificationEvaluationCurrent
		result.Reason = "Актуальная карточка закупки недоступна на площадке."
		reason = entities.QualificationIncompleteSource
	case input.CardVersion == "":
		result.Reason = "Полная карточка закупки ещё не загружена."
	case input.CardChanged:
		result.Reason = "Карточка закупки ожидает обновления с площадки."
	case input.WaitingForImport():
		result.Reason = "Ожидается загрузка или обновление вложений закупки."
		reason = entities.QualificationPendingDocuments
	}
	for i := range result.Conditions {
		check := &result.Conditions[i]
		if check.Verdict == entities.QualificationUnknown && check.ReasonCode == entities.QualificationMissingEvidence {
			check.ReasonCode = reason
			check.Note += " " + result.Reason
		}
	}
	return result
}

func qualificationInputs(input entities.QualificationInput) []entities.QualificationInput {
	units := qualification.AdmissionLotIDs(input.Card, qualification.SeparateLots(input.Card))
	if len(units) == 1 && (len(input.Card.Lots) <= 1 || units[0] == "") {
		return []entities.QualificationInput{input}
	}
	result := make([]entities.QualificationInput, 0, len(input.Card.Lots))
	for _, lot := range input.Card.Lots {
		unit := input
		unit.Card.Lots = []entities.ProcurementLot{lot}
		unit.Card.Title, unit.Card.InitialPrice, unit.Card.Price = lot.Subject, nil, lot.Price
		unit.Card.Properties = qualification.LotProperties(input.Card.Properties)
		unit.Documents = nil
		for _, doc := range input.Documents {
			if doc.File.LotID == "" || doc.File.LotID == lot.ID {
				unit.Documents = append(unit.Documents, doc)
			}
		}
		result = append(result, unit)
	}
	return result
}
