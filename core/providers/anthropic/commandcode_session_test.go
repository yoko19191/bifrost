package anthropic

import (
	"context"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"

	providerUtils "github.com/maximhq/bifrost/core/providers/utils"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/valyala/fasthttp/fasthttputil"
)

var anthropicCCUUIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type ccTestLogger struct{}
type ccTestLogEvent struct{}

func (ccTestLogger) Debug(string, ...any)                                              {}
func (ccTestLogger) Info(string, ...any)                                               {}
func (ccTestLogger) Warn(string, ...any)                                               {}
func (ccTestLogger) Error(string, ...any)                                              {}
func (ccTestLogger) Fatal(string, ...any)                                              {}
func (ccTestLogger) SetLevel(schemas.LogLevel)                                         {}
func (ccTestLogger) SetOutputType(schemas.LoggerOutputType)                            {}
func (ccTestLogger) LogHTTPRequest(schemas.LogLevel, string) schemas.LogEventBuilder   { return ccTestLogEvent{} }
func (ccTestLogEvent) Str(string, string) schemas.LogEventBuilder                      { return ccTestLogEvent{} }
func (ccTestLogEvent) Int(string, int) schemas.LogEventBuilder                         { return ccTestLogEvent{} }
func (ccTestLogEvent) Int64(string, int64) schemas.LogEventBuilder                     { return ccTestLogEvent{} }
func (ccTestLogEvent) Bool(string, bool) schemas.LogEventBuilder                       { return ccTestLogEvent{} }
func (ccTestLogEvent) Any(string, any) schemas.LogEventBuilder                         { return ccTestLogEvent{} }
func (ccTestLogEvent) Send()                                                           {}

func newCommandCodeTestAnthropicProvider(ln *fasthttputil.InmemoryListener, baseURL string, customName string) *AnthropicProvider {
	cfg := &schemas.ProviderConfig{
		NetworkConfig: schemas.NetworkConfig{
			BaseURL:             baseURL,
			AllowPrivateNetwork: true,
		},
	}
	if customName != "" {
		cfg.CustomProviderConfig = &schemas.CustomProviderConfig{
			CustomProviderKey: customName,
			BaseProviderType:  schemas.Anthropic,
		}
	}
	p := NewAnthropicProvider(cfg, ccTestLogger{})
	dial := func(_ string) (net.Conn, error) { return ln.Dial() }
	p.client.Dial = dial
	p.streamingClient.Dial = dial
	return p
}

func TestAnthropicProvider_CommandCodeSessionHeader(t *testing.T) {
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

			buf := make([]byte, 4096)
			n, _ := r.Body.Read(buf)
			if strings.Contains(string(buf[:n]), `"stream":true`) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(
					"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-5-5\",\"content\":[],\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n" +
						"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n" +
						"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
				))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2}}`))
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		_ = srv.Close()
		_ = ln.Close()
	}()
	const testBaseURL = "http://inmemory.test"

	key := schemas.Key{Value: *schemas.NewSecretVar("cc-anth-key")}
	chatReq := &schemas.BifrostChatRequest{
		Provider: "commandcode-anthropic",
		Model:    "claude-sonnet-5-5",
		Input: []schemas.ChatMessage{{
			Role:    schemas.ChatMessageRoleUser,
			Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("hi")},
		}},
	}
	respReq := &schemas.BifrostResponsesRequest{
		Provider: "commandcode-anthropic",
		Model:    "claude-sonnet-5-5",
		Input: []schemas.ResponsesMessage{{
			Role:    schemas.Ptr(schemas.ResponsesInputMessageRoleUser),
			Content: &schemas.ResponsesMessageContent{ContentStr: schemas.Ptr("hi")},
		}},
	}
	noopPostHook := func(ctx *schemas.BifrostContext, result *schemas.BifrostResponse, err *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError) {
		return result, err
	}

	provider := newCommandCodeTestAnthropicProvider(ln, testBaseURL, "commandcode-anthropic")

	t.Run("ChatCompletion sends CommandCode-Session-Id from Bifrost session", func(t *testing.T) {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx.Cancel()
		ctx.SetValue(schemas.BifrostContextKeySessionID, "anth-session-1")

		_, err := provider.ChatCompletion(ctx, key, chatReq)
		if err != nil {
			t.Fatalf("ChatCompletion failed: %v", err)
		}
		mu.Lock()
		got := lastHeaders.Get(providerUtils.CommandCodeSessionHeader)
		path := lastPath
		mu.Unlock()
		if path != "/v1/messages" {
			t.Fatalf("path = %q, want /v1/messages", path)
		}
		if got != "anth-session-1" {
			t.Fatalf("CommandCode-Session-Id = %q, want %q", got, "anth-session-1")
		}
	})

	t.Run("ChatCompletionStream synthesizes UUID when session is absent", func(t *testing.T) {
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
		if !anthropicCCUUIDRe.MatchString(got) {
			t.Fatalf("CommandCode-Session-Id = %q, want synthesized UUID", got)
		}
	})

	t.Run("Responses sends CommandCode-Session-Id", func(t *testing.T) {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx.Cancel()
		ctx.SetValue(schemas.BifrostContextKeySessionID, "anth-resp-2")

		_, err := provider.Responses(ctx, key, respReq)
		if err != nil {
			t.Fatalf("Responses failed: %v", err)
		}
		mu.Lock()
		got := lastHeaders.Get(providerUtils.CommandCodeSessionHeader)
		mu.Unlock()
		if got != "anth-resp-2" {
			t.Fatalf("CommandCode-Session-Id = %q, want %q", got, "anth-resp-2")
		}
	})

	t.Run("ResponsesStream sends CommandCode-Session-Id", func(t *testing.T) {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx.Cancel()
		ctx.SetValue(schemas.BifrostContextKeySessionID, "anth-resp-stream-3")

		ch, err := provider.ResponsesStream(ctx, noopPostHook, nil, key, respReq)
		if err != nil {
			t.Fatalf("ResponsesStream failed: %v", err)
		}
		for range ch {
		}
		mu.Lock()
		got := lastHeaders.Get(providerUtils.CommandCodeSessionHeader)
		mu.Unlock()
		if got != "anth-resp-stream-3" {
			t.Fatalf("CommandCode-Session-Id = %q, want %q", got, "anth-resp-stream-3")
		}
	})

	t.Run("regular Anthropic provider does not inject CommandCode-Session-Id", func(t *testing.T) {
		regular := newCommandCodeTestAnthropicProvider(ln, testBaseURL, "")
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx.Cancel()
		ctx.SetValue(schemas.BifrostContextKeySessionID, "anth-session-1")

		regularReq := *chatReq
		regularReq.Provider = schemas.Anthropic
		_, err := regular.ChatCompletion(ctx, key, &regularReq)
		if err != nil {
			t.Fatalf("regular ChatCompletion failed: %v", err)
		}
		mu.Lock()
		got := lastHeaders.Get(providerUtils.CommandCodeSessionHeader)
		mu.Unlock()
		if got != "" {
			t.Fatalf("regular Anthropic provider must not send CommandCode-Session-Id, got %q", got)
		}
	})
}

func BenchmarkAnthropicSetCommandCodeSessionHeader_NonCommandCode(b *testing.B) {
	provider := NewAnthropicProvider(&schemas.ProviderConfig{}, ccTestLogger{})
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	defer ctx.Cancel()
	ctx.SetValue(schemas.BifrostContextKeySessionID, "0194f3a2-7c90-7b12-8a34-123456789abc")
	headers := map[string]string{"anthropic-version": "2023-06-01"}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		provider.setCommandCodeSessionHeader(ctx, headers)
	}
}

func BenchmarkAnthropicSetCommandCodeSessionHeader_CommandCode(b *testing.B) {
	provider := NewAnthropicProvider(&schemas.ProviderConfig{
		CustomProviderConfig: &schemas.CustomProviderConfig{
			CustomProviderKey: "commandcode-anthropic",
			BaseProviderType:  schemas.Anthropic,
		},
	}, ccTestLogger{})
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	defer ctx.Cancel()
	ctx.SetValue(schemas.BifrostContextKeySessionID, "0194f3a2-7c90-7b12-8a34-123456789abc")
	headers := map[string]string{"anthropic-version": "2023-06-01"}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		provider.setCommandCodeSessionHeader(ctx, headers)
	}
}
