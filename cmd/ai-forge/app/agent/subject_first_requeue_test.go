package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

type subjectFirstResetStub struct {
	planned    storage.SubjectFirstRequeueEntry
	applied    []storage.SubjectFirstRequeueEntry
	previewErr error
}

func (s *subjectFirstResetStub) PreviewSubjectFirstRequeue(
	_ context.Context, key entities.ProcurementKey, pipeline, subjectVersion string,
) (storage.SubjectFirstRequeueEntry, storage.SubjectFirstRequeueStatus, error) {

	if key == s.planned.Key && pipeline == s.planned.PipelineVersion && subjectVersion == s.planned.SubjectVersion {
		return s.planned, storage.SubjectFirstRequeueReady, nil
	}
	return storage.SubjectFirstRequeueEntry{}, storage.SubjectFirstRequeueUnmarked, s.previewErr
}

func (s *subjectFirstResetStub) RequeueSubjectFirst(
	_ context.Context, entry storage.SubjectFirstRequeueEntry,
) (storage.SubjectFirstRequeueStatus, error) {

	s.applied = append(s.applied, entry)
	return storage.SubjectFirstRequeueApplied, nil
}

func TestSubjectFirstRequeueWritesOnlyManifestToPreviewOutput(t *testing.T) {
	entry := subjectFirstTestEntry()
	store := &subjectFirstResetStub{planned: entry}
	var manifest, diagnostics bytes.Buffer
	keys := []entities.ProcurementKey{entry.Key, {Source: "test", ExternalID: "unmarked"}}
	require.NoError(t, previewSubjectFirstRequeue(t.Context(), store, keys, entry.PipelineVersion, entry.SubjectVersion,
		&manifest, &diagnostics))
	decoder := json.NewDecoder(&manifest)
	var got storage.SubjectFirstRequeueEntry
	require.NoError(t, decoder.Decode(&got))
	require.Equal(t, entry, got)
	require.ErrorIs(t, decoder.Decode(&got), io.EOF)
	require.Contains(t, diagnostics.String(), "no_matching_subject_result")
	require.Empty(t, store.applied)
}

func TestSubjectFirstRequeueDiscardsPreviewOnLateError(t *testing.T) {
	entry := subjectFirstTestEntry()
	previewErr := errors.New("preview unavailable")
	store := &subjectFirstResetStub{planned: entry, previewErr: previewErr}
	var manifest bytes.Buffer
	keys := []entities.ProcurementKey{entry.Key, {Source: "test", ExternalID: "unavailable"}}
	require.ErrorIs(t, previewSubjectFirstRequeue(t.Context(), store, keys, entry.PipelineVersion, entry.SubjectVersion,
		&manifest, io.Discard), previewErr)
	require.Empty(t, manifest.String())
}

func TestSubjectFirstRequeueChecksWholeManifestBeforeApply(t *testing.T) {
	entry := subjectFirstTestEntry()
	wrong := entry
	wrong.PipelineVersion = "different"
	wrong.Key.ExternalID = "2"
	store := &subjectFirstResetStub{}
	require.ErrorContains(
		t,
		applySubjectFirstRequeue(t.Context(), store, []storage.SubjectFirstRequeueEntry{entry, wrong},
			entry.PipelineVersion, io.Discard),
		"pipeline",
	)
	require.Empty(t, store.applied)
	require.NoError(t, applySubjectFirstRequeue(t.Context(), store, []storage.SubjectFirstRequeueEntry{entry},
		entry.PipelineVersion, io.Discard))
	require.Equal(t, []storage.SubjectFirstRequeueEntry{entry}, store.applied)
}

func TestSubjectFirstRequeueUsesThePipelineVersionOfTheCascadeConfig(t *testing.T) {
	cfg := subjectFirstTestConfig(SubjectFirstConfig{})
	require.NoError(t, cfg.Procurement.applyDefaults())
	want, err := QualificationPipelineVersion(cfg)
	require.NoError(t, err)
	for _, apply := range []bool{false, true} {
		got, pipelineErr := subjectFirstRequeuePipeline(cfg, apply)
		require.NoError(t, pipelineErr)
		require.Equal(t, want, got)
	}

	disabled := false
	off := subjectFirstTestConfig(SubjectFirstConfig{Enabled: &disabled})
	require.NoError(t, off.Procurement.applyDefaults())
	got, err := subjectFirstRequeuePipeline(off, true)
	require.NoError(t, err)
	require.NotEqual(t, want, got, "a config without the cascade has another version: its manifests do not match")

	cfg.Procurement.Qualification = nil
	_, err = subjectFirstRequeuePipeline(cfg, true)
	require.ErrorContains(t, err, "procurement.qualification")
}

func TestSubjectFirstRequeueRejectsDuplicateKeys(t *testing.T) {
	_, err := readSubjectFirstBatch(strings.NewReader(
		"{\"source\":\"x\",\"externalId\":\"1\"}\n{\"source\":\"x\",\"externalId\":\"1\"}\n"),
		func(key entities.ProcurementKey) entities.ProcurementKey { return key })
	require.ErrorContains(t, err, "duplicate")
}

func subjectFirstTestEntry() storage.SubjectFirstRequeueEntry {
	return storage.SubjectFirstRequeueEntry{
		Key: entities.ProcurementKey{
			Source:     "test",
			ExternalID: "1",
		},
		InputVersion:         "input",
		PipelineVersion:      "pipeline",
		SubjectPath:          entities.QualificationSubjectFirst,
		SubjectVersion:       "short",
		AdmissionFingerprint: strings.Repeat("a", 64),
	}
}
