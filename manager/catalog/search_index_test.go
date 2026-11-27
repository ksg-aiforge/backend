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
	complete bool
	fail     bool
	count    int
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
	return []entities.CatalogProduct{{ProductID: 9, Name: "software"}}, nil
}
func (f *indexFixture) BeginIndex(context.Context, string, string, time.Time) error { return nil }
func (f *indexFixture) FinishIndex(_ context.Context, _, _, version string, _ int64) error {
	f.complete = version != ""
	return nil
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
		require.Equal(t, !fail, f.complete)
		require.Equal(t, 1, f.count)
	}
}
