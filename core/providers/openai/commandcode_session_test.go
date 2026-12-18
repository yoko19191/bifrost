package openai

import (
	"context"
	"net"
	"net/http"
	"regexp"
	"sync"
	"testing"

	providerUtils "github.com/maximhq/bifrost/core/providers/utils"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/valyala/fasthttp/fasthttputil"
)

var commandCodeTestUUIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func newCommandCodeTestOpenAIProvider(ln *fasthttputil.InmemoryListener, baseURL string, customName string, extraHeaders map[string]schemas.SecretVar) *OpenAIProvider {
	cfg := &schemas.ProviderConfig{
		NetworkConfig: schemas.NetworkConfig{
			BaseURL:             baseURL,
			AllowPrivateNetwork: true,
			ExtraHeaders:        extraHeaders,
		},
	}
	if customName != "" {
		cfg.CustomProviderConfig = &schemas.CustomProviderConfig{
			CustomProviderKey: customName,
			BaseProviderType:  schemas.OpenAI,
		}
	}
	p := NewOpenAIProvider(cfg, passthroughTestLogger{})
	dial := func(_ string) (net.Conn, error) { return ln.Dial() }
	p.client.Dial = dial
	p.streamingClient.Dial = dial
	return p
}

func TestOpenAIProvider_CommandCodeSessionHeader(t *testing.T) {
	var (
		mu          sync.Mutex
		lastPath    string
		lastHeaders http.Header
	)
	ln := fasthttputil.NewInmemoryListener()
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			lastPath = r.URL.Path
			lastHeaders = r.Header.Clone()
			mu.Unlock()

			switch r.URL.Path {
			case "/v1/models":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"object":"list","data":[]}`))
			case "/v1/chat/completions":
				buf := make([]byte, 4096)
				n, _ := r.Body.Read(buf)
				if n > 0 && containsStreamTrue(buf[:n]) {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"model\":\"deepseek/deepseek-v4\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"deepseek/deepseek-v4","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
			case "/v1/responses":
				buf := make([]byte, 4096)
				n, _ := r.Body.Read(buf)
				if n > 0 && containsStreamTrue(buf[:n]) {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"gpt-6.1\",\"output\":[]}}\n\n"))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","status":"completed","model":"gpt-6.1","output":[]}`))
			default:
				http.NotFound(w, r)
			}
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		_ = srv.Close()
		_ = ln.Close()
	}()
	const testBaseURL = "http://inmemory.test"

	key := schemas.Key{Value: *schemas.NewSecretVar("cc-test-key")}
	chatReq := &schemas.BifrostChatRequest{
		Provider: "commandcode",
		Model:    "deepseek/deepseek-v4",
		Input: []schemas.ChatMessage{{
			Role:    schemas.ChatMessageRoleUser,
			Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("hi")},
		}},
	}
	respReq := &schemas.BifrostResponsesRequest{
		Provider: "commandcode",
		Model:    "gpt-6.1",
		Input: []schemas.ResponsesMessage{{
			Role:    schemas.Ptr(schemas.ResponsesInputMessageRoleUser),
			Content: &schemas.ResponsesMessageContent{ContentStr: schemas.Ptr("hi")},
		}},
	}
	noopPostHook := func(ctx *schemas.BifrostContext, result *schemas.BifrostResponse, err *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError) {
		return result, err
	}

	provider := newCommandCodeTestOpenAIProvider(ln, testBaseURL, "commandcode", map[string]schemas.SecretVar{
		"commandcode-session-id": *schemas.NewSecretVar("static-should-be-overridden"),
	})

	t.Run("ChatCompletion forwards resolved session ID and overrides static extra header", func(t *testing.T) {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx.Cancel()
		ctx.SetValue(schemas.BifrostContextKeySessionID, "conv-uuid-123")

		_, err := provider.ChatCompletion(ctx, key, chatReq)
		if err != nil {
			t.Fatalf("ChatCompletion failed: %v", err)
		}
		mu.Lock()
		got := lastHeaders.Get(providerUtils.CommandCodeSessionHeader)
		path := lastPath
		mu.Unlock()
		if path != "/v1/chat/completions" {
			t.Fatalf("path = %q, want /v1/chat/completions", path)
		}
		if got != "conv-uuid-123" {
			t.Fatalf("CommandCode-Session-Id = %q, want %q", got, "conv-uuid-123")
		}
	})

	t.Run("ChatCompletionStream synthesizes UUID when no session ID is supplied", func(t *testing.T) {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx.Cancel()

		ch, err := provider.ChatCompletionStream(ctx, noopPostHook, nil, key, chatReq)
		if err != nil {
			t.Fatalf("ChatCompletionStream failed: %v", err)
		}
		for range ch {
		}
		mu.Lock()
		got := lastHeaders.Get(providerUtils.CommandCodeSessionHeader)
		mu.Unlock()
		if !commandCodeTestUUIDRe.MatchString(got) {
			t.Fatalf("CommandCode-Session-Id = %q, want synthesized UUID", got)
		}
	})

	t.Run("Responses forwards resolved session ID", func(t *testing.T) {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx.Cancel()
		ctx.SetValue(schemas.BifrostContextKeySessionID, "resp-session-42")

		_, err := provider.Responses(ctx, key, respReq)
		if err != nil {
			t.Fatalf("Responses failed: %v", err)
		}
		mu.Lock()
		got := lastHeaders.Get(providerUtils.CommandCodeSessionHeader)
		mu.Unlock()
		if got != "resp-session-42" {
			t.Fatalf("CommandCode-Session-Id = %q, want %q", got, "resp-session-42")
		}
	})

	t.Run("ResponsesStream forwards resolved session ID", func(t *testing.T) {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx.Cancel()
		ctx.SetValue(schemas.BifrostContextKeySessionID, "resp-stream-99")

		ch, err := provider.ResponsesStream(ctx, noopPostHook, nil, key, respReq)
		if err != nil {
			t.Fatalf("ResponsesStream failed: %v", err)
		}
		for range ch {
		}
		mu.Lock()
		got := lastHeaders.Get(providerUtils.CommandCodeSessionHeader)
		mu.Unlock()
		if got != "resp-stream-99" {
			t.Fatalf("CommandCode-Session-Id = %q, want %q", got, "resp-stream-99")
		}
	})

	t.Run("ListModels does not inject CommandCode-Session-Id", func(t *testing.T) {
		plainCC := newCommandCodeTestOpenAIProvider(ln, testBaseURL, "commandcode", nil)
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx.Cancel()
		ctx.SetValue(schemas.BifrostContextKeySessionID, "conv-uuid-123")

		_, err := plainCC.ListModels(ctx, []schemas.Key{key}, &schemas.BifrostListModelsRequest{Provider: "commandcode"})
		if err != nil {
			t.Fatalf("ListModels failed: %v", err)
		}
		mu.Lock()
		got := lastHeaders.Get(providerUtils.CommandCodeSessionHeader)
		mu.Unlock()
		if got != "" {
			t.Fatalf("ListModels should not set CommandCode-Session-Id, got %q", got)
		}
	})

	t.Run("non-CommandCode OpenAI provider does not inject CommandCode-Session-Id", func(t *testing.T) {
		regular := newCommandCodeTestOpenAIProvider(ln, testBaseURL, "", nil)
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx.Cancel()
		ctx.SetValue(schemas.BifrostContextKeySessionID, "conv-uuid-123")

		regularReq := *chatReq
		regularReq.Provider = schemas.OpenAI
		_, err := regular.ChatCompletion(ctx, key, &regularReq)
		if err != nil {
			t.Fatalf("regular ChatCompletion failed: %v", err)
		}
		mu.Lock()
		got := lastHeaders.Get(providerUtils.CommandCodeSessionHeader)
		mu.Unlock()
		if got != "" {
			t.Fatalf("regular OpenAI provider must not send CommandCode-Session-Id, got %q", got)
		}
	})
}

func containsStreamTrue(b []byte) bool {
	s := string(b)
	for i := 0; i+13 <= len(s); i++ {
		if s[i:i+13] == `"stream":true` {
			return true
		}
	}
	return false
}

func BenchmarkOpenAIInferenceAuthHeaders_NonCommandCode(b *testing.B) {
	provider := NewOpenAIProvider(&schemas.ProviderConfig{}, passthroughTestLogger{})
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	defer ctx.Cancel()
	ctx.SetValue(schemas.BifrostContextKeySessionID, "0194f3a2-7c90-7b12-8a34-123456789abc")
	key := schemas.Key{Value: *schemas.NewSecretVar("sk-test")}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = provider.inferenceAuthHeaders(ctx, key)
	}
}

func BenchmarkOpenAIInferenceAuthHeaders_CommandCode(b *testing.B) {
	provider := NewOpenAIProvider(&schemas.ProviderConfig{
		CustomProviderConfig: &schemas.CustomProviderConfig{
			CustomProviderKey: "commandcode",
			BaseProviderType:  schemas.OpenAI,
		},
	}, passthroughTestLogger{})
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	defer ctx.Cancel()
	ctx.SetValue(schemas.BifrostContextKeySessionID, "0194f3a2-7c90-7b12-8a34-123456789abc")
	key := schemas.Key{Value: *schemas.NewSecretVar("cc-test")}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = provider.inferenceAuthHeaders(ctx, key)
	}
}
