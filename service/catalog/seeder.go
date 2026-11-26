package catalog

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

const (
	sitemapIndexPath = "/https-sitemap.xml"
	maxSitemapBytes  = 64 << 20
	seedHighPriority = 0
	seedLowPriority  = 1
)

// productSitemap matches the sitemap files that list product cards; other files list categories and pages.
var productSitemap = regexp.MustCompile(`^(softwareProducts-\d+|hardwareProducts)\.xml$`)

// SeedStore is the part of storage.Catalog the seeder needs.
type SeedStore interface {
	SeededFiles(ctx context.Context) (map[string]struct{}, error)
	SeedFile(
		ctx context.Context, file string, urls []entities.CatalogSeedURL, force bool,
	) (inserted int, already bool, err error)
}

// SeederSettings configures the seeder.
type SeederSettings struct {
	// BaseURL is the site root, such as https://store.softline.ru.
	BaseURL   string
	UserAgent string
	// PriorityVendors are vendor slugs (the first path segment of a card address) queued first.
	PriorityVendors []string
	// SeedLimit, when positive, takes only that many URLs from each sitemap file (for smoke runs).
	SeedLimit int
	// Force queues files again even if they were seeded before (--reseed).
	Force  bool
	Logger *slog.Logger
}

// SeedReport counts what one Run did.
type SeedReport struct {
	Files    int
	Skipped  int // Files that were seeded before; they are not downloaded.
	Inserted int
}

// Seeder queues the cards listed in the product sitemap files.
type Seeder struct {
	client   *http.Client
	store    SeedStore
	settings SeederSettings
	priority map[string]struct{}
}

func NewSeeder(client *http.Client, store SeedStore, settings SeederSettings) *Seeder {
	if settings.Logger == nil {
		settings.Logger = slog.Default()
	}
	settings.BaseURL = strings.TrimRight(settings.BaseURL, "/")

	priority := make(map[string]struct{}, len(settings.PriorityVendors))
	for _, vendor := range settings.PriorityVendors {
		priority[strings.ToLower(strings.TrimSpace(vendor))] = struct{}{}
	}

	return &Seeder{client: client, store: store, settings: settings, priority: priority}
}

// Run reads the sitemap index (a few kilobytes) and queues every product file that was not seeded before. A
// file that is already recorded is not downloaded, so a restart costs one small request. A file that fails does
// not stop the others; the errors come back together.
func (s *Seeder) Run(ctx context.Context) (SeedReport, error) {
	var report SeedReport

	files, err := s.productFiles(ctx)
	if err != nil {
		return report, err
	}

	seeded := map[string]struct{}{}
	if !s.settings.Force {
		if seeded, err = s.store.SeededFiles(ctx); err != nil {
			return report, fmt.Errorf("reading seeded sitemap files: %w", err)
		}
	}

	var pending []string
	for _, file := range files {
		if _, done := seeded[s.seedKey(path.Base(file))]; done {
			report.Files++
			report.Skipped++

			continue
		}
		pending = append(pending, file)
	}

	if len(pending) == 0 {
		s.settings.Logger.InfoContext(ctx, fmt.Sprintf(
			"seeding skipped: all %d sitemap files already seeded", len(files)))

		return report, nil
	}
	s.settings.Logger.InfoContext(ctx, fmt.Sprintf(
		"seeding %d of %d sitemap files (%d already seeded)", len(pending), len(files), report.Skipped))

	var errs []error
	for _, file := range pending {
		name := path.Base(file)
		inserted, already, seedErr := s.seedFile(ctx, file, name)
		if seedErr != nil {
			if ctx.Err() != nil {
				return report, fmt.Errorf("seeding catalog: %w", ctx.Err())
			}
			errs = append(errs, fmt.Errorf("seeding %s: %w", name, seedErr))

			continue
		}

		report.Files++
		report.Inserted += inserted
		if already {
			report.Skipped++
		}
		s.settings.Logger.InfoContext(ctx, "catalog sitemap file seeded",
			slog.String("file", name), slog.Int("inserted", inserted), slog.Bool("already", already))
	}

	return report, errors.Join(errs...)
}

// seedKey is the key under which a file is recorded; a trial run (SeedLimit) uses its own key, so that the
// full run does not skip the file.
func (s *Seeder) seedKey(name string) string {
	if s.settings.SeedLimit > 0 {
		return fmt.Sprintf("%s#limit=%d", name, s.settings.SeedLimit)
	}

	return name
}

func (s *Seeder) productFiles(ctx context.Context) ([]string, error) {
	var files []string

	err := s.stream(ctx, s.settings.BaseURL+sitemapIndexPath, func(location string) bool {
		// The index keeps the files under /sitemap/, so the whole path is kept for the download.
		filePath := locationPath(location)
		if productSitemap.MatchString(path.Base(filePath)) {
			files = append(files, filePath)
		}

		return true
	})
	if err != nil {
		return nil, fmt.Errorf("reading sitemap index: %w", err)
	}

	return files, nil
}

// seedFile downloads the sitemap at filePath and queues it under the stable key name (the file's base name).
func (s *Seeder) seedFile(ctx context.Context, filePath, name string) (int, bool, error) {
	var urls []entities.CatalogSeedURL

	foreign := 0
	baseHost := hostOf(s.settings.BaseURL)

	err := s.stream(ctx, s.settings.BaseURL+"/"+strings.TrimPrefix(filePath, "/"), func(location string) bool {
		// Only the configured site is crawled: an address on another host is skipped.
		if !strings.EqualFold(hostOf(location), baseHost) {
			foreign++

			return true
		}

		urls = append(urls, entities.CatalogSeedURL{URL: location, Priority: s.priorityOf(location)})

		return s.settings.SeedLimit <= 0 || len(urls) < s.settings.SeedLimit
	})
	if err != nil {
		return 0, false, err
	}

	if foreign > 0 {
		s.settings.Logger.WarnContext(ctx, "catalog sitemap addresses on another host skipped",
			slog.String("file", name), slog.Int("skipped", foreign), slog.String("base_host", baseHost))
	}

	inserted, already, err := s.store.SeedFile(ctx, s.seedKey(name), urls, s.settings.Force)
	if err != nil {
		return 0, false, fmt.Errorf("queueing urls: %w", err)
	}

	return inserted, already, nil
}

func (s *Seeder) priorityOf(location string) int {
	segments := strings.FieldsFunc(locationPath(location), func(r rune) bool { return r == '/' })
	if len(segments) > 0 {
		if _, ok := s.priority[strings.ToLower(segments[0])]; ok {
			return seedHighPriority
		}
	}

	return seedLowPriority
}

// hostOf returns the host (with the port) of an address, or "" when it cannot be parsed.
func hostOf(address string) string {
	parsed, err := url.Parse(strings.TrimSpace(address))
	if err != nil {
		return ""
	}

	return parsed.Host
}

// locationPath returns the path of a sitemap address; the host is ignored so that files are always read
// from the configured site.
func locationPath(location string) string {
	parsed, err := url.Parse(strings.TrimSpace(location))
	if err != nil {
		return ""
	}

	return parsed.Path
}

// stream downloads an XML sitemap and calls visit with the text of every <loc> element until visit returns
// false. The document is decoded token by token, never held in memory as a whole.
func (s *Seeder) stream(ctx context.Context, address string, visit func(location string) bool) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return fmt.Errorf("building sitemap request: %w", err)
	}
	if s.settings.UserAgent != "" {
		request.Header.Set("User-Agent", s.settings.UserAgent)
	}

	response, err := s.client.Do(request)
	if err != nil {
		return fmt.Errorf("requesting %s: %w", address, err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("requesting %s: HTTP %d", address, response.StatusCode)
	}

	decoder := xml.NewDecoder(io.LimitReader(response.Body, maxSitemapBytes))
	for {
		token, tokenErr := decoder.Token()
		if errors.Is(tokenErr, io.EOF) {
			return nil
		}
		if tokenErr != nil {
			return fmt.Errorf("decoding %s: %w", address, tokenErr)
		}

		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "loc" {
			continue
		}

		var location string
		if err = decoder.DecodeElement(&location, &start); err != nil {
			return fmt.Errorf("decoding %s: %w", address, err)
		}
		if location = strings.TrimSpace(location); location != "" && !visit(location) {
			return nil
		}
	}
}
