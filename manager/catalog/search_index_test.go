package catalog

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	meili "git.limits.run/ksg/ai_forge/backend/storage/meilisearch"
)

type indexFixture struct {
	generation   string
	product      *entities.CatalogProduct
	fail         bool
	count        int
	refreshErr   error
	refreshCalls int
}

func (f *indexFixture) ProductsAfter(
	_ context.Context,
	after int64,
	_ int,
	unpriced bool,
) ([]entities.CatalogProduct, error) {

	if after != 0 {
		return nil, nil
	}
	if !unpriced {
		panic("must include unpriced")
	}
	if f.product != nil {
		return []entities.CatalogProduct{*f.product}, nil
	}
	return []entities.CatalogProduct{{ProductID: 9, Name: "software"}}, nil
}
func (f *indexFixture) BeginIndex(context.Context, string, string, time.Time) error { return nil }
func (f *indexFixture) FinishIndex(_ context.Context, _, _, version string, _ int64) error {
	f.generation = version
	return nil
}
func (f *indexFixture) RefreshTenderProducts(_ context.Context, _ string) error {
	if f.generation == "" {
		return errors.New("index generation not published")
	}
	f.refreshCalls++
	return f.refreshErr
}
func (f *indexFixture) Identity() string                    { return "catalog/test" }
func (f *indexFixture) Reset(context.Context, string) error { return nil }
func (f *indexFixture) Upload(_ context.Context, d []meili.Document) error {
	f.count += len(d)
	return nil
}
func (f *indexFixture) Verify(context.Context, int64, meili.Document) error {
	if f.fail {
		return errors.New("task failed")
	}
	return nil
}
func TestBuildSearchIndex(t *testing.T) {
	for _, fail := range []bool{true, false} {
		f := &indexFixture{fail: fail}
		err := BuildSearchIndex(context.Background(), f, f, "catalog", "embed-key")
		require.Equal(t, fail, err != nil)
		require.Equal(t, !fail, f.generation != "")
		require.Equal(t, 1, f.count)
		if fail {
			require.Zero(t, f.refreshCalls)
		} else {
			require.Equal(t, 1, f.refreshCalls)
		}
	}
}

func TestBuildSearchIndexKeepsPublishedGenerationWhenProductRefreshFails(t *testing.T) {
	refreshErr := errors.New("refresh interrupted")
	f := &indexFixture{refreshErr: refreshErr}

	err := BuildSearchIndex(t.Context(), f, f, "catalog", "embed-key")

	require.ErrorIs(t, err, refreshErr)
	require.NotEmpty(t, f.generation)
	require.Equal(t, 1, f.refreshCalls)
}

func TestSearchIndexGenerationTracksCatalogTerms(t *testing.T) {
	price, updatedPrice := "100", "90"
	hasVAT, noVAT := true, false
	tax, updatedTax := 20, 22
	product := entities.CatalogProduct{
		ProductID: 9, Name: "software", Price: &price, HasVAT: &hasVAT, VATPercent: &tax, MinQuantity: 5,
	}
	publish := func(t *testing.T, p entities.CatalogProduct) string {
		t.Helper()
		f := &indexFixture{product: &p}
		require.NoError(t, BuildSearchIndex(t.Context(), f, f, "catalog", "embed-key"))
		require.NotEmpty(t, f.generation)
		return f.generation
	}
	generation := publish(t, product)
	for _, tc := range []struct {
		name   string
		change func(*entities.CatalogProduct)
	}{
		{"unit cost", func(p *entities.CatalogProduct) { p.Price = &updatedPrice }},
		{"price available", func(p *entities.CatalogProduct) { p.Price = nil }},
		{"has VAT", func(p *entities.CatalogProduct) { p.HasVAT = &noVAT }},
		{"VAT percent", func(p *entities.CatalogProduct) { p.VATPercent = &updatedTax }},
		{"minimum quantity", func(p *entities.CatalogProduct) { p.MinQuantity = 10 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			updated := product
			tc.change(&updated)
			require.Equal(t, meili.ProductDocument(product), meili.ProductDocument(updated))
			require.NotEqual(t, generation, publish(t, updated))
		})
	}
	product.FetchedAt = time.Now()
	require.Equal(t, generation, publish(t, product))
}
