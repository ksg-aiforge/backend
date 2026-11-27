package cockroach

import (
	"context"
	"crypto/rand"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRecoverProcurementAttachmentsMigration(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	badHash := "ea0cab17fd9c7563bd5810fe32d2265fad6db98b9219951ecc0cfb62c9c0e548"
	tag := "attachment-recovery-" + rand.Text()
	t.Cleanup(func() {
		for _, table := range []string{
			"procurement_qualification", "procurement_work", "procurement_file_version", "procurement_file",
			"procurement_card_version", "procurement",
		} {
			_, err := db.db.ExecContext(
				context.Background(), "DELETE FROM "+table+" WHERE external_id LIKE $1", tag+"%",
			)
			require.NoError(t, err)
		}
	})
	for _, fixture := range []struct {
		source, id, name, url, hash, media string
		active                             bool
	}{
		{"bidzaar", "bad", "Извещение", "https://bidzaar.com/app/files/download/bad", badHash, "text/html", true},
		{"bidzaar", "good", "Извещение", "https://bidzaar.com/app/files/download/good", "valid", "application/pdf", true},
		{"bidzaar", "inactive", "Извещение", "https://bidzaar.com/app/files/download/inactive", badHash, "text/html", false},
		{"other", "same-hash", "Извещение", "https://bidzaar.com/app/files/download/other", badHash, "text/html", true},
		{"roseltorg", "recover", "Проект договора", "https://example.test/file", "valid", "application/pdf", true},
		{"roseltorg", "same-verdict", "Проект договора.pdf", "https://example.test/file", "valid", "application/pdf", true},
	} {
		id := tag + fixture.id
		_, err := db.db.ExecContext(ctx, `
			INSERT INTO procurement (source, external_id, number, summary, status, card_hash)
			VALUES ($1,$2,$2,'{"status":"open"}','open','card')
		`, fixture.source, id)
		require.NoError(t, err)
		_, err = db.db.ExecContext(ctx, `
			INSERT INTO procurement_card_version(source, external_id, hash, card) VALUES($1,$2,'card','{"status":"open"}')
		`, fixture.source, id)
		require.NoError(t, err)
		_, err = db.db.ExecContext(ctx, `
			INSERT INTO procurement_file (source,external_id,file_key,file,active,content_hash,etag,last_modified)
			VALUES ($1,$2,'file',jsonb_build_object('name',$3::STRING,'url',$4::STRING),$5,$6,'validator','date')
		`, fixture.source, id, fixture.name, fixture.url, fixture.active, fixture.hash)
		require.NoError(t, err)
		_, err = db.db.ExecContext(ctx, `
			INSERT INTO procurement_file_version (source,external_id,file_key,hash,object)
			VALUES ($1,$2,'file',$3,jsonb_build_object('mediaType',$4::STRING))
		`, fixture.source, id, fixture.hash, fixture.media)
		require.NoError(t, err)
		_, err = db.db.ExecContext(ctx, `
			INSERT INTO procurement_qualification (source,external_id,input_version,pipeline_version,admission)
			VALUES ($1,$2,'old','rules','[{"state":"review","conditions":[{"reasonCode":"incomplete_source"}]}]')
		`, fixture.source, id)
		require.NoError(t, err)
	}
	_, err := db.db.ExecContext(ctx, `
		INSERT INTO procurement_work (source,external_id,stage,file_key,retry_at,lease_token,lease_until)
		VALUES ('bidzaar',$1,'attachment','file',now(),'old-token',now()+'1 minute'::INTERVAL)
	`, tag+"bad")
	require.NoError(t, err)

	sql, err := EmbedFS.ReadFile("migrations/000010_recover_procurement_attachments.up.sql")
	require.NoError(t, err)
	for range 2 {
		_, err = db.db.ExecContext(ctx, string(sql))
		require.NoError(t, err)
	}

	var repaired, unchanged, history, queued int
	require.NoError(t, db.db.GetContext(ctx, &repaired, `
		SELECT count(*) FROM procurement_file f JOIN procurement_work w USING (source,external_id,file_key)
		WHERE f.source='bidzaar' AND f.external_id=$1 AND f.content_hash IS NULL AND f.etag='' AND f.last_modified=''
		  AND w.retry_at IS NULL AND w.lease_until IS NULL AND w.lease_token IS NULL
		  AND w.last_error='attachment_invalid_content'
	`, tag+"bad"))
	require.Equal(t, 1, repaired)
	require.NoError(t, db.db.GetContext(ctx, &history, `
		SELECT count(*) FROM procurement_file_version WHERE external_id LIKE $1
	`, tag+"%"))
	require.Equal(t, 6, history)
	require.NoError(t, db.db.GetContext(ctx, &unchanged, `
		SELECT count(*) FROM procurement_file WHERE external_id LIKE $1 AND content_hash IS NOT NULL AND etag='validator'
	`, tag+"%"))
	require.Equal(t, 5, unchanged)
	require.NoError(t, db.db.GetContext(ctx, &queued, `
		SELECT count(*) FROM procurement_qualification
		WHERE external_id LIKE $1 AND input_version='recover-attachment-format-v1' AND retry_at IS NOT NULL
	`, tag+"%"))
	require.Equal(t, 1, queued)
}
