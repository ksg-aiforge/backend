package cockroach

import (
	"context"
	"fmt"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func (s *Storage) InsertTenderComment(
	ctx context.Context, key entities.TenderListPageKey, text, author string,
) error {

	_, err := s.connection(ctx).ExecContext(ctx, `
		INSERT INTO tender_feed (source, external_id, lot, text, author_name)
		VALUES ($1, $2, $3, $4, $5)
	`, key.Source, key.ExternalID, key.Lot, text, author)
	if err != nil {
		return fmt.Errorf("inserting tender comment: %w", err)
	}
	return nil
}

func (s *Storage) ListTenderComments(
	ctx context.Context, key entities.TenderListPageKey,
) ([]entities.TenderComment, error) {

	var rows []struct {
		ID         string    `db:"id"`
		AuthorName string    `db:"author_name"`
		CreatedAt  time.Time `db:"created_at"`
		Text       string    `db:"text"`
	}
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		SELECT id::STRING AS id, author_name, created_at, text
		FROM tender_feed
		WHERE source = $1 AND external_id = $2 AND lot = $3
		ORDER BY created_at, id
	`, key.Source, key.ExternalID, key.Lot)
	if err != nil {
		return nil, fmt.Errorf("reading tender comments: %w", err)
	}
	comments := make([]entities.TenderComment, len(rows))
	for i, row := range rows {
		comments[i] = entities.TenderComment(row)
	}
	return comments, nil
}

func (s *Storage) CountTenderComments(
	ctx context.Context, keys []entities.TenderListPageKey,
) (map[entities.TenderListPageKey]int, error) {

	if len(keys) == 0 {
		return map[entities.TenderListPageKey]int{}, nil
	}
	sources := make([]string, len(keys))
	externalIDs := make([]string, len(keys))
	lots := make([]string, len(keys))
	for i, key := range keys {
		sources[i], externalIDs[i], lots[i] = key.Source, key.ExternalID, key.Lot
	}
	var rows []struct {
		Source     string `db:"source"`
		ExternalID string `db:"external_id"`
		Lot        string `db:"lot"`
		Count      int    `db:"count"`
	}
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		SELECT source, external_id, lot, count(*) AS count
		FROM unnest($1::STRING[], $2::STRING[], $3::STRING[]) AS k(source, external_id, lot)
		JOIN tender_feed USING (source, external_id, lot)
		GROUP BY source, external_id, lot
	`, sources, externalIDs, lots)
	if err != nil {
		return nil, fmt.Errorf("counting tender comments: %w", err)
	}
	counts := make(map[entities.TenderListPageKey]int, len(rows))
	for _, row := range rows {
		key := entities.TenderListPageKey{
			ProcurementKey: entities.ProcurementKey{Source: row.Source, ExternalID: row.ExternalID},
			Lot:            row.Lot,
		}
		counts[key] = row.Count
	}
	return counts, nil
}
