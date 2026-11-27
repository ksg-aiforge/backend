// Package matching extracts procurement requirements and evaluates catalog offers.
package matching

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"git.limits.run/ksg/ai_forge/backend/entities"
	proxy "git.limits.run/ksg/ai_forge/backend/gen/proxy/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"log/slog"
	"strings"
	"sync"
	"time"
)

const (
	ExtractStage = "extract"
	QueryStage   = "query"
	SelectStage  = "select"
)

//go:embed prompts/*
var prompts embed.FS

type schema struct {
	Type       string
	Properties map[string]schema
	Required   []string
	Enum       []string
	Items      *schema
}

func (s schema) accept(v any) bool {
	switch s.Type {
	case "object":
		obj, ok := v.(map[string]any)
		if !ok || len(obj) != len(s.Required) {
			return false
		}
		for _, key := range s.Required {
			value, exists := obj[key]
			if !exists || !s.Properties[key].accept(value) {
				return false
			}
		}
	case "string":
		text, ok := v.(string)
		if !ok {
			return false
		}
		if len(s.Enum) > 0 {
			for _, e := range s.Enum {
				if e == text {
					return true
				}
			}
			return false
		}
	case "array":
		list, ok := v.([]any)
		if !ok || s.Items == nil {
			return false
		}
		for _, one := range list {
			if !s.Items.accept(one) {
				return false
			}
		}
	default:
		return false
	}
	return true
}

type promptSpec struct {
	system, shape string
	root          schema
}

func loadPrompt(stage string) (promptSpec, error) {
	var p promptSpec
	common, err := prompts.ReadFile("prompts/common.txt")
	if err != nil {
		return p, err
	}
	text, err := prompts.ReadFile("prompts/" + stage + ".txt")
	if err != nil {
		return p, err
	}
	raw, err := prompts.ReadFile("prompts/" + stage + ".schema.json")
	if err != nil {
		return p, err
	}
	p.system = string(common) + "\n" + string(text)
	p.shape = string(raw)
	err = json.Unmarshal(raw, &p.root)
	return p, err
}
func (p promptSpec) validate(b []byte) error {
	var v any
	if json.Unmarshal(b, &v) != nil || !p.root.accept(v) {
		return errors.New("model response violates schema")
	}
	return nil
}

type StageConfig struct {
	Model, Key, Reasoning string
	MaxTokens             int32
}
type modelStage struct {
	config  StageConfig
	spec    promptSpec
	version string
	effort  proxy.ReasoningEffort
}
type callJournal interface {
	ReserveCall(context.Context, entities.MatchClaim, string) (json.RawMessage, int, error)
	SaveCall(context.Context, entities.MatchClaim, string, json.RawMessage) error
}
type Neural struct {
	client   proxy.NeuralProxyAPIClient
	stages   map[string]modelStage
	journal  callJournal
	timeout  time.Duration
	log      *slog.Logger
	sessions sessionGate
	Version  string
}

func Digest(parts ...string) string {
	b, _ := json.Marshal(parts)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func NewNeural(client proxy.NeuralProxyAPIClient, journal callJournal, configs map[string]StageConfig, timeout time.Duration, log *slog.Logger) (*Neural, error) {
	n := &Neural{client: client, journal: journal, stages: map[string]modelStage{}, timeout: timeout, log: log}
	if n.timeout == 0 {
		n.timeout = 75 * time.Second
	}
	if n.timeout < 0 {
		return nil, errors.New("invalid matching timeout")
	}
	versions := []string{"matching-v1"}
	for _, id := range []string{ExtractStage, QueryStage, SelectStage} {
		c := configs[id]
		if c.Key == "" || c.Model == "" || c.MaxTokens < 1 {
			return nil, fmt.Errorf("incomplete %s model settings", id)
		}
		effort := proxy.ReasoningEffort_REASONING_EFFORT_UNSPECIFIED
		if c.Reasoning != "" {
			v, ok := proxy.ReasoningEffort_value["REASONING_EFFORT_"+strings.ToUpper(c.Reasoning)]
			if !ok {
				return nil, errors.New("invalid reasoning effort")
			}
			effort = proxy.ReasoningEffort(v)
		}
		p, err := loadPrompt(id)
		if err != nil {
			return nil, err
		}
		version := Digest(id, p.system, p.shape, c.Model, c.Reasoning, fmt.Sprint(c.MaxTokens))
		versions = append(versions, version)
		n.stages[id] = modelStage{c, p, version, effort}
	}
	n.Version = Digest(versions...)
	return n, nil
}

type Failure struct {
	Code  string
	Retry bool
}

func (f *Failure) Error() string { return f.Code }
func retryRPC(err error) bool {
	st, _ := status.FromError(err)
	for _, d := range st.Details() {
		if e, ok := d.(*proxy.ProxyError); ok {
			switch e.GetCategory() {
			case proxy.Category_CATEGORY_AUTH, proxy.Category_CATEGORY_INVALID_REQUEST, proxy.Category_CATEGORY_CAPABILITY_REQUIRED:
				return false
			}
			return e.GetRetryable()
		}
	}
	switch st.Code() {
	case codes.Unavailable, codes.ResourceExhausted, codes.DeadlineExceeded, codes.Internal, codes.Aborted:
		return true
	}
	return false
}

type sessionEntry struct {
	ready chan struct{}
	warm  time.Time
}
type sessionGate struct {
	mu      sync.Mutex
	entries map[string]*sessionEntry
}

func (g *sessionGate) acquire(ctx context.Context, key string) (func(bool), error) {
	g.mu.Lock()
	if g.entries == nil {
		g.entries = map[string]*sessionEntry{}
	}
	now := time.Now()
	e := g.entries[key]
	if e != nil && e.warm.After(now) {
		g.mu.Unlock()
		return nil, nil
	}
	if e != nil && e.ready != nil {
		ch := e.ready
		g.mu.Unlock()
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return nil, nil
		case <-ch:
			return nil, nil
		}
	}
	if len(g.entries) >= 1024 {
		for k, v := range g.entries {
			if v.ready == nil && !v.warm.After(now) {
				delete(g.entries, k)
			}
		}
		if len(g.entries) >= 1024 {
			g.mu.Unlock()
			return nil, nil
		}
	}
	e = &sessionEntry{ready: make(chan struct{})}
	g.entries[key] = e
	g.mu.Unlock()
	return func(success bool) {
		g.mu.Lock()
		defer g.mu.Unlock()
		close(e.ready)
		e.ready = nil
		if success {
			e.warm = time.Now().Add(5 * time.Minute)
		} else {
			delete(g.entries, key)
		}
	}, nil
}

// Run caches only locally validated structured results. Each reservation precedes its paid RPC.
func (n *Neural) Run(ctx context.Context, c entities.MatchClaim, stage string, input any, accept func([]byte) error) error {
	st, ok := n.stages[stage]
	if !ok {
		return errors.New("unknown model stage")
	}
	payload, err := json.Marshal(input)
	if err != nil {
		return err
	}
	key := Digest(st.version, string(payload))
	session := Digest(c.Source, c.ExternalID, c.Lot, c.Version, st.version)
	release, err := n.sessions.acquire(ctx, session)
	if err != nil {
		return err
	}
	good := false
	if release != nil {
		defer func() { release(good) }()
	}
	cached, attempt, err := n.journal.ReserveCall(ctx, c, key)
	if err != nil {
		return err
	}
	validate := func(b []byte) error {
		if err := st.spec.validate(b); err != nil {
			return err
		}
		return accept(b)
	}
	if cached != nil {
		err = validate(cached)
		good = err == nil
		return err
	}
	requestCtx, cancel := context.WithTimeout(ctx, n.timeout)
	defer cancel()
	requestCtx = metadata.AppendToOutgoingContext(requestCtx, "x-provider-key", st.config.Key)
	start := time.Now()
	res, err := n.client.Chat(requestCtx, &proxy.ChatRequest{Provider: proxy.Provider_PROVIDER_OPENROUTER, Model: st.config.Model, SessionId: &session, ReasoningEffort: st.effort, MaxTokens: &st.config.MaxTokens,
		Messages:       []*proxy.Message{{Role: proxy.Role_ROLE_SYSTEM, Content: st.spec.system}, {Role: proxy.Role_ROLE_USER, Content: string(payload)}},
		ResponseFormat: &proxy.ResponseFormat{Kind: proxy.ResponseFormat_KIND_JSON_SCHEMA, Name: "matching_" + stage, Schema: st.spec.shape}, Strictness: &proxy.Strictness{StructuredOutput: proxy.StrictnessLevel_STRICTNESS_LEVEL_REQUIRE}})
	attrs := []any{"stage", stage, "model", st.config.Model, "attempt", attempt, "duration", time.Since(start)}
	if usage := res.GetUsage(); usage != nil {
		attrs = append(attrs, "input_tokens", usage.GetPromptTokens(), "cached_tokens", usage.GetCachedTokens(), "output_tokens", usage.GetCompletionTokens())
	}
	attrs = append(attrs, "rpc_code", status.Code(err).String(), "finish_reason", res.GetFinishReason().String())
	n.log.InfoContext(ctx, "matching model call", attrs...)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &Failure{Code: "model_rpc_" + status.Code(err).String(), Retry: attempt < 3 && retryRPC(err)}
	}
	if res.GetModel() != st.config.Model || res.GetFinishReason() != proxy.FinishReason_FINISH_REASON_STOP || !res.GetStructuredOutput().GetValid() {
		return &Failure{Code: "model_response_incomplete"}
	}
	raw := []byte(res.GetContent())
	if err := validate(raw); err != nil {
		return &Failure{Code: "model_response_invalid"}
	}
	if err := n.journal.SaveCall(ctx, c, key, raw); err != nil {
		return err
	}
	good = true
	return nil
}
