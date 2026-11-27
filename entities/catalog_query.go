package entities

// CatalogQuery retains the original identifier even when text retrieval is broadened.
type CatalogQuery struct {
	SKU      string `json:"sku"`
	Specific string `json:"specific"`
	Broad    string `json:"broad"`
}
