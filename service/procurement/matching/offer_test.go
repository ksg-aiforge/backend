package matching

import (
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestCheapestCoverage(t *testing.T) {
	p := func(id int64, price, capacity string) entities.CatalogProduct {
		vat := false
		return entities.CatalogProduct{
			ProductID:   id,
			Name:        "Suite",
			SKU:         capacity,
			Price:       &price,
			HasVAT:      &vat,
			MinQuantity: 1,
			Params: []entities.CatalogParam{
				{Name: "Количество устройств", Value: capacity},
				{Name: "Лицензирование", Value: "Права лицензий суммируются"},
			},
		}
	}
	l := Line{
		Facts: []Fact{
			{Field: productField, Value: "Suite"},
			{Field: coverageField, Value: "50 устройств", Qualifier: minimumValue},
			{
				Field:     stackingField,
				Qualifier: permissionAllowed,
				Evidence:  []Evidence{{ID: "s", Quote: "суммирование разрешено"}},
			},
		},
	}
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
	l := Line{Facts: []Fact{{Field: skuField, Value: "001-A"}}}
	require.Empty(t, buildOptions(l, []entities.CatalogProduct{{ProductID: 1, SKU: "001-B", Name: "Suite"}}))
}

func TestDevicesAreNotBillableCopies(t *testing.T) {
	l := Line{Facts: []Fact{{Field: orderQuantityField, Value: "50"}, {Field: "order_unit", Value: "устройств"}}}
	p := entities.CatalogProduct{
		ProductID: 1,
		Name:      "Suite на 10 ПК",
		Params:    []entities.CatalogParam{{Name: "Количество устройств", Value: "10"}},
	}
	_, ok := quoteOption(l, []entities.CatalogProduct{p})
	require.False(t, ok)
}
func TestBaseLicenseInDescriptionConflictsWithRenewal(t *testing.T) {
	l := Line{Facts: []Fact{{Field: "license_type", Value: "продление"}}}
	require.False(t, consistent(l, Option{Items: []entities.CatalogProduct{{Description: "Базовая лицензия"}}}))
}

func TestExplicitBaseAndExtension(t *testing.T) {
	price := "100"
	vat := true
	rate := 20
	base := entities.CatalogProduct{
		ProductID:  7,
		SKU:        "BASE",
		Name:       "Suite Pro",
		Price:      &price,
		HasVAT:     &vat,
		VATPercent: &rate,
		Params:     []entities.CatalogParam{{Name: "Количество пользователей", Value: "20"}},
	}
	add := base
	add.ProductID = 9
	add.SKU = "EXT"
	add.Params = []entities.CatalogParam{
		{Name: "Количество пользователей", Value: "5"},
		{Name: "Артикул базовой лицензии", Value: "BASE"},
	}
	line := Line{
		Facts: []Fact{
			{Field: coverageField, Value: "25 пользователей"},
			{
				Field:     bundleField,
				Qualifier: permissionAllowed,
				Evidence:  []Evidence{{ID: "s", Quote: "Допускается комплект"}},
			},
		},
	}
	q, ok := quoteOption(line, []entities.CatalogProduct{base, add})
	require.True(t, ok)
	require.Len(t, q.Components, 2)
	require.Equal(t, "16.67", q.Components[0].VATAmount)
	add.Params[1].Value = "OTHER"
	_, ok = quoteOption(line, []entities.CatalogProduct{base, add})
	require.False(t, ok)
}

func TestNamedReplacementRequiresExplicitEquivalence(t *testing.T) {
	l := Line{
		Facts: []Fact{{Field: productField, Value: "Dr.Web"}, {Field: otherField, Value: "защита рабочих станций"}},
	}
	product := entities.CatalogProduct{ProductID: 17, Name: "Kaspersky Endpoint Security"}
	require.Empty(t, buildOptions(l, []entities.CatalogProduct{product}))
	l.Facts = append(
		l.Facts,
		Fact{
			Field:     equivalentField,
			Qualifier: permissionAllowed,
			Evidence:  []Evidence{{ID: "s", Quote: "разрешены эквиваленты"}},
		},
	)
	opts := buildOptions(l, []entities.CatalogProduct{product})
	require.Len(t, opts, 1)
	require.Equal(t, equivalentField, opts[0].Mode)
}
