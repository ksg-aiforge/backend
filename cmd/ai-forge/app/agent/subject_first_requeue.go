package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/pkg/cockroach"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
	"git.limits.run/ksg/ai_forge/backend/storage"
	crdb "git.limits.run/ksg/ai_forge/backend/storage/cockroach"
)

const subjectFirstRequeueMaxKeys = 100

type subjectFirstRequeueStore interface {
	PreviewSubjectFirstRequeue(context.Context, entities.ProcurementKey, string, string) (
		storage.SubjectFirstRequeueEntry, storage.SubjectFirstRequeueStatus, error,
	)
	RequeueSubjectFirst(context.Context, storage.SubjectFirstRequeueEntry) (storage.SubjectFirstRequeueStatus, error)
}

type subjectFirstRequeueOptions struct {
	flags          Flags
	keysFile       string
	manifestFile   string
	subjectVersion string
	apply          bool
}

func NewSubjectFirstRequeueCommand() *cobra.Command {
	options := subjectFirstRequeueOptions{flags: NewFlags()}
	command := &cobra.Command{
		Use:   "requeue-subject-first",
		Short: "Preview or requeue explicit subject-first qualification results",
		Args:  cobra.NoArgs,
		RunE:  options.run,
	}
	options.flags.Register(command.Flags())
	command.Flags().StringVar(&options.keysFile, "keys-file", "", "JSONL purchase keys to preview (at most 100)")
	command.Flags().StringVar(&options.manifestFile, "manifest", "", "JSONL manifest emitted by preview")
	command.Flags().
		StringVar(&options.subjectVersion, "subject-version", "", "saved subject classifier version to preview")
	command.Flags().BoolVar(&options.apply, "apply", false, "requeue results matching the manifest")
	return command
}

func (o *subjectFirstRequeueOptions) run(cmd *cobra.Command, _ []string) error {
	inputFile, err := o.inputFile()
	if err != nil {
		return err
	}
	config, err := LoadConfig(o.flags.Config)
	if err != nil {
		return err
	}
	pipeline, err := subjectFirstRequeuePipeline(config, o.apply)
	if err != nil {
		return err
	}
	if config.Cockroach == nil {
		return errors.New("cockroach config is required")
	}
	input, err := os.Open(inputFile)
	if err != nil {
		return fmt.Errorf("opening subject-first requeue input: %w", err)
	}
	defer func() { _ = input.Close() }()

	diagnostics := cmd.ErrOrStderr()
	logger := slog.New(slog.NewJSONHandler(diagnostics, nil))
	db, err := cockroach.New(cmd.Context(), config.Cockroach, logger)
	if err != nil {
		return fmt.Errorf("initializing requeue storage: %w", err)
	}
	defer func() { _ = db.Close() }()

	store := crdb.New(logger, db)
	if o.apply {
		entries, readErr := readSubjectFirstBatch(
			input,
			func(entry storage.SubjectFirstRequeueEntry) entities.ProcurementKey {
				return entry.Key
			},
		)
		if readErr != nil {
			return readErr
		}
		return applySubjectFirstRequeue(cmd.Context(), store, entries, pipeline, diagnostics)
	}
	keys, err := readSubjectFirstBatch(input, func(key entities.ProcurementKey) entities.ProcurementKey { return key })
	if err != nil {
		return err
	}
	return previewSubjectFirstRequeue(
		cmd.Context(),
		store,
		keys,
		pipeline,
		o.subjectVersion,
		cmd.OutOrStdout(),
		diagnostics,
	)
}

func (o *subjectFirstRequeueOptions) inputFile() (string, error) {
	if o.apply {
		if o.manifestFile == "" || o.keysFile != "" || o.subjectVersion != "" {
			return "", errors.New("apply requires --manifest and accepts no preview flags")
		}
		return o.manifestFile, nil
	}
	if o.keysFile == "" || strings.TrimSpace(o.subjectVersion) == "" || o.manifestFile != "" {
		return "", errors.New("preview requires --keys-file and --subject-version")
	}
	return o.keysFile, nil
}

func subjectFirstRequeuePipeline(config *Config, apply bool) (string, error) {
	settings := config.Procurement.Qualification
	if apply && (settings == nil || settings.SubjectFirst.Percent != 0) {
		return "", errors.New("requeue requires procurement.qualification.subjectFirst.percent: 0")
	}
	stage := config.LLMStages[qualificationLLMStage]
	if stage.Provider != qualification.ProviderOpenRouter || stage.Model == "" || stage.MaxTokens <= 0 {
		return "", errors.New("llmStages.procurementQualification must specify an openrouter model and maxTokens")
	}
	return qualification.PipelineVersion(qualification.NeuralSettings{
		Provider: stage.Provider, Model: stage.Model, Reasoning: stage.Reasoning, MaxTokens: stage.MaxTokens,
	})
}

func readSubjectFirstBatch[T any](
	input io.Reader, keyOf func(T) entities.ProcurementKey,
) ([]T, error) {

	var entries []T
	seen := make(map[entities.ProcurementKey]struct{})
	scanner := bufio.NewScanner(input)
	for line := 1; scanner.Scan(); line++ {
		var entry T
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			return nil, fmt.Errorf("invalid requeue JSON on line %d: %w", line, err)
		}
		key := keyOf(entry)
		if strings.TrimSpace(key.Source) == "" || strings.TrimSpace(key.ExternalID) == "" {
			return nil, fmt.Errorf("requeue key on line %d requires source and externalId", line)
		}
		if _, duplicate := seen[key]; duplicate {
			return nil, fmt.Errorf("duplicate requeue key on line %d", line)
		}
		seen[key] = struct{}{}
		entries = append(entries, entry)
		if len(entries) > subjectFirstRequeueMaxKeys {
			return nil, fmt.Errorf("requeue input exceeds %d keys", subjectFirstRequeueMaxKeys)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading requeue input: %w", err)
	}
	return entries, nil
}

func previewSubjectFirstRequeue(
	ctx context.Context, store subjectFirstRequeueStore, keys []entities.ProcurementKey,
	pipeline, subjectVersion string, manifest, diagnostics io.Writer,
) error {

	var pending bytes.Buffer
	encoder := json.NewEncoder(&pending)
	for _, key := range keys {
		entry, status, err := store.PreviewSubjectFirstRequeue(ctx, key, pipeline, subjectVersion)
		if err != nil {
			return fmt.Errorf("previewing subject-first requeue for %q/%q: %w", key.Source, key.ExternalID, err)
		}
		if status != storage.SubjectFirstRequeueReady {
			if err = writeSubjectFirstRequeueStatus(diagnostics, key, status); err != nil {
				return err
			}
			continue
		}
		if err = encoder.Encode(entry); err != nil {
			return fmt.Errorf("encoding requeue manifest: %w", err)
		}
	}
	if _, err := pending.WriteTo(manifest); err != nil {
		return fmt.Errorf("writing requeue manifest: %w", err)
	}
	return nil
}

func applySubjectFirstRequeue(
	ctx context.Context, store subjectFirstRequeueStore, entries []storage.SubjectFirstRequeueEntry,
	pipeline string, diagnostics io.Writer,
) error {

	for i, entry := range entries {
		if entry.PipelineVersion != pipeline {
			return fmt.Errorf("requeue manifest line %d has a different qualification pipeline", i+1)
		}
		hash, err := hex.DecodeString(entry.AdmissionFingerprint)
		if err != nil || len(hash) != 32 || entry.InputVersion == "" || entry.SubjectVersion == "" ||
			!entry.SubjectPath.IsCanary() {

			return fmt.Errorf("incomplete or invalid requeue manifest line %d", i+1)
		}
	}
	for _, entry := range entries {
		status, err := store.RequeueSubjectFirst(ctx, entry)
		if err != nil {
			return fmt.Errorf("requeueing subject-first qualification for %q/%q: %w",
				entry.Key.Source, entry.Key.ExternalID, err)
		}
		if err = writeSubjectFirstRequeueStatus(diagnostics, entry.Key, status); err != nil {
			return err
		}
	}
	return nil
}

func writeSubjectFirstRequeueStatus(
	w io.Writer,
	key entities.ProcurementKey,
	status storage.SubjectFirstRequeueStatus,
) error {

	if _, err := fmt.Fprintf(w, "%q/%q: %s\n", key.Source, key.ExternalID, status); err != nil {
		return fmt.Errorf("writing subject-first requeue status: %w", err)
	}
	return nil
}
