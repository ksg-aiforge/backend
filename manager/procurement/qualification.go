package procurement

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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

const (
	pathCommon             = "common"
	pathCascadeCommon      = "cascade-common"
	qualificationNoVerdict = "none"
)

// Lease budget of the cascade. The lease is 10 minutes (work stops 20 s before it), a call takes
// about 10 s but may take as long as its timeout, and one lot can need two calls (the short one and,
// when it does not settle the subject, the common recheck with documents). So a procurement with
// more than subjectFirstMaxLots lots keeps the common path, and a lot gets the short call only while
// the short call, the second stage (when enabled) and the common assessments still to be made for
// this and the following lots (each as long as commonBudget) fit before the deadline.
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

	subject      SubjectClassifier
	second       SubjectVerifier
	commonBudget time.Duration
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

// WithCommonCallBudget sets the upper duration of one common assessment including model warm-up; it
// sizes the lease budget of the cascade.
func WithCommonCallBudget(budget time.Duration) QualificationOption {
	return func(m *QualificationManager) {
		if budget > 0 {
			m.commonBudget = budget
		}
	}
}

func NewQualificationManager(
	store storage.ProcurementQualification, documents DocumentExtractor, model QualificationModel,
	version string, log *slog.Logger, options ...QualificationOption,
) *QualificationManager {

	m := &QualificationManager{
		store: store, documents: documents, model: model, version: version, log: log,
		commonBudget: qualification.DefaultAssessmentBudget,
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
	start := time.Now()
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
	m.logAttempt(ctx, *input, decisions, start, workCtx.Err(), retryAt != nil, err)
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
	scope := subjectLotScope{ambiguous: ambiguousSubjectLots(input.Card.Lots, len(scoped))}
	if len(input.Card.Lots) > subjectFirstMaxLots {
		scope.limit = &lotsSkip{lots: len(input.Card.Lots)}
	}
	for i, unit := range scoped {
		scope.following = scoped[i+1:]
		result, retry := m.qualifyScoped(ctx, unit, texts, scope)
		decisions = append(decisions, result)
		failed = failed || retry
	}
	return decisions, failed
}

func ambiguousSubjectLots(lots []entities.ProcurementLot, units int) bool {
	if len(lots) > 1 && units == 1 {
		return true
	}
	seen := make(map[string]struct{}, len(lots))
	for _, lot := range lots {
		if _, duplicate := seen[lot.ID]; duplicate || lot.ID == "" {
			return true
		}
		seen[lot.ID] = struct{}{}
	}
	return false
}

type lotsSkip struct {
	lots   int
	logged bool
}

type subjectLotScope struct {
	ambiguous   bool
	limit       *lotsSkip
	following   []entities.QualificationInput
	unconverted bool
}

func (m *QualificationManager) qualifyScoped(
	ctx context.Context, unit entities.QualificationInput, texts map[string]qualification.DocumentText,
	scope subjectLotScope,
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
	cascade := m.subject != nil
	if skip := scope.limit; skip != nil && !skip.logged && cascade {
		skip.logged = true
		m.log.InfoContext(ctx, "qualification subject skipped",
			append(m.cascadeAttrs(unit.Key, ""), slog.String("reason", "lots"), slog.Int("lots", skip.lots),
				slog.Int("limit", subjectFirstMaxLots), slog.String("path", pathCascadeCommon))...)
	}
	docs, ok := m.extractDocuments(ctx, unit, texts)
	if cascade && scope.limit == nil && !scope.ambiguous {
		scope.unconverted = hasUnconvertedDocuments(scope.following, texts)
	}
	evidence := qualification.BuildEvidence(unit, docs)
	if !evidence.Complete {
		describeUnknown(&facts, entities.QualificationIncompleteSource,
			" Часть источников недоступна или прочитана не полностью.")
	}
	modelOK := m.assessEvidence(ctx, &facts, evidence, unit, scope, cascade)
	return qualification.Decide(facts), !ok || !modelOK
}

func (m *QualificationManager) assessEvidence(
	ctx context.Context, facts *entities.QualificationFacts, evidence qualification.EvidenceSet,
	unit entities.QualificationInput, scope subjectLotScope, cascade bool,
) bool {

	key := unit.Key
	*facts = qualification.ApplyFindings(*facts, evidence, nil)
	if m.model == nil || (!cascade && len(evidence.Fragments) == 0) {
		return true
	}
	ok := true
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
		if cascade && check.Code == entities.QualificationSoftware {
			ok = m.assessCascadeSubject(ctx, facts, i, unit, request, scope) && ok
			continue
		}
		if len(evidence.Fragments) == 0 {
			continue
		}
		path := pathCommon
		if cascade {
			path = pathCascadeCommon
		}
		ok = m.assessCommon(ctx, facts, i, request, append(m.cascadeAttrs(key, facts.LotID),
			slog.String("path", path), slog.String("criterion", check.Code))) && ok
	}
	return ok
}

func (m *QualificationManager) assessCascadeSubject(
	ctx context.Context, facts *entities.QualificationFacts, index int, unit entities.QualificationInput,
	request qualification.ModelRequest, scope subjectLotScope,
) bool {

	shortRequest := request
	shortRequest.Evidence = qualification.SubjectEvidence(request.Evidence, unit.Card, unit.CardVersion)
	switch {
	case scope.limit != nil:
	case scope.ambiguous:
		m.logSubjectSkip(ctx, unit.Key, facts.LotID, "ambiguous_lot")
	default:
		if handled, ok := m.trySubject(ctx, facts, index, unit.Key, shortRequest, request, scope); handled {
			return ok
		}
	}
	if len(request.Evidence.Fragments) == 0 {
		return true
	}
	attrs := append(m.cascadeAttrs(unit.Key, facts.LotID),
		slog.String("path", pathCascadeCommon),
		slog.String("criterion", entities.QualificationSoftware))
	ok := m.assessCommon(ctx, facts, index, request, attrs)
	check := &facts.Conditions[index]
	if qualification.GuardCanarySubjectNo(check, shortRequest.Evidence, facts.LotID, scope.ambiguous) {
		m.markSubjectPath(check, entities.QualificationSubjectCanaryCommon)
	}
	return ok
}

func (m *QualificationManager) logSubjectSkip(
	ctx context.Context, key entities.ProcurementKey, lot, reason string, extra ...any,
) {

	attrs := append(m.cascadeAttrs(key, lot), slog.String("reason", reason),
		slog.String("path", pathCascadeCommon))
	m.log.InfoContext(ctx, "qualification subject skipped", append(attrs, extra...)...)
}

func needsModel(check entities.QualificationCheck, facts entities.QualificationFacts) bool {
	return check.Verdict == entities.QualificationUnknown && !check.Conflict &&
		(check.Code != entities.QualificationNMC || !facts.PriceAbsent) &&
		(check.Code != entities.QualificationSoftware || !facts.MixedSubject)
}

// trySubject runs the short call for a cascade lot when the lot has text to read and the lease
// budget allows; otherwise it reports false and the lot takes the common path.
func (m *QualificationManager) trySubject(
	ctx context.Context, facts *entities.QualificationFacts, index int, key entities.ProcurementKey,
	short, common qualification.ModelRequest, scope subjectLotScope,
) (bool, bool) {

	if !qualification.HasSubjectText(short.Evidence, facts.LotID) {
		m.logSubjectSkip(ctx, key, facts.LotID, "no_subject_text")
		return false, false
	}
	if deadline, has := ctx.Deadline(); has && !m.subjectFits(time.Until(deadline), *facts, index, scope) {
		m.logSubjectSkip(ctx, key, facts.LotID, "budget", slog.Duration("left", time.Until(deadline)))
		return false, false
	}
	return true, m.assessSubject(ctx, facts, index, key, short, common)
}

func (m *QualificationManager) subjectFits(
	left time.Duration, facts entities.QualificationFacts, index int, scope subjectLotScope,
) bool {

	// The short call and the second stage (when enabled) are made once for this lot; every common
	// assessment still to be made is counted below.
	reserved := callTimeout(m.subject.Info())
	if m.second != nil {
		reserved += callTimeout(m.second.Info())
	}
	if scope.unconverted || left <= reserved {
		return false
	}
	// Four criteria per unprepared unit are the upper bound, including its common subject call.
	commonCalls := len(facts.Conditions) * len(scope.following)
	for _, check := range facts.Conditions[index:] {
		if needsModel(check, facts) {
			commonCalls++
		}
	}
	return time.Duration(commonCalls) <= (left-reserved-1)/m.commonBudget
}

func hasUnconvertedDocuments(
	following []entities.QualificationInput, texts map[string]qualification.DocumentText,
) bool {

	for _, unit := range following {
		for _, file := range unit.Documents {
			if file.State == qualificationDocumentReady && file.Object != nil {
				if _, cached := texts[qualificationDocumentKey(file)]; !cached {
					return true
				}
			}
		}
	}
	return false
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

func (m *QualificationManager) logAttempt(
	ctx context.Context, input entities.QualificationInput, decisions []entities.QualificationAdmission,
	start time.Time, workErr error, retry bool, saveErr error,
) {

	outcome := "saved"
	switch {
	case errors.Is(saveErr, storage.ErrStaleQualification):
		outcome = "stale"
	case saveErr != nil:
		outcome = "save_error"
	case retry:
		outcome = "retry"
	}
	modelError := errors.Is(workErr, context.DeadlineExceeded) || slices.ContainsFunc(
		decisions, func(admission entities.QualificationAdmission) bool {
			return slices.ContainsFunc(admission.Conditions, func(check entities.QualificationCheck) bool {
				return check.ReasonCode == entities.QualificationModelError
			})
		})
	attrs := append(m.cascadeAttrs(input.Key, ""), slog.String("pipeline_version", m.version),
		slog.Int("attempt", input.Attempts), slog.String("outcome", outcome),
		slog.Duration("elapsed", time.Since(start)), slog.Bool("model_error", modelError),
		slog.Bool("lease_expired", !time.Now().Before(input.LeaseUntil)))
	m.log.InfoContext(ctx, "qualification attempt", attrs...)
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
		m.markSubjectPath(check, entities.QualificationSubjectFirst)
		m.log.InfoContext(ctx, "qualification subject usage", append(attrs, slog.String("verdict", "error"))...)
		return false
	}
	if len(findings) != 1 || findings[0].Code != check.Code {
		m.log.InfoContext(ctx, "qualification subject usage",
			append(attrs, slog.String("verdict", qualificationNoVerdict), slog.Bool("fallback", true))...)
		m.markSubjectPath(check, entities.QualificationSubjectFirst)
		return m.recheckSubject(ctx, facts, index, key, common, request.Evidence)
	}
	finding := findings[0]
	// The extended evidence (with the lot name) serves the subject only: take just that condition so
	// that the price, submission and SMB checks never see the added fragment.
	applied := qualification.ApplyFindings(*facts, request.Evidence, findings)
	facts.Conditions[index] = applied.Conditions[index]
	m.markSubjectPath(&facts.Conditions[index], entities.QualificationSubjectFirst)
	after := facts.Conditions[index]
	// Anything the short text did not settle (unknown, mixed, rejected quote, veto, unread
	// documents) goes back to the common path with documents, as the rollout decision says.
	fallback := after.Verdict == entities.QualificationUnknown && !after.Conflict
	if fallback {
		if reason := qualification.SubjectQuoteRejection(finding, request.Evidence); reason != "" {
			attrs = append(attrs, slog.String("quote_rejected", reason))
			attrs = append(attrs, markerAttrs(reason, finding, request.Evidence)...)
		}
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
		return m.recheckSubject(ctx, facts, index, key, common, request.Evidence)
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
	if deadline, has := ctx.Deadline(); has && time.Until(deadline) < callTimeout(info)+m.commonBudget {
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
		verdict := qualificationNoVerdict
		if err != nil {
			verdict = "error"
		}
		m.log.InfoContext(ctx, "qualification subject second stage", append(attrs,
			slog.String("verdict", verdict), slog.String("outcome", "first_stage"))...)
		return false
	}
	second := findings[0]
	trial := qualification.ApplyFindings(before, request.Evidence, findings).Conditions[index]
	rejected := qualification.SubjectQuoteRejection(second, request.Evidence)
	accepted := second.Verdict == entities.QualificationNo && !second.Mixed &&
		(trial.Verdict == entities.QualificationNo ||
			(trial.Verdict == entities.QualificationUnknown && qualification.SubjectNoHeldForDocuments(second, request.Evidence)))
	outcome := "first_stage"
	if accepted {
		*check = entities.QualificationCheck{
			Code: check.Code, Verdict: entities.QualificationUnknown,
			ReasonCode: entities.QualificationConflictingEvidence,
			Note:       subjectSecondDisputeNote,
			// the dispute keeps the cascade marks: a lot without fragments for the common path
			// leaves recheckSubject early and would otherwise stay unmarked
			Path: check.Path, SubjectVersion: check.SubjectVersion,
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

func (m *QualificationManager) markSubjectPath(
	check *entities.QualificationCheck,
	path entities.QualificationSubjectPath,
) {

	check.Path, check.SubjectVersion = path, m.subject.Info().Version
}

// recheckSubject sends the subject back to the common model with documents. The lot is checked
// like any other (needsModel); a "no" is not final while the lot documents are unread; the note
// is marked so that cascade results stay identifiable whatever the verdict is.
func (m *QualificationManager) recheckSubject(
	ctx context.Context, facts *entities.QualificationFacts, index int, key entities.ProcurementKey,
	common qualification.ModelRequest, subjectEvidence qualification.EvidenceSet,
) bool {

	if len(common.Evidence.Fragments) == 0 || !needsModel(facts.Conditions[index], *facts) {
		return true
	}
	extra := append(m.cascadeAttrs(key, facts.LotID),
		slog.String("path", "subject-first-fallback"), slog.String("criterion", entities.QualificationSoftware))
	ok := m.assessCommon(ctx, facts, index, common, extra)
	qualification.GuardCanarySubjectNo(&facts.Conditions[index], subjectEvidence, facts.LotID, false)
	qualification.FinishSubjectFallback(&facts.Conditions[index])
	m.markSubjectPath(&facts.Conditions[index], entities.QualificationSubjectFallback)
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
		key := qualificationDocumentKey(file)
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

func qualificationDocumentKey(file entities.QualificationDocument) string {
	return file.Object.SHA256 + "\x00" + file.File.Name + "\x00" + file.Object.DownloadName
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
