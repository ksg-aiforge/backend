package catalog

import (
	"testing"
	"time"
)

func TestCrawlSettingsDefaults(t *testing.T) {
	settings := CrawlSettings{}.withDefaults()

	if settings.Batch != 2 || settings.Lease != 5*time.Minute || settings.PageTimeout != 60*time.Second {
		t.Fatalf("defaults: batch %d, lease %s, page timeout %s", settings.Batch, settings.Lease, settings.PageTimeout)
	}

	if need := time.Duration(settings.Batch)*settings.PageTimeout + leaseReserve; settings.Lease < need {
		t.Fatalf("lease %s is shorter than the batch needs (%s)", settings.Lease, need)
	}
}

func TestCrawlSettingsLeaseCoversTheBatch(t *testing.T) {
	settings := CrawlSettings{Batch: 10, Lease: time.Minute, PageTimeout: 60 * time.Second}.withDefaults()

	if want := 10*time.Minute + leaseReserve; settings.Lease != want {
		t.Fatalf("lease %s, want %s", settings.Lease, want)
	}
}
