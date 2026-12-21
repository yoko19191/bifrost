package logging

import (
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestExtractInputHistoryDecisionInput pins how a decision input is logged:
// text and structured input as one user message, as a state always was, a null
// input as "null", and messages like a chat request, with their text and image
// parts and an unmodelled part kept as its type name. The payloads are
// synthetic.
func TestExtractInputHistoryDecisionInput(t *testing.T) {
	p := &LoggerPlugin{}
	history := func(input schemas.DecisionInput) []schemas.ChatMessage {
		t.Helper()
		messages, _ := p.extractInputHistory(&schemas.BifrostRequest{DecisionRequest: &schemas.BifrostDecisionRequest{Input: input}})
		return messages
	}

	text := history(schemas.DecisionInput{Text: schemas.Ptr("I was charged twice.")})
	require.Len(t, text, 1)
	assert.Equal(t, schemas.ChatMessageRoleUser, text[0].Role)
	assert.Equal(t, "I was charged twice.", *text[0].Content.ContentStr)

	structured := history(schemas.DecisionInput{Structured: map[string]any{"ticket": "refund"}})
	require.Len(t, structured, 1)
	assert.JSONEq(t, `{"ticket":"refund"}`, *structured[0].Content.ContentStr)

	null := history(schemas.DecisionInput{})
	require.Len(t, null, 1)
	assert.Equal(t, "null", *null[0].Content.ContentStr)

	var unknownPart schemas.DecisionInputPart
	require.NoError(t, schemas.Unmarshal([]byte(`{"type":"input_audio","audio":{"data":"AAAA"}}`), &unknownPart))
	messages := history(schemas.DecisionInput{Messages: []schemas.DecisionInputMessage{
		{Role: "user", Content: schemas.DecisionInputContent{Text: schemas.Ptr("first")}},
		{Content: schemas.DecisionInputContent{Parts: []schemas.DecisionInputPart{
			{Type: schemas.DecisionInputPartTypeText, Text: schemas.NewDecisionText("look")},
			{Type: schemas.DecisionInputPartTypeImage, ImageURL: schemas.Ptr("data:image/png;base64,AAAA")},
			unknownPart,
			{Type: schemas.DecisionInputPartTypeText, Text: &schemas.DecisionText{Structured: map[string]any{"camera": "r-cam"}}},
			{Type: schemas.DecisionInputPartTypeImage, ID: schemas.Ptr("r-cam"), Data: schemas.DecisionData{File: []byte("\x89PNG\r\n\x1a\nCAM")}},
		}}},
	}})
	require.Len(t, messages, 2)
	assert.Equal(t, "first", *messages[0].Content.ContentStr)
	assert.Equal(t, schemas.ChatMessageRoleUser, messages[1].Role, "a message without a role is logged as the user's")
	blocks := messages[1].Content.ContentBlocks
	require.Len(t, blocks, 5)
	assert.Equal(t, "look", *blocks[0].Text)
	assert.Equal(t, "data:image/png;base64,AAAA", blocks[1].ImageURLStruct.URL)
	assert.Equal(t, "[input_audio]", *blocks[2].Text)
	assert.Equal(t, `{"camera":"r-cam"}`, *blocks[3].Text, "a structured text part is logged as JSON")
	assert.Equal(t, "data:image/png;base64,iVBORw0KGgpDQU0=", blocks[4].ImageURLStruct.URL, "an image sent by reference is logged as an image")
}

func TestRedactChatMediaData(t *testing.T) {
	t.Run("no large media returns original slice unchanged", func(t *testing.T) {
		msgs := []schemas.ChatMessage{
			{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("hello")}},
			{
				Role: schemas.ChatMessageRoleUser,
				Content: &schemas.ChatMessageContent{
					ContentBlocks: []schemas.ChatContentBlock{
						{Type: schemas.ChatContentBlockTypeImage, ImageURLStruct: &schemas.ChatInputImage{URL: "https://example.com/big.png"}},
						{Type: schemas.ChatContentBlockTypeImage, ImageURLStruct: &schemas.ChatInputImage{URL: "data:image/png;base64,AAAA"}},
					},
				},
			},
		}
		got := redactChatMediaData(msgs)
		require.Equal(t, &msgs[0], &got[0], "common path must return original backing slice with zero copies")
	})

	t.Run("redacts large inline data URLs without mutating original request", func(t *testing.T) {
		largeBase64 := "data:image/png;base64," + strings.Repeat("A", maxLoggedInlineMediaBytes+100)
		msgs := []schemas.ChatMessage{
			{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("keep text")}},
			{
				Role: schemas.ChatMessageRoleTool,
				Content: &schemas.ChatMessageContent{
					ContentBlocks: []schemas.ChatContentBlock{
						{Type: schemas.ChatContentBlockTypeText, Text: schemas.Ptr("caption")},
						{Type: schemas.ChatContentBlockTypeImage, ImageURLStruct: &schemas.ChatInputImage{URL: largeBase64}},
					},
				},
			},
		}
		got := redactChatMediaData(msgs)
		require.Len(t, got, 2)
		assert.Equal(t, "keep text", *got[0].Content.ContentStr)
		assert.Equal(t, "caption", *got[1].Content.ContentBlocks[0].Text)
		assert.Contains(t, got[1].Content.ContentBlocks[1].ImageURLStruct.URL, "data:image/png;base64,<omitted ")
		// Original request slice remains intact for upstream provider transmission.
		assert.Equal(t, largeBase64, msgs[1].Content.ContentBlocks[1].ImageURLStruct.URL)
	})
}

func TestRedactResponsesMediaData(t *testing.T) {
	largeBase64 := "data:image/jpeg;base64," + strings.Repeat("B", maxLoggedInlineMediaBytes+50)
	msgs := []schemas.ResponsesMessage{
		{
			Content: &schemas.ResponsesMessageContent{
				ContentBlocks: []schemas.ResponsesMessageContentBlock{
					{
						Type: schemas.ResponsesInputMessageContentBlockTypeImage,
						ResponsesInputMessageContentBlockImage: &schemas.ResponsesInputMessageContentBlockImage{
							ImageURL: &largeBase64,
						},
					},
				},
			},
		},
	}
	got := redactResponsesMediaData(msgs)
	require.Len(t, got, 1)
	assert.Contains(t, *got[0].Content.ContentBlocks[0].ResponsesInputMessageContentBlockImage.ImageURL, "data:image/jpeg;base64,<omitted ")
	assert.Equal(t, largeBase64, *msgs[0].Content.ContentBlocks[0].ResponsesInputMessageContentBlockImage.ImageURL)
}

func BenchmarkRedactChatMediaData_TextOnly(b *testing.B) {
	msgs := make([]schemas.ChatMessage, 40)
	for i := range msgs {
		text := "plain conversation turn content"
		msgs[i] = schemas.ChatMessage{
			Role:    schemas.ChatMessageRoleUser,
			Content: &schemas.ChatMessageContent{ContentStr: &text},
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = redactChatMediaData(msgs)
	}
}

func BenchmarkRedactChatMediaData_LargeImages(b *testing.B) {
	largeBase64 := "data:image/png;base64," + strings.Repeat("A", 512*1024)
	msgs := []schemas.ChatMessage{
		{
			Role: schemas.ChatMessageRoleTool,
			Content: &schemas.ChatMessageContent{
				ContentBlocks: []schemas.ChatContentBlock{
					{Type: schemas.ChatContentBlockTypeImage, ImageURLStruct: &schemas.ChatInputImage{URL: largeBase64}},
				},
			},
		},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = redactChatMediaData(msgs)
	}
}
