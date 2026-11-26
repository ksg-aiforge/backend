package entities

import "time"

type CatalogProduct struct {
	ProductID     int64
	URL           string
	VendorSlug    string
	Vendor        string
	SKU           string
	Name          string
	Type          string // "software" or "hardware".
	Category1     string
	Category2     string
	Price         *string // Decimal string such as "39062" or "80192.06"; nil means "on request".
	HasVAT        *bool
	VATPercent    *int
	MinQuantity   int
	Description   string
	Params        []CatalogParam // In the order of the page.
	Images        []string
	RawKey        string // Key of the gzipped HTML in S3; filled by the manager.
	ParserVersion int
	FetchedAt     time.Time
	RemovedAt     *time.Time
}

type CatalogParam struct {
	Name  string
	Value string
}

type CatalogClaim struct {
	URL      string
	Token    string
	Attempt  int
	Priority int
}

// CatalogFailure describes a failed attempt; a nil RetryAt means a final refusal.
type CatalogFailure struct {
	Reason  string
	RetryAt *time.Time
}

// CatalogCounters is a snapshot of the crawl. Queued, Leased and GaveUp count work rows by priority;
// Products counts every stored product including removed ones, Priced counts live products with a positive
// price, Removed counts products marked as removed.
type CatalogCounters struct {
	Queued        map[int]int64
	Leased        map[int]int64
	GaveUp        map[int]int64
	Errors        map[string]int64
	Products      int64
	Priced        int64
	Removed       int64
	LastFetchedAt *time.Time
}

type CatalogSeedURL struct {
	URL      string
	Priority int
}
