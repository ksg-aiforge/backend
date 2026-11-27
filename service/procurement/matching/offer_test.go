package matching

import (
	"git.limits.run/ksg/ai_forge/backend/entities"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestCheapestCoverage(t *testing.T) {
	p := func(id int64, price, capacity string) entities.CatalogProduct {
		vat := false
		return entities.CatalogProduct{ProductID: id, Name: "Suite", SKU: capacity, Price: &price, HasVAT: &vat, MinQuantity: 1, Params: []entities.CatalogParam{{Name: "Количество устройств", Value: capacity}, {Name: "Лицензирование", Value: "Права лицензий суммируются"}}}
	}
	l := Line{Facts: []Fact{{Field: "product", Value: "Suite"}, {Field: "coverage", Value: "50 устройств", Qualifier: "at_least"}, {Field: "stacking", Qualifier: "allowed", Evidence: []Evidence{{ID: "s", Quote: "суммирование разрешено"}}}}}
	a, b := p(1, "20000", "10"), p(2, "90000", "60")
	first, ok := quoteOption(l, []entities.CatalogProduct{a})
	require.True(t, ok)
	require.Equal(t, int64(5), first.Components[0].Quantity)
	require.Equal(t, "100000.00", first.Total)
	second, ok := quoteOption(l, []entities.CatalogProduct{b})
	require.True(t, ok)
	require.True(t, better(second, first))
}
func TestWrongSKURequiresPermission(t *testing.T) {
	l := Line{Facts: []Fact{{Field: "sku", Value: "001-A"}}}
	require.Empty(t, buildOptions(l, []entities.CatalogProduct{{ProductID: 1, SKU: "001-B", Name: "Suite"}}))
}
