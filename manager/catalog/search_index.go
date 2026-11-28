package catalog

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	meili "git.limits.run/ksg/ai_forge/backend/storage/meilisearch"
)

type indexSource interface {
	ProductsAfter(context.Context, int64, int, bool) ([]entities.CatalogProduct, error)
	BeginIndex(context.Context, string, string, time.Time) error
	FinishIndex(context.Context, string, string, string, int64) error
	RefreshTenderProducts(context.Context, string) error
}
type indexWriter interface {
	Identity() string
	Reset(context.Context, string) error
	Upload(context.Context, []meili.Document) error
	Verify(context.Context, int64, meili.Document) error
}

// The matching generation also tracks inputs read from the catalog outside Meilisearch.
type catalogGenerationProduct struct {
	Document    meili.Document `json:"document"`
	URL         string         `json:"url"`
	Description string         `json:"description"`
	Params      [][2]string    `json:"params"`
	Price       *string        `json:"price"`
	HasVAT      *bool          `json:"has_vat"`
	VATPercent  *int           `json:"vat_percent"`
	MinQuantity int            `json:"min_quantity"`
}

func BuildSearchIndex(
	parent context.Context,
	source indexSource,
	index indexWriter,
	name, providerKey string,
) (err error) {

	ctx, cancel := context.WithTimeout(parent, 3*time.Hour)
	defer cancel()
	attempt := rand.Text()
	deadline, _ := ctx.Deadline()
	if err = source.BeginIndex(ctx, name, attempt, deadline.Add(time.Minute)); err != nil {
		return err
	}
	published := false
	defer func() {
		if err != nil && !published {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(parent), 10*time.Second)
			defer stop()
			err = errors.Join(err, source.FinishIndex(cleanup, name, attempt, "", 0))
		}
	}()
	generation, count, err := uploadSearchIndex(ctx, source, index, providerKey)
	if err != nil {
		return err
	}
	if err = source.FinishIndex(ctx, name, attempt, generation, count); err != nil {
		return err
	}
	published = true
	if err = source.RefreshTenderProducts(ctx, name); err != nil {
		return fmt.Errorf("refreshing tender products after publishing catalog index: %w", err)
	}
	return nil
}

func uploadSearchIndex(
	ctx context.Context, source indexSource, index indexWriter, providerKey string,
) (string, int64, error) {

	digest := sha256.New()
	encoder := json.NewEncoder(digest)
	if err := encoder.Encode(index.Identity()); err != nil {
		return "", 0, err
	}
	var after, count int64
	var probe meili.Document
	for {
		products, readErr := source.ProductsAfter(ctx, after, 256, true)
		if readErr != nil {
			return "", 0, readErr
		}
		if len(products) == 0 {
			break
		}
		docs, last, e := indexPage(products, after, encoder)
		if e != nil {
			return "", 0, e
		}
		after = last
		if count == 0 {
			probe = docs[0]
			if err := index.Reset(ctx, providerKey); err != nil {
				return "", 0, fmt.Errorf("initializing index: %w", err)
			}
		}
		if err := index.Upload(ctx, docs); err != nil {
			return "", 0, fmt.Errorf("indexing catalog page: %w", err)
		}
		count += int64(len(docs))
	}
	if count == 0 {
		return "", 0, errors.New("catalog has no active products")
	}
	if err := index.Verify(ctx, count, probe); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(digest.Sum(nil)), count, nil
}

func indexPage(
	products []entities.CatalogProduct,
	after int64,
	encoder *json.Encoder,
) ([]meili.Document, int64, error) {

	docs := make([]meili.Document, 0, len(products))
	for _, p := range products {
		if p.ProductID <= after || p.RemovedAt != nil {
			return nil, after, errors.New("inconsistent catalog page")
		}
		after = p.ProductID
		doc := meili.ProductDocument(p)
		params := make([][2]string, len(p.Params))
		for i, param := range p.Params {
			params[i] = [2]string{param.Name, param.Value}
		}
		generationProduct := catalogGenerationProduct{
			Document:    doc,
			URL:         p.URL,
			Description: p.Description,
			Params:      params,
			Price:       p.Price,
			HasVAT:      p.HasVAT,
			VATPercent:  p.VATPercent,
			MinQuantity: p.MinQuantity,
		}
		if err := encoder.Encode(generationProduct); err != nil {
			return nil, after, err
		}
		docs = append(docs, doc)
	}
	return docs, after, nil
}
