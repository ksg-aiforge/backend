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
}
type indexWriter interface {
	Identity() string
	Reset(context.Context, string) error
	Upload(context.Context, []meili.Document) error
	Verify(context.Context, int64, meili.Document) error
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
	defer func() {
		if err != nil {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(parent), 10*time.Second)
			defer stop()
			err = errors.Join(err, source.FinishIndex(cleanup, name, attempt, "", 0))
		}
	}()
	digest := sha256.New()
	encoder := json.NewEncoder(digest)
	if err = encoder.Encode(index.Identity()); err != nil {
		return err
	}
	var after, count int64
	var probe meili.Document
	for {
		products, readErr := source.ProductsAfter(ctx, after, 256, true)
		if readErr != nil {
			return readErr
		}
		if len(products) == 0 {
			break
		}
		docs, last, e := indexPage(products, after, encoder)
		if e != nil {
			return e
		}
		after = last
		if count == 0 {
			probe = docs[0]
			if err = index.Reset(ctx, providerKey); err != nil {
				return fmt.Errorf("initializing index: %w", err)
			}
		}
		if err = index.Upload(ctx, docs); err != nil {
			return fmt.Errorf("indexing catalog page: %w", err)
		}
		count += int64(len(docs))
	}
	if count == 0 {
		return errors.New("catalog has no active products")
	}
	if err = index.Verify(ctx, count, probe); err != nil {
		return err
	}
	return source.FinishIndex(ctx, name, attempt, hex.EncodeToString(digest.Sum(nil)), count)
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
		if err := encoder.Encode(doc); err != nil {
			return nil, after, err
		}
		docs = append(docs, doc)
	}
	return docs, after, nil
}
