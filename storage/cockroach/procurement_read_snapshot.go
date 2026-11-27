package cockroach

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
)

type tenderListSnapshot struct {
	Card           entities.ProcurementCard `json:"card"`
	ContractFormat string                   `json:"contractFormat"`
	SeparateLots   bool                     `json:"separateLots"`
	Documents      []tenderListDocument     `json:"documents"`
}

type tenderListDocument struct {
	Key   string `json:"key"`
	LotID string `json:"lotId,omitempty"`
	Name  string `json:"name"`
}

func newTenderListSnapshot(card entities.ProcurementCard) tenderListSnapshot {
	compact := card
	compact.Files = nil
	compact.Properties = nil
	compact.Raw = nil
	compact.Lots = slices.Clone(card.Lots)
	for i := range compact.Lots {
		compact.Lots[i].Items = nil
		compact.Lots[i].DeliveryPlaces = nil
	}
	documents := make([]tenderListDocument, 0, len(card.Files))
	for _, file := range card.Files {
		documents = append(documents, tenderListDocument{
			Key: fingerprint([]byte(procurementFileID(file))), LotID: file.LotID, Name: file.Name,
		})
	}
	return tenderListSnapshot{
		Card: compact, ContractFormat: qualification.ContractFormat(card.Properties),
		SeparateLots: qualification.SeparateLots(card), Documents: documents,
	}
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
) error {

	data, err := encodeTenderListSnapshot(card)
	if err != nil {
		return err
	}
	_, err = s.connection(ctx).ExecContext(ctx, `
		UPDATE procurement SET qualification_summary =
			coalesce(qualification_summary, jsonb_build_object('observed', summary, 'fingerprint', summary)) ||
			jsonb_build_object('read', $3::JSONB)
		WHERE (source,external_id)=($1,$2)
	`, key.Source, key.ExternalID, string(data))
	if err != nil {
		return fmt.Errorf("saving tender list snapshot: %w", err)
	}
	return nil
}
