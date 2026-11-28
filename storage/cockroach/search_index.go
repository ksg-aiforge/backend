package cockroach

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	procurementmatching "git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
)

func (s *Storage) BeginIndex(ctx context.Context, name, attempt string, until time.Time) error {
	return s.RunInTx(ctx, func(ctx context.Context) error {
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
		if err != nil {
			return err
		}
		return s.updateTenderListMatchingScope(ctx, name, "")
	})
}
func (s *Storage) FinishIndex(ctx context.Context, name, attempt, generation string, count int64) error {
	return s.RunInTx(ctx, func(ctx context.Context) error {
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
		if err != nil {
			return err
		}
		return s.updateTenderListMatchingScope(ctx, name, generation)
	})
}

func (s *Storage) updateTenderListMatchingScope(ctx context.Context, index, generation string) error {
	db := s.connection(ctx)
	var settings tenderListProjectionSettings
	err := db.GetContext(ctx, &settings, `
		SELECT fingerprint,qualification_version,index_name,matching_pipeline,matching_scope,prepared
		FROM procurement_list_projection WHERE singleton AND index_name=$1
	`, index)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading tender list matching settings: %w", err)
	}
	scope := ""
	if generation != "" && settings.MatchingPipeline != "" && settings.QualificationVersion != "" {
		scope = procurementmatching.Digest(
			settings.MatchingPipeline, settings.QualificationVersion, generation,
		)
	}
	if settings.MatchingScope == scope {
		return nil
	}
	fingerprint := tenderListSettingsFingerprint(settings.QualificationVersion, scope)
	if _, err = db.ExecContext(ctx, `
		UPDATE procurement_list_projection SET matching_scope=$1,fingerprint=$2,updated_at=now()
		WHERE singleton
	`, scope, fingerprint); err != nil {
		return fmt.Errorf("updating tender list matching settings: %w", err)
	}
	if _, err = db.ExecContext(ctx, `
		UPDATE procurement_list_unit SET match_input_version=NULL,payment_kind=$1,payment_days=NULL,
			required_delivery_days=NULL,offer_validity_days=NULL,payment_terms=NULL,vendor_product_ids='{}',
			list_payment_risk=3,list_vendor_risk=1,list_vendors='{}',list_vendor_sort=NULL,
			list_score=CASE WHEN list_public_status='new' AND admission_state='admitted' THEN
				(CASE WHEN contract_format='by_invoice' THEN 1 ELSE 0 END +
				 CASE WHEN has_tech_spec=false THEN 1 ELSE 0 END) END,
			list_queue_score=-coalesce(CASE WHEN list_public_status='new' AND admission_state='admitted' THEN
				(CASE WHEN contract_format='by_invoice' THEN 1 ELSE 0 END +
				 CASE WHEN has_tech_spec=false THEN 1 ELSE 0 END) END,-1),
			list_settings_fingerprint=$2
		WHERE match_input_version IS NOT NULL OR cardinality(vendor_product_ids)>0
		   OR payment_kind<>$1 OR payment_days IS NOT NULL OR required_delivery_days IS NOT NULL
		   OR offer_validity_days IS NOT NULL OR payment_terms IS NOT NULL
	`, tenderListUnknownPayment, fingerprint); err != nil {
		return fmt.Errorf("invalidating tender list matching projection: %w", err)
	}
	settings.MatchingScope = scope
	return s.refreshTenderProductsForScope(ctx, settings)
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
