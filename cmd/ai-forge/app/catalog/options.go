package catalog

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/pflag"
)

const (
	defaultBaseURL   = "https://store.softline.ru"
	defaultUserAgent = "AIForgeCatalog/1.0 (+https://git.limits.run/ksg/ai_forge)"
)

// Seed modes of --seed.
const (
	// seedAuto queues the sitemap files that were not seeded before, then crawls.
	seedAuto = "auto"
	// seedOff only crawls the stored queue and does not touch the sitemap at all.
	seedOff = "off"
	// seedOnly seeds the queue and exits.
	seedOnly = "only"
)

// Options are the crawl parameters taken from the command line; the Helm values pass them as arguments.
type Options struct {
	BaseURL         string
	UserAgent       string
	RPS             float64
	Workers         int
	MaxFailureRatio float64
	FailurePause    time.Duration
	PriorityVendors string
	SeedLimit       int
	Reseed          bool
	Seed            string
	StoreRaw        bool
}

func newOptions() Options {
	return Options{
		BaseURL:         defaultBaseURL,
		UserAgent:       defaultUserAgent,
		RPS:             4,
		Workers:         16,
		MaxFailureRatio: 0.5,
		FailurePause:    10 * time.Minute,
		StoreRaw:        true,
		Seed:            seedAuto,
	}
}

func (o *Options) register(flags *pflag.FlagSet) {
	flags.StringVar(&o.BaseURL, "base-url", o.BaseURL, "catalog site root")
	flags.StringVar(&o.UserAgent, "user-agent", o.UserAgent, "User-Agent sent with every catalog request")
	flags.Float64Var(&o.RPS, "rps", o.RPS, "overall request rate limit per second")
	flags.IntVar(&o.Workers, "workers", o.Workers, "number of concurrent crawler workers")
	flags.Float64Var(&o.MaxFailureRatio, "max-failure-ratio", o.MaxFailureRatio,
		"share of failed requests in the recent window that pauses the crawler")
	flags.DurationVar(&o.FailurePause, "failure-pause", o.FailurePause,
		"crawler pause after the failure ratio is exceeded")
	flags.StringVar(&o.PriorityVendors, "priority-vendors", o.PriorityVendors,
		"comma-separated vendor slugs that are crawled first")
	flags.IntVar(&o.SeedLimit, "seed-limit", o.SeedLimit,
		"take only this many URLs from each sitemap file (0 means all)")
	flags.BoolVar(&o.Reseed, "reseed", o.Reseed, "queue sitemap files again even if they were seeded before")
	flags.StringVar(&o.Seed, "seed", o.Seed,
		"sitemap seeding: auto (queue only files not seeded before, then crawl), off (only crawl the stored queue), "+
			"only (seed and exit)")
	flags.BoolVar(&o.StoreRaw, "store-raw", o.StoreRaw, "keep the downloaded HTML of every page in object storage")
}

// validate checks the values and returns the request spacing that matches the rate limit.
func (o *Options) validate() (time.Duration, error) {
	address, err := url.Parse(o.BaseURL)
	if err != nil || address.Host == "" || address.User != nil ||
		(address.Scheme != "http" && address.Scheme != "https") {

		return 0, errors.New("base-url must be an http(s) address")
	}
	if o.RPS <= 0 {
		return 0, errors.New("rps must be positive")
	}
	if o.Workers <= 0 {
		return 0, errors.New("workers must be positive")
	}
	if o.MaxFailureRatio <= 0 {
		return 0, errors.New("max-failure-ratio must be positive")
	}
	if o.FailurePause <= 0 {
		return 0, errors.New("failure-pause must be positive")
	}
	if o.SeedLimit < 0 {
		return 0, errors.New("seed-limit cannot be negative")
	}
	switch o.Seed {
	case seedAuto, seedOff, seedOnly:
	default:
		return 0, fmt.Errorf("seed must be %s, %s or %s, got %q", seedAuto, seedOff, seedOnly, o.Seed)
	}
	if o.Seed == seedOff && o.Reseed {
		return 0, errors.New("reseed has no effect with --seed off")
	}
	if strings.TrimSpace(o.UserAgent) == "" {
		return 0, errors.New("user-agent must not be empty")
	}

	return time.Duration(float64(time.Second) / o.RPS), nil
}

// vendors splits --priority-vendors into lower-case slugs, dropping blanks and repeats.
func (o *Options) vendors() []string {
	seen := map[string]struct{}{}
	var result []string
	for _, item := range strings.Split(o.PriorityVendors, ",") {
		slug := strings.ToLower(strings.TrimSpace(item))
		if _, dup := seen[slug]; slug == "" || dup {
			continue
		}
		seen[slug] = struct{}{}
		result = append(result, slug)
	}

	return result
}
