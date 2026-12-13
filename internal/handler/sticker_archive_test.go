package handler

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
)

func TestSafeArchiveKey(t *testing.T) {
	got := safeArchiveKey("unique-id_abc123")
	if got != "unique-id_abc123" {
		t.Fatalf("safeArchiveKey() = %q, want %q", got, "unique-id_abc123")
	}
	if got := safeArchiveKey("unique/../id:abc"); got != "" {
		t.Fatalf("unsafe archive key = %q, want empty", got)
	}
}

func TestSafeStickerExtension(t *testing.T) {
	tests := []struct {
		name     string
		path     string
		animated bool
		video    bool
		wantExt  string
	}{
		{name: "static webp", path: "stickers/file.webp", wantExt: ".webp"},
		{name: "tgs", path: "stickers/file.tgs", animated: true, wantExt: ".tgs"},
		{name: "webm", path: "stickers/file.webm", video: true, wantExt: ".webm"},
		{name: "unknown animated", path: "stickers/file", animated: true, wantExt: ".tgs"},
		{name: "unknown video", path: "stickers/file", video: true, wantExt: ".webm"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := safeStickerExtension(tt.path, tt.animated, tt.video); got != tt.wantExt {
				t.Fatalf("safeStickerExtension() = %q, want %q", got, tt.wantExt)
			}
		})
	}
}

func TestStickerArchiveMetadataIncludesTelegramAndMessageIDs(t *testing.T) {
	ctx := &ext.Context{
		EffectiveChat: &gotgbot.Chat{Id: -100123, Type: "supergroup", Title: "Sticker chat"},
		EffectiveMessage: &gotgbot.Message{
			MessageId: 77,
			Date:      1700000000,
			From:      &gotgbot.User{Id: 456, Username: "sticker_user"},
		},
		EffectiveSender: &gotgbot.Sender{User: &gotgbot.User{Id: 456, Username: "sticker_user"}},
	}
	sticker := &gotgbot.Sticker{
		FileId:        "file-id",
		FileUniqueId:  "file-unique-id",
		Type:          "regular",
		Width:         512,
		Height:        512,
		Emoji:         "😄",
		SetName:       "test_pack",
		CustomEmojiId: "custom-id",
		IsAnimated:    true,
	}

	meta := buildStickerArchiveMetadata(sticker, ctx)
	data, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{
		"file_id":         "file-id",
		"file_unique_id":  "file-unique-id",
		"set_name":        "test_pack",
		"custom_emoji_id": "custom-id",
		"chat_id":         float64(-100123),
		"message_id":      float64(77),
		"sender_id":       float64(456),
		"sender_username": "sticker_user",
	} {
		if got[key] != want {
			t.Errorf("metadata[%q] = %#v, want %#v", key, got[key], want)
		}
	}
}

func TestWriteFileAtomically(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "sticker.webp")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomically(path, []byte("sticker-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "sticker-data" {
		t.Fatalf("saved file = %q, want %q", got, "sticker-data")
	}
}
