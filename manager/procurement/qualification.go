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

type DocumentExtractor interface {
	Extract(context.Context, entities.QualificationDocument) (qualification.DocumentText, error)
}

type QualificationModel interface {
	Assess(context.Context, qualification.ModelRequest) ([]qualification.ModelFinding, qualification.ModelUsage, error)
}

type QualificationManager struct {
	store     storage.ProcurementQualification
	documents DocumentExtractor
	model     QualificationModel
	version   string
	log       *slog.Logger
}

func NewQualificationManager(
	store storage.ProcurementQualification, documents DocumentExtractor, model QualificationModel,
	version string, log *slog.Logger,
) *QualificationManager {
	return &QualificationManager{store: store, documents: documents, model: model, version: version, log: log}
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
	for _, unit := range scoped {
		facts := qualification.CheckCard(unit.Card, time.Now())
		initial := qualification.Decide(facts)
		if unit.CardVersion == "" || unit.Card.Status != entities.ProcurementStatusOpen || facts.StatusConflict ||
			initial.State == entities.QualificationExcluded || initial.State == entities.QualificationAdmitted {
			decisions = append(decisions, withPendingCard(unit, initial))
			continue
		}

		docs, ok := m.extractDocuments(ctx, unit, texts)
		failed = failed || !ok
		evidence := qualification.BuildEvidence(unit, docs)
		var criteria []string
		for _, check := range facts.Conditions {
			if check.Verdict == entities.QualificationUnknown {
				criteria = append(criteria, check.Code)
			}
		}
		facts.EvidenceComplete = evidence.Complete
		if len(criteria) > 0 && len(evidence.Fragments) > 0 {
			start := time.Now()
			findings, usage, err := m.model.Assess(ctx, qualification.ModelRequest{
				Evidence: evidence, Criteria: criteria, LotID: facts.LotID,
			})
			m.logUsage(ctx, "qualification model usage", time.Since(start), usage)
			if err != nil {
				failed = true
				for i, check := range facts.Conditions {
					if check.Verdict == entities.QualificationUnknown {
						facts.Conditions[i].Note += " Модель не смогла проверить условие."
					}
				}
			} else {
				facts = qualification.ApplyFindings(facts, evidence, findings)
			}
		}
		if !evidence.Complete {
			for i, check := range facts.Conditions {
				if check.Verdict == entities.QualificationUnknown {
					facts.Conditions[i].Note += " Часть источников недоступна или прочитана не полностью."
				}
			}
		}
		decisions = append(decisions, qualification.Decide(facts))
	}
	return decisions, failed
}

func (m *QualificationManager) extractDocuments(
	ctx context.Context, input entities.QualificationInput, cache map[string]qualification.DocumentText,
) ([]qualification.DocumentText, bool) {
	texts := make([]qualification.DocumentText, 0, len(input.Documents))
	ok := true
	for _, file := range input.Documents {
		if file.State != "ready" || file.Object == nil {
			texts = append(texts, qualification.DocumentText{File: file, Limited: true})
			continue
		}
		key := file.Object.SHA256 + "\x00" + file.File.Name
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

func (m *QualificationManager) logUsage(ctx context.Context, message string, elapsed time.Duration, u qualification.ModelUsage) {
	m.log.InfoContext(ctx, message,
		slog.String("model", qualification.ModelID), slog.String("pipeline_version", m.version),
		slog.String("generation_id", u.GenerationID), slog.String("provider", u.Provider),
		slog.Duration("elapsed", elapsed), slog.Any("prompt_tokens", u.PromptTokens),
		slog.Any("completion_tokens", u.CompletionTokens), slog.Any("cached_tokens", u.CachedTokens),
		slog.Any("cache_write_tokens", u.CacheWriteTokens), slog.Any("cost", u.Cost), slog.Any("cache_discount", u.CacheDiscount))
}

func (m *QualificationManager) GetQualification(
	ctx context.Context, key entities.ProcurementKey,
) ([]entities.QualificationAdmission, error) {
	input, saved, err := m.store.ReadQualification(ctx, key, m.version)
	if err != nil || len(saved) > 0 {
		return saved, err
	}
	units := qualificationInputs(input)
	results := make([]entities.QualificationAdmission, 0, len(units))
	for _, unit := range units {
		result := qualification.Decide(qualification.CheckCard(unit.Card, time.Now()))
		if result.State == entities.QualificationAdmitted {
			result.State, result.Selection = entities.QualificationReview, entities.QualificationNone
			result.Reason = "Текущая версия закупки ещё не проверена."
		}
		results = append(results, withPendingCard(unit, result))
	}
	return results, nil
}

func withPendingCard(input entities.QualificationInput, result entities.QualificationAdmission) entities.QualificationAdmission {
	if input.CardVersion == "" && input.Card.Status == entities.ProcurementStatusOpen &&
		result.State != entities.QualificationExcluded {
		result.State, result.Selection = entities.QualificationReview, entities.QualificationNone
		result.Reason = "Полная карточка закупки ещё не загружена. " + result.Reason
	}
	return result
}

func qualificationInputs(input entities.QualificationInput) []entities.QualificationInput {
	if len(input.Card.Lots) <= 1 || input.Card.Properties["lotSubmission"] != "separate" {
		return []entities.QualificationInput{input}
	}
	result := make([]entities.QualificationInput, 0, len(input.Card.Lots))
	for _, lot := range input.Card.Lots {
		unit := input
		unit.Card.Lots = []entities.ProcurementLot{lot}
		unit.Card.Title, unit.Card.InitialPrice = lot.Subject, nil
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
