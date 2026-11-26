package procurement

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	s3client "git.limits.run/ksg/ai_forge/backend/pkg/s3"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/tektorg"
	sqlstorage "git.limits.run/ksg/ai_forge/backend/storage/cockroach"
	objectstorage "git.limits.run/ksg/ai_forge/backend/storage/s3"
)

const fixtureFile = "synthetic procurement requirements"

func TestProcurementTEKTorgEndToEnd(t *testing.T) {
	dsn := os.Getenv("TEST_CRDB_DSN")
	if dsn == "" {
		t.Skip("set TEST_CRDB_DSN to an isolated, migrated CockroachDB database")
	}

	db, err := sqlx.ConnectContext(t.Context(), "pgx", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	bucket := &bucketFixture{objects: make(map[string][]byte)}
	bucketServer := httptest.NewServer(bucket)
	t.Cleanup(bucketServer.Close)
	objectClient, err := s3client.New(&s3client.Config{Endpoint: bucketServer.URL, Bucket: "fixture-bucket"})
	require.NoError(t, err)

	sourceServer := fixtureMarketplace(t)
	endpoint, err := url.Parse(sourceServer.URL)
	require.NoError(t, err)

	manager := New(sqlstorage.New(slog.Default(), db), objectstorage.New(objectClient), map[string]Settings{
		tektorg.ID: {
			Connector: tektorg.New(sourceServer.Client(), endpoint), Overlap: time.Hour, RefreshInterval: time.Hour,
		},
	})
	ctx := t.Context()

	performed, err := manager.Poll(ctx, tektorg.ID, entities.ProcurementPollBootstrap)
	require.NoError(t, err)
	require.True(t, performed)
	for _, stage := range []entities.ProcurementStage{entities.ProcurementStageCard, entities.ProcurementStageAttachment} {
		worked, processErr := manager.ProcessNext(ctx, stage)
		require.NoError(t, processErr)
		require.True(t, worked, "stage %s", stage)
	}

	checkCounts := func() {
		t.Helper()
		for _, table := range []string{"procurement", "procurement_card_version", "procurement_file_version"} {
			count := -1
			query := "SELECT count(*) FROM " + table + " WHERE source = $1 AND external_id = $2"
			require.NoError(t, db.GetContext(ctx, &count, query, tektorg.ID, "956493"))
			require.Equal(t, 1, count, "%s", table)
		}
	}
	checkCounts()

	digest := sha256.Sum256([]byte(fixtureFile))
	bucket.mu.Lock()
	stored := bucket.objects["/fixture-bucket/sha256/"+hex.EncodeToString(digest[:])]
	bucket.mu.Unlock()
	require.Equal(t, fixtureFile, string(stored))

	performed, err = manager.Poll(ctx, tektorg.ID, entities.ProcurementPollIncremental)
	require.NoError(t, err)
	require.True(t, performed)
	checkCounts()
	var through time.Time
	err = db.GetContext(ctx, &through, "SELECT completed_through FROM procurement_source_state WHERE source = $1",
		tektorg.ID)
	require.NoError(t, err)
	require.False(t, through.IsZero())
}

func fixtureMarketplace(t *testing.T) *httptest.Server {
	t.Helper()

	body, err := os.ReadFile("../../service/procurement/source/tektorg/testdata/market.xml")
	require.NoError(t, err)
	fixture := strings.NewReplacer(
		"<totalProcedures>2", "<totalProcedures>1",
		"<totalPage>2", "<totalPage>1",
		"2026-11-19T17:00:00+03:00", "2035-11-19T17:00:00+03:00",
	).Replace(string(body))

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/spec.pdf" {
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = io.WriteString(w, fixtureFile)

			return
		}
		if req.Method != http.MethodPost {
			http.Error(w, "invalid test request", http.StatusNotFound)
			return
		}

		_, _ = io.WriteString(w, strings.ReplaceAll(fixture, "https://example.org", "http://"+req.Host))
	}))
	t.Cleanup(server.Close)

	return server
}

type bucketFixture struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (s *bucketFixture) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodGet && req.URL.Query().Has("location") {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, "<LocationConstraint>us-east-1</LocationConstraint>")

		return
	}
	if req.Method != http.MethodPut {
		http.Error(w, "unexpected S3 operation", http.StatusNotFound)
		return
	}

	data, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, "cannot read upload", http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.objects[req.URL.Path]; exists && req.Header.Get("If-None-Match") == "*" {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusPreconditionFailed)
		_, _ = io.WriteString(w, "<Error><Code>PreconditionFailed</Code></Error>")

		return
	}

	s.objects[req.URL.Path] = data
	w.Header().Set("ETag", `"fixture"`)
	w.WriteHeader(http.StatusOK)
}
