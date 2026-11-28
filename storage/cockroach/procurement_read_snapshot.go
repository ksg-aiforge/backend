package cockroach

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
)

const qualificationDocumentMissing = "missing"

type tenderListSnapshot struct {
	Card           entities.ProcurementCard `json:"card"`
	ContractFormat string                   `json:"contractFormat"`
	SeparateLots   bool                     `json:"separateLots"`
	Documents      []tenderListDocument     `json:"documents"`
	TechSpecLots   []string                 `json:"techSpecLots"`
}

type tenderListDocument struct {
	Key   string `json:"key"`
	LotID string `json:"lotId,omitempty"`
	Name  string `json:"name"`
}

func newTenderListSnapshot(card entities.ProcurementCard) tenderListSnapshot {
	return newTenderListSnapshotWithDocuments(card, nil)
}

func newTenderListSnapshotWithDocuments(
	card entities.ProcurementCard,
	exactDocuments []entities.QualificationDocument,
) tenderListSnapshot {

	compact := card
	compact.Files = nil
	compact.Properties = nil
	compact.Raw = nil
	compact.Lots = slices.Clone(card.Lots)
	for i := range compact.Lots {
		compact.Lots[i].Items = nil
		compact.Lots[i].DeliveryPlaces = nil
	}
	snapshotDocuments := make([]tenderListDocument, 0, len(card.Files))
	for _, file := range card.Files {
		snapshotDocuments = append(snapshotDocuments, tenderListDocument{
			Key: fingerprint([]byte(procurementFileID(file))), LotID: file.LotID, Name: file.Name,
		})
	}
	return tenderListSnapshot{
		Card: compact, ContractFormat: qualification.ContractFormat(card.Properties),
		SeparateLots: qualification.SeparateLots(card), Documents: snapshotDocuments,
		TechSpecLots: tenderListTechSpecLots(card, exactDocuments),
	}
}

func tenderListTechSpecLots(
	card entities.ProcurementCard,
	documents []entities.QualificationDocument,
) []string {

	if documents == nil {
		documents = make([]entities.QualificationDocument, 0, len(card.Files))
		for _, file := range card.Files {
			documents = append(documents, entities.QualificationDocument{
				File: file, State: qualificationDocumentMissing,
			})
		}
	}
	if value := qualification.HasTechSpec(card, documents, ""); value != nil && *value {
		return []string{""}
	}
	lots := make([]string, 0)
	for _, lot := range card.Lots {
		if lot.ID == "" {
			continue
		}
		if value := qualification.HasTechSpec(card, documents, lot.ID); value != nil && *value {
			lots = append(lots, lot.ID)
		}
	}
	return lots
}

func encodeTenderListSnapshot(card entities.ProcurementCard) ([]byte, error) {
	data, err := json.Marshal(newTenderListSnapshot(card))
	if err != nil {
		return nil, fmt.Errorf("encoding tender list snapshot: %w", err)
	}
	return data, nil
}

func (s *Storage) saveTenderListSnapshot(
	ctx context.Context,
	key entities.ProcurementKey,
	card entities.ProcurementCard,
	documents []entities.QualificationDocument,
) error {

	if err := s.writeTenderListSnapshot(ctx, key, card, documents); err != nil {
		return err
	}
	return s.refreshTenderListProjection(ctx, key)
}

func (s *Storage) writeTenderListSnapshot(
	ctx context.Context,
	key entities.ProcurementKey,
	card entities.ProcurementCard,
	documents []entities.QualificationDocument,
) error {

	data, err := json.Marshal(newTenderListSnapshotWithDocuments(card, documents))
	if err != nil {
		return fmt.Errorf("encoding exact tender list snapshot: %w", err)
	}
	_, err = s.connection(ctx).ExecContext(ctx, `
		UPDATE procurement SET qualification_summary =
			coalesce(qualification_summary, jsonb_build_object('observed', summary, 'fingerprint', summary)) ||
			jsonb_build_object('read', $3::JSONB)
		WHERE (source,external_id)=($1,$2) AND qualification_summary->'read' IS DISTINCT FROM $3::JSONB
	`, key.Source, key.ExternalID, string(data))
	if err != nil {
		return fmt.Errorf("saving tender list snapshot: %w", err)
	}
	return s.writeTenderListUnits(ctx, key, card, documents)
}
