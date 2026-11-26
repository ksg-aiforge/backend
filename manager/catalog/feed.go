package catalog

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

const (
	defaultFeedPageSize = 2000
	feedKeyPrefix       = "catalog/feed/"
	feedContentType     = "application/xml"
	feedDateLayout      = "2006-01-02 15:04"
	feedKeyTimeLayout   = "20060102T150405Z"
	feedUTCOffset       = 3 * 60 * 60 // The feed date is written in Moscow time (UTC+3).
)

// ErrFeedSelfCheck is returned when the written feed fails the self-check; nothing is published then.
var ErrFeedSelfCheck = errors.New("feed self-check failed")

// FeedStore is the part of the catalog storage the feed builder reads.
type FeedStore interface {
	ProductsAfter(
		ctx context.Context, afterID int64, limit int, includeUnpriced bool,
	) ([]entities.CatalogProduct, error)
	EnsureCategories(ctx context.Context) (map[[2]string]int64, error)
}

// FeedObjects is the part of the object storage the feed builder publishes to.
type FeedObjects interface {
	Put(ctx context.Context, key string, body io.Reader, size int64, contentType string) error
}

// FeedOptions tunes one feed build.
type FeedOptions struct {
	// IncludeUnpriced adds products without a positive price (the offer then has no price tags). Dealmate needs
	// a positive price, so the default is false.
	IncludeUnpriced bool
	// Limit caps the number of products read from the storage; zero means no limit. For tests and trial runs.
	Limit int
	// PageSize is the number of products per storage page; zero means 2000.
	PageSize int
	// PublishLatest also overwrites latest.xml and latest.sha256. It is ignored (latest stays untouched) for a
	// trial build: when Limit is set or IncludeUnpriced is on.
	PublishLatest bool
}

// publishesLatest reports whether the build may overwrite the latest feed.
func (o FeedOptions) publishesLatest() bool {
	return o.PublishLatest && o.Limit <= 0 && !o.IncludeUnpriced
}

// FeedReport is the account of one build; it is published as JSON next to the feed.
type FeedReport struct {
	GeneratedAt     string `json:"generated_at"`
	FeedDate        string `json:"feed_date"`
	Key             string `json:"key"`
	SHA256          string `json:"sha256"`
	Bytes           int64  `json:"bytes"`
	IncludeUnpriced bool   `json:"include_unpriced"`
	PublishedLatest bool   `json:"published_latest"`

	ProductsRead int `json:"products_read"`
	Offers       int `json:"offers"`
	Categories   int `json:"categories"`
	Categories1  int `json:"categories_level1"`
	Categories2  int `json:"categories_level2"`

	SkippedNoVendor   int `json:"skipped_no_vendor"`
	SkippedNoName     int `json:"skipped_no_name"`
	SkippedNoURL      int `json:"skipped_no_url"`
	SkippedNoPrice    int `json:"skipped_no_price"`
	SkippedBadPrice   int `json:"skipped_bad_price"`
	SkippedNoCategory int `json:"skipped_no_category"`

	DuplicateVendorCodes      int `json:"duplicate_vendor_codes"`
	DuplicateVendorCodeOffers int `json:"duplicate_vendor_code_offers"`
	OffersWithoutPrice        int `json:"offers_without_price"`
	OffersWithoutPicture      int `json:"offers_without_picture"`
	OffersWithGeneratedDesc   int `json:"offers_with_generated_description"`

	VATFalse      int     `json:"vat_false"`
	VATUnknown    int     `json:"vat_unknown"`
	VATFalseShare float64 `json:"vat_false_share"`

	Checks FeedChecks `json:"checks"`
}

// FeedChecks is the outcome of the self-check, read back from the written file.
type FeedChecks struct {
	Passed             bool     `json:"passed"`
	OfferIDsUnique     bool     `json:"offer_ids_unique"`
	CategoryIDsUnique  bool     `json:"category_ids_unique"`
	CategoryRefsValid  bool     `json:"category_refs_valid"`
	ParentRefsValid    bool     `json:"parent_refs_valid"`
	ParamIDsNumeric    bool     `json:"param_ids_numeric"`
	NumbersValid       bool     `json:"numbers_valid"`
	RequiredFieldsSet  bool     `json:"required_fields_set"`
	ValidUTF8XML       bool     `json:"valid_utf8_xml"`
	DateFormatValid    bool     `json:"date_format_valid"`
	ChecksumMatches    bool     `json:"checksum_matches"`
	OffersNonEmpty     bool     `json:"offers_non_empty"`
	OffersChecked      int      `json:"offers_checked"`
	CategoriesChecked  int      `json:"categories_checked"`
	Problems           []string `json:"problems,omitempty"`
	ProblemsTruncated  bool     `json:"problems_truncated,omitempty"`
	ProblemsTotalCount int      `json:"problems_total_count,omitempty"`
}

// FeedResult is what a successful Build returns.
type FeedResult struct {
	Key       string   // Versioned key of the feed, e.g. catalog/feed/20261126T120000Z.xml.
	LatestKey string   // catalog/feed/latest.xml; empty when latest was not published.
	Keys      []string // Every published key in the order of publication.
	SHA256    string
	Size      int64
	Report    FeedReport
}

// FeedBuilder renders the stored products as a Dealmate YML feed, checks it and publishes it.
type FeedBuilder struct {
	store   FeedStore
	objects FeedObjects
	logger  *slog.Logger
	now     func() time.Time

	// wrapWriter lets tests damage the bytes on their way to the file; nil in production.
	wrapWriter func(io.Writer) io.Writer
}

// NewFeedBuilder wires the builder; a nil logger silences it.
func NewFeedBuilder(store FeedStore, objects FeedObjects, logger *slog.Logger) *FeedBuilder {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	return &FeedBuilder{store: store, objects: objects, logger: logger, now: time.Now}
}

// Build writes the feed to a temporary file, verifies it by reading the file back and publishes it. A failed
// self-check returns ErrFeedSelfCheck (wrapped) and publishes nothing.
func (b *FeedBuilder) Build(ctx context.Context, opts FeedOptions) (FeedResult, error) {
	started := b.now().UTC()

	file, err := os.CreateTemp("", "catalog-feed-*.xml")
	if err != nil {
		return FeedResult{}, fmt.Errorf("creating temp file: %w", err)
	}

	defer func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}()

	categories, err := b.store.EnsureCategories(ctx)
	if err != nil {
		return FeedResult{}, fmt.Errorf("ensuring categories: %w", err)
	}

	categories = normalizeCategories(categories)

	report := FeedReport{
		GeneratedAt:     started.Format(time.RFC3339),
		FeedDate:        started.In(time.FixedZone("MSK", feedUTCOffset)).Format(feedDateLayout),
		Key:             feedKeyPrefix + started.Format(feedKeyTimeLayout) + ".xml",
		IncludeUnpriced: opts.IncludeUnpriced,
		PublishedLatest: opts.publishesLatest(),
	}

	sum, size, err := b.writeFeed(ctx, file, categories, opts, &report)
	if err != nil {
		return FeedResult{}, err
	}

	report.SHA256, report.Bytes = sum, size

	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return FeedResult{}, fmt.Errorf("rewinding feed: %w", err)
	}

	report.Checks = checkFeed(file, sum)
	if !report.Checks.Passed {
		return FeedResult{Report: report}, fmt.Errorf("%w: %v", ErrFeedSelfCheck, report.Checks.Problems)
	}

	return b.publish(ctx, file, report, started)
}

// writeFeed renders the whole document and returns the sha256 and the size of the written bytes.
func (b *FeedBuilder) writeFeed(
	ctx context.Context, file *os.File, categories map[[2]string]int64, opts FeedOptions, report *FeedReport,
) (string, int64, error) {

	hash := sha256.New()
	counter := &countingWriter{}

	sink := io.MultiWriter(file, hash, counter)
	if b.wrapWriter != nil {
		sink = b.wrapWriter(sink)
	}

	out := bufio.NewWriterSize(sink, 1<<20)

	if err := writeFeedHead(out, report, categories); err != nil {
		return "", 0, err
	}

	if err := b.writeOffers(ctx, out, categories, opts, report); err != nil {
		return "", 0, err
	}

	if _, err := out.WriteString("    </offers>\n  </shop>\n</yml_catalog>\n"); err != nil {
		return "", 0, fmt.Errorf("writing feed tail: %w", err)
	}

	if err := out.Flush(); err != nil {
		return "", 0, fmt.Errorf("flushing feed: %w", err)
	}

	return hex.EncodeToString(hash.Sum(nil)), counter.n, nil
}

type countingWriter struct{ n int64 }

func (c *countingWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))

	return len(p), nil
}

// writeOffers pages through the products and writes one offer per accepted product.
func (b *FeedBuilder) writeOffers(
	ctx context.Context, out *bufio.Writer, categories map[[2]string]int64, opts FeedOptions, report *FeedReport,
) error {

	pageSize := opts.PageSize
	if pageSize <= 0 {
		pageSize = defaultFeedPageSize
	}

	state := newOfferState(categories, opts.IncludeUnpriced)

	var after int64

	for opts.Limit <= 0 || report.ProductsRead < opts.Limit {
		limit := pageSize
		if opts.Limit > 0 {
			limit = min(limit, opts.Limit-report.ProductsRead)
		}

		page, err := b.store.ProductsAfter(ctx, after, limit, opts.IncludeUnpriced)
		if err != nil {
			return fmt.Errorf("reading products after %d: %w", after, err)
		}

		if len(page) == 0 {
			break
		}

		for i := range page {
			report.ProductsRead++
			after = max(after, page[i].ProductID)

			if err = state.writeProduct(out, &page[i], report); err != nil {
				return err
			}
		}
	}

	state.finish(report)

	return nil
}

// publish uploads the checked feed: versioned copy, latest copy, checksum and report, in that order.
func (b *FeedBuilder) publish(ctx context.Context, file *os.File, report FeedReport, at time.Time) (FeedResult, error) {
	stamp := at.Format(feedKeyTimeLayout)
	result := FeedResult{
		Key: report.Key, SHA256: report.SHA256, Size: report.Bytes,
		Report: report,
	}

	keys := []string{result.Key}
	if report.PublishedLatest {
		result.LatestKey = feedKeyPrefix + "latest.xml"
		keys = append(keys, result.LatestKey)
	}

	for _, key := range keys {
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return result, fmt.Errorf("rewinding feed: %w", err)
		}

		if err := b.objects.Put(ctx, key, file, report.Bytes, feedContentType); err != nil {
			return result, fmt.Errorf("publishing %s: %w", key, err)
		}

		result.Keys = append(result.Keys, key)
	}

	reportJSON, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return result, fmt.Errorf("encoding report: %w", err)
	}

	reportKey := feedKeyPrefix + stamp + ".report.json"
	small := []struct {
		key, contentType string
		body             []byte
	}{{reportKey, "application/json", append(reportJSON, '\n')}}

	if report.PublishedLatest {
		small = append([]struct {
			key, contentType string
			body             []byte
		}{{feedKeyPrefix + "latest.sha256", "text/plain", []byte(report.SHA256 + "\n")}}, small...)
	}

	for _, item := range small {
		if err = b.objects.Put(
			ctx,
			item.key,
			bytes.NewReader(item.body),
			int64(len(item.body)),
			item.contentType,
		); err != nil {
			return result, fmt.Errorf("publishing %s: %w", item.key, err)
		}

		result.Keys = append(result.Keys, item.key)
	}

	b.logger.InfoContext(ctx, "catalog feed published",
		slog.String("key", result.Key), slog.Int("offers", report.Offers), slog.Int64("bytes", report.Bytes),
		slog.String("sha256", report.SHA256))

	return result, nil
}

// sortedCategoryPairs returns the first-level pairs by name, then the second-level pairs by (name1, name2).
func sortedCategoryPairs(categories map[[2]string]int64) ([][2]string, [][2]string) {
	var first, second [][2]string

	for pair := range categories {
		switch {
		case pair[0] == "":
			continue
		case pair[1] == "":
			first = append(first, pair)
		default:
			second = append(second, pair)
		}
	}

	less := func(list [][2]string) func(i, j int) bool {
		return func(i, j int) bool {
			if list[i][0] != list[j][0] {
				return list[i][0] < list[j][0]
			}

			return list[i][1] < list[j][1]
		}
	}

	sort.Slice(first, less(first))
	sort.Slice(second, less(second))

	return first, second
}

// normalizeCategories collapses the whitespace inside the category names, the way offers are matched to them
// (feedText); when two names collapse into one, the smaller id stays.
func normalizeCategories(categories map[[2]string]int64) map[[2]string]int64 {
	result := make(map[[2]string]int64, len(categories))

	for pair, id := range categories {
		key := [2]string{feedText(pair[0]), feedText(pair[1])}
		if known, ok := result[key]; !ok || id < known {
			result[key] = id
		}
	}

	return result
}
