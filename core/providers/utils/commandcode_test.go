package utils

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
)

var commandCodeUUIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type ccStubIdentity struct {
	virtualKeyID string
}

func (i *ccStubIdentity) Credential() schemas.Credential { return schemas.Credential{} }
func (i *ccStubIdentity) Presented() bool                { return i.virtualKeyID != "" }
func (i *ccStubIdentity) User() *schemas.UserRef         { return nil }
func (i *ccStubIdentity) VirtualKey() *schemas.EntityRef {
	if i.virtualKeyID == "" {
		return nil
	}
	return &schemas.EntityRef{ID: i.virtualKeyID}
}
func (i *ccStubIdentity) Teams() []schemas.EntityRef         { return nil }
func (i *ccStubIdentity) Customers() []schemas.EntityRef     { return nil }
func (i *ccStubIdentity) BusinessUnits() []schemas.EntityRef { return nil }
func (i *ccStubIdentity) Project() *schemas.EntityRef        { return nil }

type ccStubGrant struct {
	identity schemas.Identity
}

func (g *ccStubGrant) Identity() schemas.Identity          { return g.identity }
func (g *ccStubGrant) Access() schemas.Access              { return nil }
func (g *ccStubGrant) Limits() schemas.Limits              { return nil }
func (g *ccStubGrant) SetIdentity(i schemas.Identity) bool { g.identity = i; return i != nil }
func (g *ccStubGrant) SetAccess(schemas.Access) bool       { return false }
func (g *ccStubGrant) SetLimits(schemas.Limits) bool       { return false }

func setCommandCodeTestVK(ctx *schemas.BifrostContext, vkID string) {
	ctx.SetGrant(&ccStubGrant{identity: &ccStubIdentity{virtualKeyID: vkID}})
}

func TestIsCommandCodeProvider(t *testing.T) {
	tests := []struct {
		name     string
		provider schemas.ModelProvider
		baseURL  string
		want     bool
	}{
		{name: "exact provider name", provider: "commandcode", baseURL: "https://proxy.internal/v1", want: true},
		{name: "mixed case provider name", provider: "CommandCode", baseURL: "", want: true},
		{name: "hyphenated custom provider", provider: "commandcode-anthropic", baseURL: "https://proxy.internal", want: true},
		{name: "underscored custom provider", provider: "commandcode_anthropic", baseURL: "", want: true},
		{name: "api.commandcode.ai base URL", provider: "custom-llm", baseURL: "https://api.commandcode.ai/provider/v1", want: true},
		{name: "api.commandcode.ai with port", provider: "custom-llm", baseURL: "https://API.COMMANDCODE.AI:443/provider", want: true},
		{name: "root commandcode.ai host", provider: "custom-llm", baseURL: "https://commandcode.ai/provider/v1", want: true},
		{name: "regular openai", provider: schemas.OpenAI, baseURL: "https://api.openai.com", want: false},
		{name: "regular anthropic", provider: schemas.Anthropic, baseURL: "https://api.anthropic.com", want: false},
		{name: "lookalike domain rejected", provider: "other", baseURL: "https://notcommandcode.ai/v1", want: false},
		{name: "substring in path rejected", provider: "other", baseURL: "https://example.com/commandcode.ai/v1", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsCommandCodeProvider(tc.provider, tc.baseURL); got != tc.want {
				t.Errorf("IsCommandCodeProvider(%q, %q) = %v, want %v", tc.provider, tc.baseURL, got, tc.want)
			}
		})
	}
}

func TestIsSafeCommandCodeSessionValue(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  bool
	}{
		{name: "uuid", value: "0194f3a2-7c90-7b12-8a34-123456789abc", want: true},
		{name: "printable ascii with punctuation", value: "vk-1:thread_42/turn.1", want: true},
		{name: "at 256 limit", value: strings.Repeat("a", MaxCommandCodeSessionIDLength), want: true},
		{name: "empty rejected", value: "", want: false},
		{name: "over 256 limit rejected", value: strings.Repeat("a", MaxCommandCodeSessionIDLength+1), want: false},
		{name: "non-ascii unicode rejected", value: "sess-中文", want: false},
		{name: "carriage return rejected", value: "abc\r\nX-Injected: 1", want: false},
		{name: "newline rejected", value: "abc\ndef", want: false},
		{name: "tab rejected", value: "abc\tdef", want: false},
		{name: "DEL rejected", value: "abc\x7fdef", want: false},
		{name: "NUL rejected", value: "abc\x00def", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsSafeCommandCodeSessionValue(tc.value); got != tc.want {
				t.Errorf("IsSafeCommandCodeSessionValue(%q) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}

func TestResolveCommandCodeSession(t *testing.T) {
	t.Run("nil context returns empty", func(t *testing.T) {
		if got := ResolveCommandCodeSession(nil); got != "" {
			t.Fatalf("ResolveCommandCodeSession(nil) = %q, want empty", got)
		}
	})

	t.Run("explicit CommandCode-Session-Id header wins and is namespaced by virtual key ID", func(t *testing.T) {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx.Cancel()
		ctx.SetValue(schemas.BifrostContextKeyRequestHeaders, map[string]string{
			"commandcode-session-id": "  explicit-sess-1  ",
			"agent-session-id":       "goose-sess-1",
		})
		ctx.SetValue(schemas.BifrostContextKeySessionID, "bf-sess-1")
		setCommandCodeTestVK(ctx, "vk-prod")

		if got := ResolveCommandCodeSession(ctx); got != "vk-prod:explicit-sess-1" {
			t.Fatalf("ResolveCommandCodeSession() = %q, want %q", got, "vk-prod:explicit-sess-1")
		}
	})

	t.Run("falls back to BifrostContextKeySessionID when explicit header is invalid", func(t *testing.T) {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx.Cancel()
		ctx.SetValue(schemas.BifrostContextKeyRequestHeaders, map[string]string{
			"commandcode-session-id": "bad\r\ninjection",
		})
		ctx.SetValue(schemas.BifrostContextKeySessionID, "thread-uuid-123")

		if got := ResolveCommandCodeSession(ctx); got != "thread-uuid-123" {
			t.Fatalf("ResolveCommandCodeSession() = %q, want %q", got, "thread-uuid-123")
		}
	})

	t.Run("falls back to agent-session-id when CommandCode and Bifrost session are absent", func(t *testing.T) {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx.Cancel()
		ctx.SetValue(schemas.BifrostContextKeyRequestHeaders, map[string]string{
			"agent-session-id": "goose-session-42",
		})

		if got := ResolveCommandCodeSession(ctx); got != "goose-session-42" {
			t.Fatalf("ResolveCommandCodeSession() = %q, want %q", got, "goose-session-42")
		}
	})

	t.Run("synthesizes UUID when no signal present and caches across retries", func(t *testing.T) {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx.Cancel()

		first := ResolveCommandCodeSession(ctx)
		if !commandCodeUUIDRe.MatchString(first) {
			t.Fatalf("first synthesized session %q does not match UUID format", first)
		}
		second := ResolveCommandCodeSession(ctx)
		if second != first {
			t.Fatalf("second call = %q, want cached %q", second, first)
		}
	})

	t.Run("non-ASCII BifrostContextKeySessionID falls back to UUID", func(t *testing.T) {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx.Cancel()
		ctx.SetValue(schemas.BifrostContextKeySessionID, "会话-123")

		got := ResolveCommandCodeSession(ctx)
		if !commandCodeUUIDRe.MatchString(got) {
			t.Fatalf("non-ASCII session should fall back to UUID, got %q", got)
		}
	})

	t.Run("namespaced value exceeding 256 bytes deterministically hashes within limit", func(t *testing.T) {
		longSession := strings.Repeat("x", 250)
		ctx1 := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx1.Cancel()
		ctx1.SetValue(schemas.BifrostContextKeySessionID, longSession)
		setCommandCodeTestVK(ctx1, "vk-long-identifier")

		ctx2 := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctx2.Cancel()
		ctx2.SetValue(schemas.BifrostContextKeySessionID, longSession)
		setCommandCodeTestVK(ctx2, "vk-long-identifier")

		got1 := ResolveCommandCodeSession(ctx1)
		got2 := ResolveCommandCodeSession(ctx2)
		if got1 != got2 {
			t.Fatalf("hashed namespaced session not deterministic: %q vs %q", got1, got2)
		}
		if !strings.HasPrefix(got1, "sha256:") || len(got1) != 7+64 {
			t.Fatalf("expected sha256:<64 hex>, got %q (len=%d)", got1, len(got1))
		}
		if !IsSafeCommandCodeSessionValue(got1) {
			t.Fatalf("hashed value %q is not a valid CommandCode session value", got1)
		}
	})

	t.Run("namespacing escaping prevents colon collisions across virtual keys", func(t *testing.T) {
		ctxA := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctxA.Cancel()
		ctxA.SetValue(schemas.BifrostContextKeySessionID, "b:c")
		setCommandCodeTestVK(ctxA, "a")

		ctxB := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		defer ctxB.Cancel()
		ctxB.SetValue(schemas.BifrostContextKeySessionID, "c")
		setCommandCodeTestVK(ctxB, "a:b")

		gotA := ResolveCommandCodeSession(ctxA)
		gotB := ResolveCommandCodeSession(ctxB)
		if gotA == gotB {
			t.Fatalf("collision between (vk=a, sess=b:c) and (vk=a:b, sess=c): both %q", gotA)
		}
	})
}

func BenchmarkIsCommandCodeProvider(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = IsCommandCodeProvider(schemas.OpenAI, "https://api.openai.com")
	}
}

func BenchmarkResolveCommandCodeSession_Cached(b *testing.B) {
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	defer ctx.Cancel()
	ctx.SetValue(schemas.BifrostContextKeySessionID, "0194f3a2-7c90-7b12-8a34-123456789abc")
	_ = ResolveCommandCodeSession(ctx)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = ResolveCommandCodeSession(ctx)
	}
}

func BenchmarkResolveCommandCodeSession_Cold(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		ctx.SetValue(schemas.BifrostContextKeySessionID, "0194f3a2-7c90-7b12-8a34-123456789abc")
		_ = ResolveCommandCodeSession(ctx)
		ctx.Cancel()
	}
}
