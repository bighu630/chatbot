package handler

import (
	"chatbot/internal/storage/model"
	"strings"
	"testing"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
)

func TestReplyChunkDelay(t *testing.T) {
	tests := []struct {
		text string
		want time.Duration
	}{
		{text: "", want: 1 * time.Second},
		{text: "  ", want: 1 * time.Second},
		{text: "你好", want: 2 * time.Second},
		{text: "一二三四五六七八九十", want: 2 * time.Second},
		{text: "一二三四五六七八九十一", want: 3 * time.Second},
		{text: "一二三四五六七八九十一二三四五六七八九十", want: 3 * time.Second},
		{text: "一二三四五六七八九十一二三四五六七八九十一", want: 4 * time.Second},
		{text: strings.Repeat("字", 41), want: 5 * time.Second},
	}
	for _, tt := range tests {
		if got := replyChunkDelay(tt.text); got != tt.want {
			t.Fatalf("replyChunkDelay(%q) = %v, want %v", tt.text, got, tt.want)
		}
	}
}

func TestIsChatMessageContext(t *testing.T) {
	if isChatMessageContext(nil) {
		t.Fatal("nil context must be skipped")
	}
	chatOnly := &ext.Context{EffectiveChat: &gotgbot.Chat{Type: "supergroup"}}
	if isChatMessageContext(chatOnly) {
		t.Fatal("updates without EffectiveMessage must be skipped")
	}
	msgOnly := &ext.Context{EffectiveMessage: &gotgbot.Message{}}
	if isChatMessageContext(msgOnly) {
		t.Fatal("updates without EffectiveChat must be skipped")
	}
	full := &ext.Context{EffectiveChat: &gotgbot.Chat{Type: "supergroup"}, EffectiveMessage: &gotgbot.Message{}}
	if !isChatMessageContext(full) {
		t.Fatal("message updates must be handled")
	}
}

func TestIsMessageFromBotHandlesNilFrom(t *testing.T) {
	bot := &gotgbot.Bot{User: gotgbot.User{Id: 1, Username: "test_bot"}}
	if isMessageFromBot(nil, bot) {
		t.Fatal("nil message must not be treated as bot")
	}
	if isMessageFromBot(&gotgbot.Message{}, bot) {
		t.Fatal("message with nil From must not be treated as bot")
	}
	if shouldSkipBotMessage(&ext.Context{EffectiveMessage: &gotgbot.Message{ReplyToMessage: &gotgbot.Message{}}}, bot) {
		t.Fatal("reply with nil From must not be treated as bot")
	}
}

func TestChooseEmotionReplyPosition(t *testing.T) {
	tests := []struct {
		name         string
		roll         float64
		messageCount int
		want         string
	}{
		{name: "first lower bound", roll: 0, messageCount: 1, want: emotionReplyPositionFirst},
		{name: "first below 50 percent", roll: 0.499, messageCount: 5, want: emotionReplyPositionFirst},
		{name: "middle with many messages", roll: 0.5, messageCount: 3, want: emotionReplyPositionMiddle},
		{name: "middle upper bound", roll: 0.599, messageCount: 4, want: emotionReplyPositionMiddle},
		{name: "middle falls back to last with two messages", roll: 0.55, messageCount: 2, want: emotionReplyPositionLast},
		{name: "middle falls back to last with one message", roll: 0.55, messageCount: 1, want: emotionReplyPositionLast},
		{name: "last at 60 percent", roll: 0.6, messageCount: 5, want: emotionReplyPositionLast},
		{name: "last near 100 percent", roll: 0.999, messageCount: 5, want: emotionReplyPositionLast},
	}
	for _, tt := range tests {
		if got := chooseEmotionReplyPosition(tt.roll, tt.messageCount); got != tt.want {
			t.Fatalf("%s: chooseEmotionReplyPosition(%v, %d) = %s, want %s", tt.name, tt.roll, tt.messageCount, got, tt.want)
		}
	}
}

func TestIsChatCommand(t *testing.T) {
	tests := []struct {
		text string
		want bool
	}{
		{text: "/chat hello", want: true},
		{text: "/chat@my_bot hello", want: true},
		{text: "/feedback hello", want: false},
		{text: "/help", want: false},
		{text: "hello", want: false},
	}

	for _, tt := range tests {
		if got := isChatCommand(tt.text); got != tt.want {
			t.Fatalf("isChatCommand(%q) = %v, want %v", tt.text, got, tt.want)
		}
	}
}

func TestIsSlashCommand(t *testing.T) {
	tests := []struct {
		text string
		want bool
	}{
		{text: "/feedback hello", want: true},
		{text: "/chat hi", want: true},
		{text: "hello", want: false},
		{text: "", want: false},
	}

	for _, tt := range tests {
		if got := isSlashCommand(tt.text); got != tt.want {
			t.Fatalf("isSlashCommand(%q) = %v, want %v", tt.text, got, tt.want)
		}
	}
}

func TestShouldSkipGroupSlashCommand(t *testing.T) {
	ctx := &ext.Context{
		EffectiveChat: &gotgbot.Chat{Type: "supergroup"},
		EffectiveMessage: &gotgbot.Message{
			Text: "/persona 新人设",
		},
	}
	if !shouldSkipGroupSlashCommand(ctx) {
		t.Fatal("expected group slash command to be skipped")
	}

	ctx.EffectiveMessage.Text = "普通消息"
	if shouldSkipGroupSlashCommand(ctx) {
		t.Fatal("expected non-command group message not to be skipped")
	}

	ctx.EffectiveMessage.Text = "/chat hello"
	if shouldSkipGroupSlashCommand(ctx) {
		t.Fatal("expected group /chat command not to be skipped")
	}

	ctx.EffectiveMessage.Text = "/chat@my_bot hello"
	if shouldSkipGroupSlashCommand(ctx) {
		t.Fatal("expected group /chat@bot command not to be skipped")
	}

	ctx.EffectiveChat.Type = "private"
	ctx.EffectiveMessage.Text = "/chat hello"
	if shouldSkipGroupSlashCommand(ctx) {
		t.Fatal("expected private slash command not to be skipped by group rule")
	}
}

func TestHasBotMention(t *testing.T) {
	bot := &gotgbot.Bot{User: gotgbot.User{Id: 100, Username: "my_bot"}}

	msg := &gotgbot.Message{
		Text: "hello @my_bot world",
		Entities: []gotgbot.MessageEntity{
			{Type: "mention", Offset: 6, Length: 7},
		},
	}
	if !hasBotMention(msg, bot) {
		t.Fatal("expected mention in middle of message to trigger")
	}

	msg = &gotgbot.Message{
		Text: "hello there",
		Entities: []gotgbot.MessageEntity{
			{Type: "text_mention", User: &gotgbot.User{Id: 100}},
		},
	}
	if !hasBotMention(msg, bot) {
		t.Fatal("expected text_mention to trigger")
	}

	msg = &gotgbot.Message{
		Text: "hello @other_bot world",
		Entities: []gotgbot.MessageEntity{
			{Type: "mention", Offset: 6, Length: 10},
		},
	}
	if hasBotMention(msg, bot) {
		t.Fatal("expected other bot mention not to trigger")
	}
}

type fakeChatRepo struct {
	count int64
	err   error
}

func (f fakeChatRepo) Add(chat *model.Chat) error {
	return nil
}

func (f fakeChatRepo) GetMsgByTime(from, to time.Time, user string) ([]*model.Chat, error) {
	return nil, nil
}

func (f fakeChatRepo) CountMsgByTime(from, to time.Time, user string, isUser bool) (int64, error) {
	return f.count, f.err
}

func (f fakeChatRepo) GetAllUser() []string {
	return nil
}

func (f fakeChatRepo) DeleteMsgBeforeTime(from time.Time) error {
	return nil
}

func TestAllowPrivateChat(t *testing.T) {
	handler := &geminiHandler{chatRepo: fakeChatRepo{count: privateChatDailyLimit - 1}}
	if !handler.allowPrivateChat("alice") {
		t.Fatal("expected private chat below limit to be allowed")
	}

	handler = &geminiHandler{chatRepo: fakeChatRepo{count: privateChatDailyLimit}}
	if handler.allowPrivateChat("alice") {
		t.Fatal("expected private chat at limit to be rejected")
	}
}

func TestLimitReplyLength(t *testing.T) {
	got := limitReplyLength("你好世界", 2)
	if got != "你好" {
		t.Fatalf("limitReplyLength truncated to %q, want %q", got, "你好")
	}

	unchanged := limitReplyLength("hello", 10)
	if unchanged != "hello" {
		t.Fatalf("limitReplyLength changed short input to %q", unchanged)
	}
}

func TestPrivateChatKey(t *testing.T) {
	ctx := &ext.Context{
		EffectiveChat: &gotgbot.Chat{
			Id:   12345,
			Type: "private",
		},
	}

	if got := privateChatKey(ctx); got != "private:12345" {
		t.Fatalf("privateChatKey() = %q, want %q", got, "private:12345")
	}
}

func TestImageForChatAnalysis(t *testing.T) {
	bot := &gotgbot.Bot{User: gotgbot.User{Id: 100, Username: "bot"}}

	currentPhoto := gotgbot.PhotoSize{FileId: "current"}
	ctx := &ext.Context{
		EffectiveMessage: &gotgbot.Message{
			Photo: []gotgbot.PhotoSize{currentPhoto},
			ReplyToMessage: &gotgbot.Message{
				From:  &gotgbot.User{Id: 100, Username: "bot"},
				Photo: []gotgbot.PhotoSize{{FileId: "reply"}},
			},
		},
	}
	got, ok := imageForChatAnalysis(ctx, bot)
	if !ok || got.FileId != "current" {
		t.Fatalf("current photo should be selected, got %q ok=%v", got.FileId, ok)
	}

	ctx = &ext.Context{
		EffectiveMessage: &gotgbot.Message{
			ReplyToMessage: &gotgbot.Message{
				From:  &gotgbot.User{Id: 200, Username: "alice"},
				Photo: []gotgbot.PhotoSize{{FileId: "reply-user"}},
			},
		},
	}
	got, ok = imageForChatAnalysis(ctx, bot)
	if !ok || got.FileId != "reply-user" {
		t.Fatalf("user reply photo should be selected, got %q ok=%v", got.FileId, ok)
	}

	ctx = &ext.Context{
		EffectiveMessage: &gotgbot.Message{
			ReplyToMessage: &gotgbot.Message{
				From:  &gotgbot.User{Id: 100, Username: "bot"},
				Photo: []gotgbot.PhotoSize{{FileId: "reply-bot"}},
			},
		},
	}
	if got, ok = imageForChatAnalysis(ctx, bot); ok {
		t.Fatalf("bot reply photo should be skipped, got %q", got.FileId)
	}
}

func TestShouldSkipBotMessage(t *testing.T) {
	bot := &gotgbot.Bot{User: gotgbot.User{Id: 100, Username: "bot"}}
	ctx := &ext.Context{
		EffectiveMessage: &gotgbot.Message{
			From: &gotgbot.User{Id: 100, Username: "bot"},
		},
	}

	if !shouldSkipBotMessage(ctx, bot) {
		t.Fatal("expected bot message to be skipped")
	}

	ctx.EffectiveMessage.From = &gotgbot.User{Id: 200, Username: "alice"}
	if shouldSkipBotMessage(ctx, bot) {
		t.Fatal("expected user message not to be skipped")
	}
}

func TestGroupPersonaForPromptUsesCustomPersona(t *testing.T) {
	custom := "这是数据库里的自定义人设"
	manager := NewGroupPersonaManager(&fakeGroupConfigRepo{
		records: map[int64]*model.GroupConfig{
			-1001: {ChatID: -1001, Persona: custom},
		},
	})
	handler := &geminiHandler{groupPersona: manager}

	if got := handler.groupPersonaForPrompt(-1001); got != custom {
		t.Fatalf("groupPersonaForPrompt() = %q, want custom persona", got)
	}
}
