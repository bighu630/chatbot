package handler

import (
	"chatbot/pkg/config"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/rs/zerolog/log"
)

const (
	defaultStickerArchiveDirectory = "./data/stickers"
	stickerArchiveMetadataFile     = "metadata.json"
	stickerArchiveDownloadLimit    = 20 * 1024 * 1024
)

var _ ext.Handler = (*stickerArchiveHandler)(nil)

type stickerArchiveHandler struct {
	directory string
	client    *http.Client
	mu        sync.Mutex
}

type stickerArchiveMetadata struct {
	FileID           string    `json:"file_id"`
	FileUniqueID     string    `json:"file_unique_id"`
	FileName         string    `json:"file_name"`
	TelegramFilePath string    `json:"telegram_file_path,omitempty"`
	Type             string    `json:"type,omitempty"`
	Width            int64     `json:"width"`
	Height           int64     `json:"height"`
	IsAnimated       bool      `json:"is_animated"`
	IsVideo          bool      `json:"is_video"`
	FileSize         int64     `json:"file_size,omitempty"`
	Emoji            string    `json:"emoji,omitempty"`
	SetName          string    `json:"set_name,omitempty"`
	CustomEmojiID    string    `json:"custom_emoji_id,omitempty"`
	NeedsRepainting  bool      `json:"needs_repainting,omitempty"`
	ChatID           int64     `json:"chat_id"`
	ChatType         string    `json:"chat_type"`
	ChatTitle        string    `json:"chat_title,omitempty"`
	MessageID        int64     `json:"message_id"`
	MessageDate      int64     `json:"message_date"`
	SenderID         int64     `json:"sender_id,omitempty"`
	SenderUsername   string    `json:"sender_username,omitempty"`
	SavedAt          time.Time `json:"saved_at"`
}

func NewStickerArchiveHandler(cfg config.StickerArchiveConfig) (ext.Handler, error) {
	directory := strings.TrimSpace(cfg.Directory)
	if directory == "" {
		directory = defaultStickerArchiveDirectory
	}
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return nil, fmt.Errorf("create sticker archive directory: %w", err)
	}
	return &stickerArchiveHandler{
		directory: directory,
		client:    &http.Client{Timeout: 45 * time.Second},
	}, nil
}

func (h *stickerArchiveHandler) Name() string {
	return "sticker-archive"
}

func (h *stickerArchiveHandler) CheckUpdate(_ *gotgbot.Bot, ctx *ext.Context) bool {
	return h != nil && ctx != nil && ctx.EffectiveChat != nil && ctx.EffectiveMessage != nil && ctx.EffectiveMessage.Sticker != nil
}

func (h *stickerArchiveHandler) HandleUpdate(b *gotgbot.Bot, ctx *ext.Context) error {
	if b == nil || ctx == nil || ctx.EffectiveChat == nil || ctx.EffectiveMessage == nil || ctx.EffectiveMessage.Sticker == nil {
		return nil
	}
	sticker := ctx.EffectiveMessage.Sticker
	if sticker.FileUniqueId == "" || sticker.FileId == "" {
		return errors.New("sticker is missing file_id or file_unique_id")
	}

	// Telegram documents file_unique_id as stable across time and bots. It is
	// therefore the archive key; file_id is kept in metadata for downloads/use.
	key := safeArchiveKey(sticker.FileUniqueId)
	if key == "" {
		return errors.New("sticker file_unique_id has no safe filename characters")
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	stickerDir := filepath.Join(h.directory, key)
	metaPath := filepath.Join(stickerDir, stickerArchiveMetadataFile)
	if _, err := os.Stat(metaPath); err == nil {
		log.Debug().Str("file_unique_id", sticker.FileUniqueId).Msg("sticker already archived")
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("check sticker archive metadata: %w", err)
	}

	tgFile, err := b.GetFile(sticker.FileId, nil)
	if err != nil {
		return fmt.Errorf("get telegram sticker file: %w", err)
	}
	if tgFile.FilePath == "" {
		return errors.New("telegram returned an empty sticker file path")
	}

	data, err := h.download(b.Token, tgFile.FilePath)
	if err != nil {
		return fmt.Errorf("download telegram sticker: %w", err)
	}
	if len(data) == 0 {
		return errors.New("telegram sticker file is empty")
	}

	if err := os.MkdirAll(stickerDir, 0o755); err != nil {
		return fmt.Errorf("create sticker entry directory: %w", err)
	}
	if _, err := os.Stat(metaPath); err == nil {
		log.Debug().Str("file_unique_id", sticker.FileUniqueId).Msg("sticker was archived concurrently")
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("recheck sticker archive metadata: %w", err)
	}
	fileName := "sticker" + safeStickerExtension(tgFile.FilePath, sticker.IsAnimated, sticker.IsVideo)
	filePath := filepath.Join(stickerDir, fileName)
	if err := writeFileAtomically(filePath, data, 0o644); err != nil {
		return fmt.Errorf("save sticker data: %w", err)
	}

	meta := buildStickerArchiveMetadata(sticker, ctx)
	meta.FileName = fileName
	meta.TelegramFilePath = tgFile.FilePath
	meta.FileSize = int64(len(data))
	meta.SavedAt = time.Now().UTC()
	metaData, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		_ = os.Remove(filePath)
		return fmt.Errorf("encode sticker metadata: %w", err)
	}
	if err := writeFileAtomically(metaPath, metaData, 0o644); err != nil {
		_ = os.Remove(filePath)
		return fmt.Errorf("save sticker metadata: %w", err)
	}

	log.Info().
		Str("file_unique_id", sticker.FileUniqueId).
		Str("file_id", sticker.FileId).
		Str("file", filePath).
		Int("bytes", len(data)).
		Msg("sticker archived locally")
	return nil
}

func (h *stickerArchiveHandler) download(botToken string, telegramPath string) ([]byte, error) {
	url := fmt.Sprintf(telegramFileDownloadURLFormat, botToken, telegramPath)
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("telegram file download failed: %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, stickerArchiveDownloadLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > stickerArchiveDownloadLimit {
		return nil, fmt.Errorf("sticker exceeds %d-byte archive limit", stickerArchiveDownloadLimit)
	}
	return data, nil
}

func buildStickerArchiveMetadata(sticker *gotgbot.Sticker, ctx *ext.Context) stickerArchiveMetadata {
	meta := stickerArchiveMetadata{
		FileID:          sticker.FileId,
		FileUniqueID:    sticker.FileUniqueId,
		Type:            sticker.Type,
		Width:           sticker.Width,
		Height:          sticker.Height,
		IsAnimated:      sticker.IsAnimated,
		IsVideo:         sticker.IsVideo,
		FileSize:        sticker.FileSize,
		Emoji:           sticker.Emoji,
		SetName:         sticker.SetName,
		CustomEmojiID:   sticker.CustomEmojiId,
		NeedsRepainting: sticker.NeedsRepainting,
		ChatID:          ctx.EffectiveChat.Id,
		ChatType:        ctx.EffectiveChat.Type,
		ChatTitle:       ctx.EffectiveChat.Title,
		MessageID:       ctx.EffectiveMessage.MessageId,
		MessageDate:     ctx.EffectiveMessage.Date,
	}
	if sender := ctx.EffectiveSender; sender != nil {
		meta.SenderID = sender.Id()
		if user := ctx.EffectiveMessage.From; user != nil {
			meta.SenderUsername = user.Username
		}
	}
	return meta
}

func safeArchiveKey(value string) string {
	if value == "" {
		return ""
	}
	for _, r := range value {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
			return ""
		}
	}
	return value
}

func safeStickerExtension(telegramPath string, animated bool, video bool) string {
	ext := strings.ToLower(filepath.Ext(telegramPath))
	switch ext {
	case ".webp", ".tgs", ".webm", ".jpg", ".jpeg", ".png":
		return ext
	}
	if video {
		return ".webm"
	}
	if animated {
		return ".tgs"
	}
	return ".webp"
}

func writeFileAtomically(path string, data []byte, mode os.FileMode) error {
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, data, mode); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}
