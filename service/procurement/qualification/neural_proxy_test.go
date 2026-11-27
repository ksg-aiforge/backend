package qualification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	proxyv1 "git.limits.run/ksg/ai_forge/backend/gen/proxy/v1"
)

const (
	testModel = "openai/gpt-oss-20b"
	testKey   = "test-provider-key"
)

func TestNeuralProxyChat(t *testing.T) {
	requests := make(chan *proxyv1.ChatRequest, 2)
	rpc := testChatClient(t, func(ctx context.Context, request *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error) {
		if keys := metadata.ValueFromIncomingContext(ctx, "x-provider-key"); len(keys) != 1 || keys[0] != testKey {
			return nil, status.Error(codes.Unauthenticated, "missing provider key")
		}
		requests <- request
		return validChatResponse(), nil
	})
	settings := testNeuralSettings()
	settings.Reasoning = reasoningMedium
	settings.MaxTokens = 1200
	model, err := NewNeuralProxy(rpc, testKey, settings)
	require.NoError(t, err)
	for _, lot := range []string{"1", "2"} {
		findings, usage, callErr := model.Assess(t.Context(), ModelRequest{Criteria: []string{"nmc_limit"}, LotID: lot})
		require.NoError(t, callErr)
		require.Len(t, findings, 1)
		require.Equal(t, "nmc_limit", findings[0].Code)
		require.Equal(t, testModel, usage.Model)
	}

	first, second := <-requests, <-requests
	require.NotEmpty(t, first.GetSessionId())
	require.Equal(t, first.GetSessionId(), second.GetSessionId())
	require.Equal(t, proxyv1.Provider_PROVIDER_OPENROUTER, first.GetProvider())
	require.Equal(t, testModel, first.GetModel())
	require.Equal(t, proxyv1.ReasoningEffort_REASONING_EFFORT_MEDIUM, first.GetReasoningEffort())
	require.EqualValues(t, 1200, first.GetMaxTokens())
	require.Equal(t, proxyv1.ResponseFormat_KIND_JSON_SCHEMA, first.GetResponseFormat().GetKind())
	require.Equal(t, "procurement_findings", first.GetResponseFormat().GetName())
	require.JSONEq(t, findingsSchema, first.GetResponseFormat().GetSchema())
	require.Equal(t, proxyv1.StrictnessLevel_STRICTNESS_LEVEL_REQUIRE, first.GetStrictness().GetStructuredOutput())
	require.Len(t, first.GetMessages(), 2)
	require.Equal(t, proxyv1.Role_ROLE_SYSTEM, first.GetMessages()[0].GetRole())
	require.Equal(t, first.GetMessages()[0].GetContent(), second.GetMessages()[0].GetContent())
	require.Equal(t, proxyv1.Role_ROLE_USER, first.GetMessages()[1].GetRole())
	require.NotEqual(t, first.GetMessages()[1].GetContent(), second.GetMessages()[1].GetContent())

	for _, variant := range []NeuralSettings{
		{Provider: ProviderOpenRouter, Model: "other-model", Reasoning: reasoningMedium, MaxTokens: 1200},
		{Provider: ProviderOpenRouter, Model: testModel, Reasoning: reasoningLow, MaxTokens: 1200},
		{Provider: ProviderOpenRouter, Model: testModel, Reasoning: reasoningMedium, MaxTokens: 2800},
	} {
		other, buildErr := NewNeuralProxy(rpc, testKey, variant)
		require.NoError(t, buildErr)
		require.NotEqual(t, model.Version(), other.Version())
		require.NotEqual(t, model.session, other.session)
	}
}

func TestNeuralProxyRespectsConfiguredCallTimeout(t *testing.T) {
	client := testChatClient(t, func(ctx context.Context, _ *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	settings := testNeuralSettings()
	settings.CallTimeout = 25 * time.Millisecond
	model, err := NewNeuralProxy(client, testKey, settings)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, _, err = model.Assess(ctx, ModelRequest{Criteria: []string{"nmc_limit"}})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NoError(t, ctx.Err())
}

func TestNeuralProxyCacheUsage(t *testing.T) {
	const field = "openrouter.prompt_tokens_details.cached_tokens"
	for _, test := range []struct {
		name  string
		usage *proxyv1.Usage
		want  *int64
	}{
		{name: "positive", usage: &proxyv1.Usage{CachedTokens: 12}, want: proto.Int64(12)},
		{name: "explicit zero", usage: &proxyv1.Usage{ProviderRaw: map[string]int64{field: 0}}, want: proto.Int64(0)},
		{name: "omitted field", usage: &proxyv1.Usage{PromptTokens: 5}},
		{name: "omitted usage"},
	} {
		t.Run(test.name, func(t *testing.T) {
			rpc := testChatClient(t, func(context.Context, *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error) {
				response := validChatResponse()
				response.Usage = test.usage
				return response, nil
			})
			model, err := NewNeuralProxy(rpc, testKey, testNeuralSettings())
			require.NoError(t, err)
			_, usage, err := model.Assess(t.Context(), ModelRequest{Criteria: []string{"nmc_limit"}})
			require.NoError(t, err)
			require.Equal(t, test.want, usage.CachedTokens)
			if test.usage == nil {
				require.Nil(t, usage.PromptTokens)
			} else {
				require.Equal(t, proto.Int64(test.usage.GetPromptTokens()), usage.PromptTokens)
			}
		})
	}
}

func TestNeuralProxyRejectsInvalidResponse(t *testing.T) {
	for _, test := range []struct {
		name   string
		answer func(*proxyv1.ChatResponse) error
	}{
		{name: "RPC error", answer: func(*proxyv1.ChatResponse) error {
			return status.Error(codes.Unavailable, "upstream unavailable")
		}},
		{name: "truncation", answer: func(r *proxyv1.ChatResponse) error {
			r.FinishReason = proxyv1.FinishReason_FINISH_REASON_LENGTH
			return nil
		}},
		{name: "schema rejected", answer: func(r *proxyv1.ChatResponse) error {
			r.StructuredOutput.Valid = false
			return nil
		}},
		{name: "schema result absent", answer: func(r *proxyv1.ChatResponse) error {
			r.StructuredOutput = nil
			return nil
		}},
		{name: "malformed JSON", answer: func(r *proxyv1.ChatResponse) error {
			r.Content = `{"findings":[]}{}`
			return nil
		}},
		{name: "model mismatch", answer: func(r *proxyv1.ChatResponse) error {
			r.Model = "wrong"
			return nil
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			rpc := testChatClient(t, func(context.Context, *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error) {
				response := validChatResponse()
				return response, test.answer(response)
			})
			model, err := NewNeuralProxy(rpc, testKey, testNeuralSettings())
			require.NoError(t, err)
			findings, _, err := model.Assess(t.Context(), ModelRequest{Criteria: []string{"nmc_limit"}})
			require.Error(t, err)
			require.Empty(t, findings)
		})
	}
}

func TestNeuralProxyFirstCall(t *testing.T) {
	for _, test := range []struct {
		name           string
		leaderFails    bool
		cancelFollower bool
	}{
		{name: "success"},
		{name: "leader failure", leaderFails: true},
		{name: "follower cancellation", cancelFollower: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			entered := make(chan string, 2)
			release := make(chan struct{})
			rpc := blockingChatClient(t, test.leaderFails, entered, release)
			model, err := NewNeuralProxy(rpc, testKey, testNeuralSettings())
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			leader := assessInBackground(ctx, model, "first")
			first := receiveTestValue(ctx, t, entered)
			followerCtx, cancelFollower := context.WithCancel(ctx)
			defer cancelFollower()
			follower := assessInBackground(followerCtx, model, "second")
			select {
			case <-entered:
				t.Fatal("follower reached NeuralProxy before the leader finished")
			case <-time.After(40 * time.Millisecond):
			}
			if test.cancelFollower {
				cancelFollower()
				require.ErrorIs(t, receiveTestValue(ctx, t, follower), context.Canceled)
			}
			close(release)
			require.Equal(t, test.leaderFails, receiveTestValue(ctx, t, leader) != nil)
			if !test.cancelFollower {
				require.Equal(t, first, receiveTestValue(ctx, t, entered))
				require.NoError(t, receiveTestValue(ctx, t, follower))
			}
		})
	}
}

func blockingChatClient(
	t *testing.T, leaderFails bool, entered chan<- string, release <-chan struct{},
) proxyv1.NeuralProxyAPIClient {

	t.Helper()
	handle := func(ctx context.Context, request *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error) {
		entered <- request.GetSessionId()
		if !strings.Contains(request.GetMessages()[1].GetContent(), `"lot_id":"first"`) {
			return validChatResponse(), nil
		}
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if leaderFails {
			return nil, status.Error(codes.Unavailable, "leader failed")
		}
		return validChatResponse(), nil
	}
	return testChatClient(t, handle)
}

func assessInBackground(ctx context.Context, model *NeuralProxy, lotID string) <-chan error {
	result := make(chan error, 1)
	go func() {
		_, _, err := model.Assess(ctx, ModelRequest{Criteria: []string{"nmc_limit"}, LotID: lotID})
		result <- err
	}()
	return result
}

func TestNeuralProxyFirstCallWaitLimit(t *testing.T) {
	model, err := NewNeuralProxy(nil, testKey, testNeuralSettings())
	require.NoError(t, err)
	first, err := model.acquire(t.Context(), time.Second)
	require.NoError(t, err)
	require.True(t, first)
	owner, err := model.acquire(t.Context(), time.Millisecond)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.False(t, owner)
}

func receiveTestValue[T any](ctx context.Context, t *testing.T, values <-chan T) T {
	t.Helper()
	select {
	case value := <-values:
		return value
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		var zero T
		return zero
	}
}

type testNeuralProxyServer struct {
	proxyv1.UnimplementedNeuralProxyAPIServer

	chat func(context.Context, *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error)
}

func (s testNeuralProxyServer) Chat(ctx context.Context, request *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error) {
	response, err := s.chat(ctx, request)
	if err == nil && response.GetContent() == "" {
		var input ModelRequest
		if err = json.Unmarshal([]byte(request.GetMessages()[1].GetContent()), &input); err != nil {
			return nil, err
		}
		response.Content = fmt.Sprintf(
			`{"findings":[{"code":%q,"verdict":"unclear","lot_id":%q,"reason":"НМЦ не указана","stage":"unknown","value":"","currency":"","evidence":[]}]}`,
			input.Criteria[0],
			input.LotID,
		)
	}
	return response, err
}

func testChatClient(
	t *testing.T,
	handler func(context.Context, *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error),
) proxyv1.NeuralProxyAPIClient {

	t.Helper()
	transport := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	proxyv1.RegisterNeuralProxyAPIServer(server, testNeuralProxyServer{chat: handler})
	go func() {
		if err := server.Serve(transport); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Error(err)
		}
	}()
	t.Cleanup(server.Stop)
	connection, err := grpc.NewClient(
		"passthrough:///neural-proxy",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return transport.DialContext(ctx)
		}),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = connection.Close() })
	return proxyv1.NewNeuralProxyAPIClient(connection)
}

func validChatResponse() *proxyv1.ChatResponse {
	return &proxyv1.ChatResponse{
		Model:            testModel,
		FinishReason:     proxyv1.FinishReason_FINISH_REASON_STOP,
		StructuredOutput: &proxyv1.StructuredOutputResult{Valid: true},
	}
}

func testNeuralSettings() NeuralSettings {
	return NeuralSettings{Provider: ProviderOpenRouter, Model: testModel, Reasoning: reasoningLow, MaxTokens: 2800}
}

func TestNeuralProxyNormalizesRPCDeadline(t *testing.T) {
	client := testChatClient(t, func(context.Context, *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error) {
		return nil, status.Error(codes.DeadlineExceeded, "upstream deadline")
	})
	model, err := NewNeuralProxy(client, testKey, testNeuralSettings())
	require.NoError(t, err)
	_, _, err = model.Assess(t.Context(), ModelRequest{Criteria: []string{"nmc_limit"}})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NoError(t, t.Context().Err())
}
