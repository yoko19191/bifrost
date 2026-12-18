package utils

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"
)

const (
	// CommandCodeSessionHeader is the canonical header the Command Code Provider
	// API requires on /v1/chat/completions, /v1/responses, and /v1/messages.
	CommandCodeSessionHeader = "CommandCode-Session-Id"

	commandCodeSessionHeaderLower = "commandcode-session-id"
	agentSessionHeaderLower       = "agent-session-id"

	// MaxCommandCodeSessionIDLength is the maximum length accepted by Command Code
	// for CommandCode-Session-Id (printable ASCII, up to 256 characters).
	MaxCommandCodeSessionIDLength = 256
)

// IsCommandCodeProvider reports whether a provider instance targets the Command
// Code Provider API, either by provider key (e.g. "commandcode",
// "commandcode-anthropic", "commandcode_anthropic") or by base URL host
// ("api.commandcode.ai" / "*.commandcode.ai").
//
// Intended to be evaluated once at provider construction time so non-Command Code
// providers pay only a single boolean check on the request path.
func IsCommandCodeProvider(providerName schemas.ModelProvider, baseURL string) bool {
	name := strings.ToLower(strings.TrimSpace(string(providerName)))
	if name == "commandcode" || strings.HasPrefix(name, "commandcode-") || strings.HasPrefix(name, "commandcode_") {
		return true
	}
	rawURL := strings.TrimSpace(baseURL)
	if rawURL == "" {
		return false
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "commandcode.ai" || strings.HasSuffix(host, ".commandcode.ai")
}

// IsSafeCommandCodeSessionValue reports whether value satisfies Command Code's
// header requirement: non-empty printable ASCII (0x20..0x7E) within 256 chars.
// Rejecting control bytes and non-ASCII prevents both header injection and
// upstream 400 validation errors.
func IsSafeCommandCodeSessionValue(value string) bool {
	if value == "" || len(value) > MaxCommandCodeSessionIDLength {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] > 0x7e {
			return false
		}
	}
	return true
}

// ResolveCommandCodeSession resolves the CommandCode-Session-Id value for a
// request, namespaced per virtual key ID and guaranteed to be printable ASCII
// of at most 256 characters. The result is computed once per request and cached
// on ctx (BifrostContextKeyCommandCodeSession) so retries and fallbacks see one
// stable upstream session identity.
//
// Resolution order:
//
//  1. Caller-sent CommandCode-Session-Id header (trimmed, printable ASCII, <=256).
//  2. BifrostContextKeySessionID (already resolved from x-bf-session-id or
//     HarnessSessionHeaders such as x-session-id, x-claude-code-session-id,
//     session-id, etc.).
//  3. Caller-sent agent-session-id header (Goose convention accepted by Command Code).
//  4. Fresh per-request UUIDv4 so stateless/one-off requests remain compliant.
func ResolveCommandCodeSession(ctx *schemas.BifrostContext) string {
	if ctx == nil {
		return ""
	}
	return ctx.GetOrStoreCommandCodeSession(func() string {
		return resolveCommandCodeSessionValue(ctx)
	})
}

func resolveCommandCodeSessionValue(ctx *schemas.BifrostContext) string {
	headers, _ := ctx.Value(schemas.BifrostContextKeyRequestHeaders).(map[string]string)

	// 1. Explicit CommandCode-Session-Id header wins.
	if headers != nil {
		if v := strings.TrimSpace(headers[commandCodeSessionHeaderLower]); IsSafeCommandCodeSessionValue(v) {
			return namespaceCommandCodeSession(ctx, v)
		}
	}

	// 2. Shared Bifrost session identity (x-bf-session-id > HarnessSessionHeaders).
	if raw, ok := ctx.Value(schemas.BifrostContextKeySessionID).(string); ok {
		if v := strings.TrimSpace(raw); IsSafeCommandCodeSessionValue(v) {
			return namespaceCommandCodeSession(ctx, v)
		}
	}

	// 3. Goose agent-session-id header (accepted by Command Code, not in HarnessSessionHeaders).
	if headers != nil {
		if v := strings.TrimSpace(headers[agentSessionHeaderLower]); IsSafeCommandCodeSessionValue(v) {
			return namespaceCommandCodeSession(ctx, v)
		}
	}

	// 4. Synthesize a per-request UUID so one-off/stateless calls stay compliant.
	return namespaceCommandCodeSession(ctx, uuid.New().String())
}

// namespaceCommandCodeSession qualifies a resolved session value with the
// request's virtual key ID (never the secret key value) so sessions from
// different virtual keys cannot collide upstream. If escaping + prefixing would
// exceed Command Code's 256-char limit, it returns a deterministic 71-char
// "sha256:<hex>" digest of the namespaced string.
func namespaceCommandCodeSession(ctx *schemas.BifrostContext, value string) string {
	grant := ctx.Grant()
	if grant == nil {
		return value
	}
	identity := grant.Identity()
	if identity == nil {
		return value
	}
	virtualKey := identity.VirtualKey()
	if virtualKey == nil {
		return value
	}
	virtualKeyID := strings.TrimSpace(virtualKey.ID)
	if !IsSafeCommandCodeSessionValue(virtualKeyID) {
		return value
	}
	namespaced := escapeCommandCodeSessionComponent(virtualKeyID) + ":" + escapeCommandCodeSessionComponent(value)
	if len(namespaced) <= MaxCommandCodeSessionIDLength {
		return namespaced
	}
	sum := sha256.Sum256([]byte(namespaced))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func escapeCommandCodeSessionComponent(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, ":", "\\:")
	return s
}
