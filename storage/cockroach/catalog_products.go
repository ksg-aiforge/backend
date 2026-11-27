package cockroach

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

type catalogParamJSON struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type catalogProductRow struct {
	ProductID     int64      `db:"product_id"`
	URL           string     `db:"url"`
	VendorSlug    string     `db:"vendor_slug"`
	Vendor        string     `db:"vendor"`
	SKU           string     `db:"sku"`
	Name          string     `db:"name"`
	Type          string     `db:"type"`
	Category1     string     `db:"category1"`
	Category2     string     `db:"category2"`
	Price         *string    `db:"price"`
	HasVAT        *bool      `db:"has_vat"`
	VATPercent    *int       `db:"vat_percent"`
	MinQuantity   int        `db:"min_quantity"`
	Description   string     `db:"description"`
	Params        []byte     `db:"params"`
	Images        []byte     `db:"images"`
	RawKey        string     `db:"raw_key"`
	ParserVersion int        `db:"parser_version"`
	FetchedAt     time.Time  `db:"fetched_at"`
	RemovedAt     *time.Time `db:"removed_at"`
}

func (r catalogProductRow) product() (entities.CatalogProduct, error) {
	product := entities.CatalogProduct{
		ProductID: r.ProductID, URL: r.URL, VendorSlug: r.VendorSlug, Vendor: r.Vendor, SKU: r.SKU, Name: r.Name,
		Type: r.Type, Category1: r.Category1, Category2: r.Category2, Price: r.Price, HasVAT: r.HasVAT,
		VATPercent: r.VATPercent, MinQuantity: r.MinQuantity, Description: r.Description, RawKey: r.RawKey,
		ParserVersion: r.ParserVersion, FetchedAt: r.FetchedAt.UTC(), RemovedAt: r.RemovedAt,
	}

	var params []catalogParamJSON
	if err := json.Unmarshal(r.Params, &params); err != nil {
		return entities.CatalogProduct{}, fmt.Errorf("decoding catalog params of %d: %w", r.ProductID, err)
	}
	for _, param := range params {
		product.Params = append(product.Params, entities.CatalogParam{Name: param.Name, Value: param.Value})
	}
	if err := json.Unmarshal(r.Images, &product.Images); err != nil {
		return entities.CatalogProduct{}, fmt.Errorf("decoding catalog images of %d: %w", r.ProductID, err)
	}

	return product, nil
}

func (s *Storage) Complete(ctx context.Context, claim entities.CatalogClaim, product entities.CatalogProduct) error {
	if product.ProductID == 0 {
		return fmt.Errorf("completing catalog work %s: empty product id", claim.URL)
	}

	return s.RunInTx(ctx, func(ctx context.Context) error {
		db := s.connection(ctx)
		result, err := db.ExecContext(ctx, `
			DELETE FROM catalog_work WHERE url = $1 AND lease_token = $2 AND lease_until > now()
		`, claim.URL, claim.Token)
		if err = requireLease(result, err, "finishing catalog work"); err != nil {
			return err
		}

		if product.URL == "" {
			product.URL = claim.URL
		}
		if product.FetchedAt.IsZero() {
			product.FetchedAt = time.Now().UTC()
		}
		if product.RemovedAt != nil {
			return s.markRemoved(ctx, product)
		}

		return s.upsertProduct(ctx, product)
	})
}

// markRemoved keeps the stored fields of a known product and creates an empty row for an unknown one.
func (s *Storage) markRemoved(ctx context.Context, product entities.CatalogProduct) error {
	previous, present, err := s.currentTenderListVendor(ctx, product.ProductID)
	if err != nil {
		return err
	}
	_, err = s.connection(ctx).ExecContext(ctx, `
		INSERT INTO catalog_products (product_id, url, fetched_at, removed_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (product_id) DO UPDATE SET fetched_at = excluded.fetched_at, removed_at = excluded.removed_at
	`, product.ProductID, product.URL, product.FetchedAt, product.RemovedAt)
	if err != nil {
		return fmt.Errorf("marking catalog product %d removed: %w", product.ProductID, err)
	}
	if !present || previous == "" {
		return nil
	}
	return s.refreshTenderListProjectionsForProduct(ctx, product.ProductID)
}

func (s *Storage) upsertProduct(ctx context.Context, product entities.CatalogProduct) error {
	previous, present, err := s.currentTenderListVendor(ctx, product.ProductID)
	if err != nil {
		return err
	}
	params := make([]catalogParamJSON, 0, len(product.Params))
	for _, param := range product.Params {
		params = append(params, catalogParamJSON(param))
	}
	paramsJSON, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("encoding catalog params: %w", err)
	}
	images := product.Images
	if images == nil {
		images = []string{}
	}
	imagesJSON, err := json.Marshal(images)
	if err != nil {
		return fmt.Errorf("encoding catalog images: %w", err)
	}

	_, err = s.connection(ctx).ExecContext(ctx, `
		UPSERT INTO catalog_products (
			product_id, url, vendor_slug, vendor, sku, name, type, category1, category2, price, has_vat,
			vat_percent, min_quantity, description, params, images, raw_key, parser_version, fetched_at, removed_at
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8, $9, $10::STRING::DECIMAL, $11, $12, $13, $14, $15::JSONB, $16::JSONB,
			$17, $18, $19, NULL
		)
	`, product.ProductID, product.URL, product.VendorSlug, product.Vendor, product.SKU, product.Name, product.Type,
		product.Category1, product.Category2, product.Price, product.HasVAT, product.VATPercent, product.MinQuantity,
		product.Description, string(paramsJSON), string(imagesJSON), product.RawKey, product.ParserVersion,
		product.FetchedAt)
	if err != nil {
		return fmt.Errorf("storing catalog product %d: %w", product.ProductID, err)
	}
	if !present || previous == publicTenderListVendor(product.VendorSlug) {
		return nil
	}
	return s.refreshTenderListProjectionsForProduct(ctx, product.ProductID)
}

func (s *Storage) currentTenderListVendor(ctx context.Context, productID int64) (string, bool, error) {
	var row struct {
		VendorSlug string     `db:"vendor_slug"`
		RemovedAt  *time.Time `db:"removed_at"`
	}
	err := s.connection(ctx).GetContext(ctx, &row, `
		SELECT vendor_slug,removed_at FROM catalog_products WHERE product_id=$1
	`, productID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("reading catalog product %d vendor: %w", productID, err)
	}
	if row.RemovedAt != nil {
		return "", true, nil
	}
	return publicTenderListVendor(row.VendorSlug), true, nil
}

func publicTenderListVendor(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if _, ok := tenderListKnownVendors[value]; ok {
		return value
	}
	return "other"
}

func (s *Storage) refreshTenderListProjectionsForProduct(ctx context.Context, productID int64) error {
	var keys []qualificationKey
	if err := s.connection(ctx).SelectContext(ctx, &keys, `
		SELECT DISTINCT source,external_id FROM procurement_list_unit
		WHERE vendor_product_ids @> ARRAY[$1]::INT8[]
	`, productID); err != nil {
		return fmt.Errorf("listing tender projections for catalog product %d: %w", productID, err)
	}
	for _, key := range keys {
		if err := s.refreshTenderListProjection(ctx, key.domain()); err != nil {
			return err
		}
	}
	return nil
}

func (s *Storage) ProductsAfter(
	ctx context.Context, afterID int64, limit int, includeUnpriced bool,
) ([]entities.CatalogProduct, error) {

	var rows []catalogProductRow
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		SELECT product_id, url, vendor_slug, vendor, sku, name, type, category1, category2, price::STRING AS price,
			has_vat, vat_percent, min_quantity, description, params, images, raw_key, parser_version, fetched_at,
			removed_at
		FROM catalog_products
		WHERE product_id > $1 AND removed_at IS NULL AND ($3 OR price > 0)
		ORDER BY product_id
		LIMIT $2
	`, afterID, limit, includeUnpriced)
	if err != nil {
		return nil, fmt.Errorf("reading catalog products: %w", err)
	}

	products := make([]entities.CatalogProduct, 0, len(rows))
	for _, row := range rows {
		var product entities.CatalogProduct
		if product, err = row.product(); err != nil {
			return nil, err
		}
		products = append(products, product)
	}

	return products, nil
}

func (s *Storage) EnsureCategories(ctx context.Context) (map[[2]string]int64, error) {
	ids := make(map[[2]string]int64)
	err := s.RunInTx(ctx, func(ctx context.Context) error {
		db := s.connection(ctx)
		_, err := db.ExecContext(ctx, `
			INSERT INTO catalog_categories (category1, category2)
			SELECT c.category1, c.category2 FROM (
				SELECT DISTINCT category1, category2 FROM catalog_products WHERE category1 <> ''
				UNION
				SELECT DISTINCT category1, '' FROM catalog_products WHERE category1 <> ''
			) c
			WHERE NOT EXISTS (
				SELECT 1 FROM catalog_categories k WHERE (k.category1, k.category2) = (c.category1, c.category2)
			)
			ORDER BY c.category1, c.category2
			ON CONFLICT (category1, category2) DO NOTHING
		`)
		if err != nil {
			return fmt.Errorf("assigning catalog category ids: %w", err)
		}

		var rows []struct {
			Category1 string `db:"category1"`
			Category2 string `db:"category2"`
			ID        int64  `db:"id"`
		}
		if err = db.SelectContext(ctx, &rows, `
			SELECT k.category1, k.category2, k.id FROM catalog_categories k
			WHERE EXISTS (SELECT 1 FROM catalog_products p WHERE p.category1 = k.category1 AND (
				k.category2 = '' OR p.category2 = k.category2
			))
		`); err != nil {
			return fmt.Errorf("reading catalog category ids: %w", err)
		}

		clear(ids)
		for _, row := range rows {
			ids[[2]string{row.Category1, row.Category2}] = row.ID
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return ids, nil
}
