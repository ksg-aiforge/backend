package catalog

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	catalogsvc "git.limits.run/ksg/ai_forge/backend/service/catalog"
	"git.limits.run/ksg/ai_forge/backend/service/catalog/parser"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

const rawMediaType = "application/gzip"

// forbiddenAttempts is the number of requests after which a page that keeps answering 403 is given up.
const forbiddenAttempts = 4

var slugProductID = regexp.MustCompile(`-(\d+)$`)

// process handles one claimed card and reports whether the request counts towards the failure window.
func (c *crawler) process(ctx context.Context, claim entities.CatalogClaim) (bool, error) {
	page, err := c.settings.Fetcher.Fetch(ctx, claim.URL)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return false, ctxErr
	}
	if err != nil {
		return c.handleFetchError(ctx, claim, err)
	}

	product, err := c.settings.Parse(page, claim.URL)
	if err != nil {
		reason := "parse_error"
		if errors.Is(err, parser.ErrNotProduct) {
			reason = "not_product"
		}
		c.settings.Logger.WarnContext(ctx, "catalog page not parsed",
			slog.String("url", claim.URL), slog.String("reason", reason), slog.Any("error", err))
		return false, c.fail(ctx, claim, entities.CatalogFailure{Reason: reason})
	}

	if id, ok := urlProductID(claim.URL); ok && id != product.ProductID {
		c.settings.Logger.WarnContext(ctx, "catalog product id differs from the address",
			slog.String("url", claim.URL), slog.Int64("url_id", id), slog.Int64("page_id", product.ProductID))
	}

	// The raw page goes to S3 first: a stored object without a row is harmless, a row without an object is not.
	product.RawKey = ""
	if !c.settings.SkipRaw {
		raw, rawErr := c.storeRaw(ctx, page)
		if rawErr != nil {
			if ctx.Err() == nil {
				c.settings.Logger.WarnContext(ctx, "storing raw catalog page", slog.String("url", claim.URL),
					slog.Any("error", rawErr))

				return false, c.fail(ctx, claim, c.retry(claim, "storage_error", 0))
			}

			return false, nil
		}
		product.RawKey = raw.Key
	}

	product.FetchedAt = c.settings.Now().UTC()
	product.RemovedAt = nil
	return false, c.complete(ctx, claim, product)
}

func (c *crawler) storeRaw(ctx context.Context, page []byte) (entities.ProcurementObject, error) {
	var packed bytes.Buffer
	writer := gzip.NewWriter(&packed)
	if _, err := writer.Write(page); err != nil {
		return entities.ProcurementObject{}, fmt.Errorf("compressing catalog page: %w", err)
	}
	if err := writer.Close(); err != nil {
		return entities.ProcurementObject{}, fmt.Errorf("compressing catalog page: %w", err)
	}

	object, err := c.objects.Store(ctx, packed.Bytes(), rawMediaType)
	if err != nil {
		return entities.ProcurementObject{}, fmt.Errorf("storing catalog page: %w", err)
	}

	return object, nil
}

func (c *crawler) handleFetchError(ctx context.Context, claim entities.CatalogClaim, cause error) (bool, error) {
	var httpErr *source.HTTPError
	if errors.As(cause, &httpErr) && (httpErr.Status == http.StatusNotFound || httpErr.Status == http.StatusGone) {
		return false, c.remove(ctx, claim)
	}

	var redirect *catalogsvc.RedirectError
	if errors.As(cause, &redirect) {
		c.settings.Logger.InfoContext(ctx, "catalog page redirected to another page",
			slog.String("url", claim.URL), slog.String("final_url", redirect.FinalURL))

		return false, c.fail(ctx, claim, entities.CatalogFailure{Reason: "redirected"})
	}

	failure, counts := c.classify(claim, cause)
	c.settings.Logger.DebugContext(ctx, "catalog page not fetched",
		slog.String("url", claim.URL), slog.String("reason", failure.Reason), slog.Any("error", cause))
	return counts, c.fail(ctx, claim, failure)
}

// classify chooses the retry policy for a failed download, following manager/procurement/card.go: an
// exponential delay, the Retry-After of a 429 when it is longer, and a final refusal for a forbidden page
// once forbiddenAttempts requests were made (claim.Attempt counts the current one, the claim increments it).
// The second result tells whether the failure says something about the site's health rather than about the
// page.
func (c *crawler) classify(claim entities.CatalogClaim, cause error) (entities.CatalogFailure, bool) {
	var httpErr *source.HTTPError
	switch {
	case errors.As(cause, &httpErr):
		reason := fmt.Sprintf("http_%d", httpErr.Status)

		switch httpErr.Status {
		case http.StatusTooManyRequests:
			return c.retry(claim, reason, httpErr.RetryAfter), true
		case http.StatusForbidden:
			if claim.Attempt >= forbiddenAttempts {
				return entities.CatalogFailure{Reason: reason}, true
			}

			return c.retry(claim, reason, 0), true
		default:
			return c.retry(claim, reason, 0), httpErr.Status >= http.StatusInternalServerError
		}
	case errors.Is(cause, source.ErrBodyTooLarge):
		return entities.CatalogFailure{Reason: "size_limit"}, false
	case isTimeout(cause):
		return c.retry(claim, "timeout", 0), true
	default:
		return c.retry(claim, "network", 0), true
	}
}

func isTimeout(err error) bool {
	var netErr net.Error

	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout())
}

// retry builds a failure that is tried again after the exponential delay or retryAfter, whichever is longer.
func (c *crawler) retry(claim entities.CatalogClaim, reason string, retryAfter time.Duration) entities.CatalogFailure {
	delay := max(backoff(claim.Attempt), retryAfter)
	at := c.settings.Now().UTC().Add(delay)

	return entities.CatalogFailure{Reason: reason, RetryAt: &at}
}

func backoff(attempt int) time.Duration {
	return time.Minute * time.Duration(1<<min(max(attempt, 1)-1, 6))
}

// remove marks a card that the site no longer serves; its product id is the number at the end of the address.
func (c *crawler) remove(ctx context.Context, claim entities.CatalogClaim) error {
	id, ok := urlProductID(claim.URL)
	if !ok {
		return c.fail(ctx, claim, entities.CatalogFailure{Reason: "bad_url"})
	}

	now := c.settings.Now().UTC()
	product := entities.CatalogProduct{
		ProductID: id, URL: claim.URL, ParserVersion: parser.Version, FetchedAt: now, RemovedAt: &now,
	}
	return c.complete(ctx, claim, product)
}

func (c *crawler) complete(ctx context.Context, claim entities.CatalogClaim, product entities.CatalogProduct) error {
	return c.storeError(ctx, "completing catalog work", claim.URL, c.store.Complete(ctx, claim, product))
}

func (c *crawler) fail(ctx context.Context, claim entities.CatalogClaim, failure entities.CatalogFailure) error {
	return c.storeError(ctx, "recording catalog failure", claim.URL, c.store.Fail(ctx, claim, failure))
}

func (c *crawler) storeError(ctx context.Context, operation, url string, err error) error {
	if err == nil || errors.Is(err, storage.ErrStaleLease) {
		return nil
	}
	if c.stopOnDrain != nil {
		return fmt.Errorf("%s: %w", operation, err)
	}
	if ctx.Err() == nil {
		c.settings.Logger.WarnContext(ctx, operation, slog.String("url", url), slog.Any("error", err))
	}

	return nil
}

func urlProductID(pageURL string) (int64, bool) {
	parsed, err := url.Parse(pageURL)
	if err != nil {
		return 0, false
	}

	segments := strings.FieldsFunc(parsed.Path, func(r rune) bool { return r == '/' })
	if len(segments) == 0 {
		return 0, false
	}

	match := slugProductID.FindStringSubmatch(segments[len(segments)-1])
	if match == nil {
		return 0, false
	}

	id, err := strconv.ParseInt(match[1], 10, 64)

	return id, err == nil && id > 0
}
