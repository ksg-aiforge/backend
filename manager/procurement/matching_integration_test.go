package procurement

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"git.limits.run/ksg/ai_forge/backend/entities"
	proxy "git.limits.run/ksg/ai_forge/backend/gen/proxy/v1"
	"git.limits.run/ksg/ai_forge/backend/service/catalog/parser"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
	crdb "git.limits.run/ksg/ai_forge/backend/storage/cockroach"
)

const fixtureSKU = "LBW-BK-36M-21-A3"
const fixtureText = "1. " + fixtureSKU + " 1 шт.\n2. OTHER-SKU 1 шт.\nРазрешена подача по отдельным позициям."

type matchingFixture struct {
	proxy.NeuralProxyAPIClient

	page    []byte
	product entities.CatalogProduct
	calls   map[string]int
}

func (f *matchingFixture) Fetch(context.Context, string) ([]byte, error) { return f.page, nil }

func (f *matchingFixture) Extract(
	_ context.Context,
	d entities.QualificationDocument,
) (qualification.DocumentText, error) {

	return qualification.DocumentText{File: d, Text: fixtureText}, nil
}
func (f *matchingFixture) Search(_ context.Context, _ entities.CatalogQuery) ([]int64, error) {
	return []int64{f.product.ProductID}, nil
}
func (f *matchingFixture) CatalogByIDs(context.Context, []int64) ([]entities.CatalogProduct, error) {
	return []entities.CatalogProduct{f.product}, nil
}

func (f *matchingFixture) Chat(
	_ context.Context,
	r *proxy.ChatRequest,
	_ ...grpc.CallOption,
) (*proxy.ChatResponse, error) {

	stage := r.GetResponseFormat().GetName()
	f.calls[stage]++
	var result any
	switch stage {
	case "matching_extract":
		rows := []matching.Line{}
		facts := []matching.Fact{}
		for i, sku := range []string{fixtureSKU, "OTHER-SKU"} {
			source := []string{"d1-1", "d1-2"}[i]
			row := source + "#1"
			raw := strings.Split(fixtureText, "\n")[i]
			rows = append(
				rows,
				matching.Line{
					Ref:     row,
					Anchor:  source,
					Number:  []string{"1", "2"}[i],
					Raw:     raw,
					Sources: []string{source},
				},
			)
			for _, data := range [][2]string{{"sku", sku}, {"order_qty", "1"}, {"order_unit", "шт."}} {
				facts = append(
					facts,
					matching.Fact{
						Target:    row,
						Field:     data[0],
						Value:     data[1],
						Qualifier: "exact",
						Action:    "stated",
						Evidence:  []matching.Evidence{{ID: source, Quote: raw}},
					},
				)
			}
		}
		part := strings.Split(fixtureText, "\n")[2]
		facts = append(
			facts,
			matching.Fact{
				Target:    "lot",
				Field:     partialBid,
				Value:     part,
				Qualifier: permissionAllowed,
				Action:    "stated",
				Evidence:  []matching.Evidence{{ID: "d1-3", Quote: part}},
			},
		)
		result = matching.Extraction{Rows: rows, Facts: facts, NonProduct: []string{}, Unresolved: []matching.Issue{}}
	case "matching_query":
		result = map[string]string{"specific": "Dr.Web", "broad": "Dr.Web"}
	case "matching_select":
		if f.calls[stage] == 1 {
			return nil, status.Error(codes.Unavailable, "test transient")
		}
		result = map[string]any{
			"options": []matching.Assessment{
				{
					ID: "o1",
					Checks: []matching.Check{
						{
							ID:       "r1",
							Verdict:  "yes",
							Evidence: []matching.Evidence{{ID: "p522496.sku", Quote: fixtureSKU}},
						},
						{
							ID:       "raw_consistency",
							Verdict:  "yes",
							Evidence: []matching.Evidence{{ID: "p522496.sku", Quote: fixtureSKU}},
						},
					},
				},
			},
		}
	default:
		return nil, status.Error(codes.InvalidArgument, "stage")
	}
	b, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return &proxy.ChatResponse{
		Content:          string(b),
		Model:            r.GetModel(),
		FinishReason:     proxy.FinishReason_FINISH_REASON_STOP,
		StructuredOutput: &proxy.StructuredOutputResult{Valid: true},
	}, nil
}
func TestMatchingFromAdmissionToPartialDraft(t *testing.T) {
	dsn := os.Getenv("TEST_CRDB_DSN")
	if dsn == "" {
		t.Skip("set TEST_CRDB_DSN to an isolated, migrated database")
	}
	ctx := t.Context()
	db, err := sqlx.ConnectContext(ctx, "pgx", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	store := crdb.New(slog.Default(), db)
	id := rand.Text()
	key := entities.ProcurementKey{Source: "matching-" + id, ExternalID: "42"}
	t.Cleanup(func() {
		cleanup := context.Background()
		require.NoError(t, store.PruneMatches(cleanup, key, nil))
		for _, q := range []string{
			`DELETE FROM procurement_file_version WHERE source=$1`,
			`DELETE FROM procurement_file WHERE source=$1`,
			`DELETE FROM procurement_card_version WHERE source=$1`,
			`DELETE FROM procurement WHERE source=$1`,
		} {
			_, e := db.ExecContext(cleanup, q, key.Source)
			require.NoError(t, e)
		}
		_, e := db.ExecContext(cleanup, "DELETE FROM catalog_search_index WHERE name=$1", id)
		require.NoError(t, e)
	})
	file := entities.ProcurementFile{ID: "f", LotID: "1", Name: "fixture.pdf"}
	price := "150000"
	card := entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{
			Key:          key,
			Status:       entities.ProcurementStatusUnconfirmed,
			Title:        "Лицензии",
			InitialPrice: &price,
		},
		Lots:  []entities.ProcurementLot{{ID: "1", Number: "1"}},
		Files: []entities.ProcurementFile{file},
	}
	raw, err := json.Marshal(card)
	require.NoError(t, err)
	run := func(q string, args ...any) { _, e := db.ExecContext(ctx, q, args...); require.NoError(t, e) }
	run(
		`INSERT INTO procurement(source,external_id,number,summary,status,card_hash) VALUES($1,'42','42',$2::JSONB,'unconfirmed','card')`,
		key.Source,
		string(raw),
	)
	run(
		`INSERT INTO procurement_card_version(source,external_id,hash,card) VALUES($1,'42','card',$2::JSONB)`,
		key.Source,
		string(raw),
	)
	raw, err = json.Marshal(file)
	require.NoError(t, err)
	run(
		`INSERT INTO procurement_file(source,external_id,file_key,file,active,content_hash) VALUES($1,'42','f',$2::JSONB,true,'hash')`,
		key.Source,
		string(raw),
	)
	run(
		`INSERT INTO procurement_file_version(source,external_id,file_key,hash,object) VALUES($1,'42','f','hash','{"key":"fixture","sha256":"hash"}')`,
		key.Source,
	)
	in, _, err := store.ReadQualification(ctx, key, id)
	require.NoError(t, err)
	admission := entities.QualificationAdmission{
		LotID:           "1",
		State:           entities.QualificationAdmitted,
		Selection:       entities.QualificationFull,
		EvaluationState: entities.QualificationEvaluationCurrent,
		NeedsReview:     true,
		ReviewReasons:   []string{"НМЦ не подтверждена."},
	}
	for _, code := range []string{entities.QualificationSoftware, entities.QualificationNMC, entities.QualificationSubmission, entities.QualificationSMB} {
		verdict := entities.QualificationYes
		if code == entities.QualificationNMC {
			verdict = entities.QualificationUnknown
		}
		admission.Conditions = append(
			admission.Conditions,
			entities.QualificationCheck{Code: code, Verdict: verdict, Note: "fixture"},
		)
	}
	raw, err = json.Marshal([]entities.QualificationAdmission{admission})
	require.NoError(t, err)
	run(
		`INSERT INTO procurement_qualification(source,external_id,input_version,pipeline_version,admission) VALUES($1,'42',$2,$3,$4::JSONB)`,
		key.Source,
		in.Version,
		id,
		string(raw),
	)
	run(`UPDATE procurement SET analysis_pending=false WHERE source=$1 AND external_id='42'`, key.Source)
	require.NoError(t, store.BeginIndex(ctx, id, id, time.Now().Add(time.Minute)))
	require.NoError(t, store.FinishIndex(ctx, id, id, "g1", 1))
	f := &matchingFixture{calls: map[string]int{}}
	fd, err := os.Open("../../service/catalog/parser/testdata/drweb_lbw-bk-36m-21-a3-522496.html.gz")
	require.NoError(t, err)
	defer fd.Close()
	reader, err := gzip.NewReader(fd)
	require.NoError(t, err)
	defer reader.Close()
	f.page, err = io.ReadAll(reader)
	require.NoError(t, err)
	f.product, err = parser.Parse(f.page, "https://store.softline.ru/drweb/lbw-bk-36m-21-a3-522496/")
	require.NoError(t, err)
	stages := map[string]matching.StageConfig{}
	for _, stage := range []string{matching.ExtractStage, matching.QueryStage, matching.SelectStage} {
		stages[stage] = matching.StageConfig{Model: "fixture", MaxTokens: 8192, Key: "fixture"}
	}
	n, err := matching.NewNeural(f, store, stages, time.Second, slog.Default())
	require.NoError(t, err)
	m := NewMatchingManager(
		store,
		f,
		n,
		matching.Selector{Index: f, Model: n, Catalog: f, Pages: f},
		MatchingVersions{id, id, n.Version},
	)
	// Place a complete page of older qualifications before the current admitted tender.
	run(`
		INSERT INTO procurement(source,external_id,number,summary,status)
		SELECT $1,'00-'||n::STRING,n::STRING,'{}','open' FROM generate_series(1,50) AS g(n)
	`, key.Source)
	run(`
		INSERT INTO procurement_qualification(source,external_id,input_version,pipeline_version,admission)
		SELECT source,external_id,'old-input','old-qualification','[]'
		FROM procurement WHERE source=$1 AND external_id LIKE '00-%'
	`, key.Source)
	run(`
		INSERT INTO procurement_match(source,external_id,lot,version,scope)
		VALUES($1,'00-1','','old-match','old-scope')
	`, key.Source)
	require.NoError(t, m.Schedule(ctx))
	var queued, stale bool
	require.NoError(t, db.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM procurement_match WHERE source=$1 AND external_id='42' AND lot='1'),
		       EXISTS(SELECT 1 FROM procurement_match WHERE source=$1 AND external_id='00-1')
	`, key.Source).Scan(&queued, &stale))
	require.True(t, queued, "a current admission must be scheduled in the first tick")
	require.False(t, stale, "the scheduler must also prune old matches")
	for range 5 {
		run(`UPDATE procurement_match_work SET retry_at=now() WHERE source=$1`, key.Source)
		_, e := m.ProcessNext(ctx, "matching")
		require.NoError(t, e)
	}
	result, err := m.GetMatching(ctx, key, "1")
	require.NoError(t, err)
	require.Len(t, result.Items, 2)
	require.NotNil(t, result.QuoteDraft, "%+v", result)
	require.True(t, result.NeedsReview)
	require.True(t, result.QuoteDraft.NMCUnconfirmed)
	require.True(t, result.QuoteDraft.RequiresApproval)
	require.Len(t, result.QuoteDraft.Lines, 1)
	require.Equal(t, fixtureSKU, result.QuoteDraft.Lines[0].SKU)
	require.Equal(t, "80192.06", result.QuoteDraft.Total.String())
	require.Equal(t, 1, f.calls["matching_extract"])
	require.Equal(t, 2, f.calls["matching_query"])
	require.Equal(t, 2, f.calls["matching_select"])
	run(`UPDATE procurement SET status='closed' WHERE source=$1 AND external_id='42'`, key.Source)
	result, err = m.GetMatching(ctx, key, "1")
	require.NoError(t, err)
	require.Nil(t, result.QuoteDraft)
}
