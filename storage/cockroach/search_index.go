package cockroach

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func (s *Storage) BeginIndex(ctx context.Context, name, attempt string, until time.Time) error {
	r, err := s.connection(ctx).ExecContext(ctx, `INSERT INTO catalog_search_index (name,attempt,lease_until)
 VALUES ($1,$2,$3) ON CONFLICT(name) DO UPDATE SET attempt=$2,lease_until=$3,generation='',document_count=0,completed_at=NULL
 WHERE catalog_search_index.lease_until <= now()`, name, attempt, until)
	if err != nil {
		return fmt.Errorf("claiming index build: %w", err)
	}
	n, err := r.RowsAffected()
	if err == nil && n == 0 {
		return errors.New("index build already active")
	}
	return err
}
func (s *Storage) FinishIndex(ctx context.Context, name, attempt, generation string, count int64) error {
	r, err := s.connection(ctx).ExecContext(ctx, `UPDATE catalog_search_index SET generation=$3,document_count=$4,
 completed_at=CASE WHEN $3='' THEN NULL ELSE now() END, lease_until=now()
 WHERE name=$1 AND attempt=$2 AND lease_until>now()`, name, attempt, generation, count)
	if err != nil {
		return fmt.Errorf("finishing index build: %w", err)
	}
	n, err := r.RowsAffected()
	if err == nil && n == 0 {
		return errors.New("index build lease lost")
	}
	return err
}
func (s *Storage) IndexGeneration(ctx context.Context, name string) (string, error) {
	var v string
	err := s.connection(ctx).
		GetContext(ctx, &v, `SELECT generation FROM catalog_search_index WHERE name=$1 AND completed_at IS NOT NULL AND document_count>0`, name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}
func (s *Storage) CatalogByIDs(ctx context.Context, ids []int64) ([]entities.CatalogProduct, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []catalogProductRow
	err := s.connection(ctx).
		SelectContext(ctx, &rows, `SELECT product_id,url,vendor_slug,vendor,sku,name,type,category1,category2,price::STRING AS price,has_vat,vat_percent,min_quantity,description,params,images,raw_key,parser_version,fetched_at,removed_at FROM catalog_products WHERE removed_at IS NULL AND product_id=ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	byID := map[int64]entities.CatalogProduct{}
	for _, r := range rows {
		p, e := r.product()
		if e != nil {
			return nil, e
		}
		byID[p.ProductID] = p
	}
	out := make([]entities.CatalogProduct, 0, len(rows))
	for _, id := range ids {
		if p, ok := byID[id]; ok {
			out = append(out, p)
		}
	}
	return out, nil
}
