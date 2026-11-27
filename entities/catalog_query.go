package entities

// CatalogQuery retains the original identifier even when text retrieval is broadened.
type CatalogQuery struct {
	SKU      string
	Specific string
	Broad    string
}
