package handler

import (
	"bytes"
	"chatbot/pkg/config"
	"chatbot/pkg/util"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/rs/zerolog/log"
)

const (
	defaultEmotionAPIBaseURL      = "https://sticker-emotion-api.bighunb666.workers.dev"
	defaultStickerUploadedFile    = "./data/sticker_uploads.json"
	stickerUploadBatchSize        = 1
	stickerUploadFlushInterval    = 5 * time.Minute
	videoStickerMaxFileSize       = 5 * 1024 * 1024
	telegramFileDownloadURLFormat = "https://api.telegram.org/file/bot%s/%s"
	emotionTelegramStickerIDField = "telegram_sticker_id"
	defaultNSFWModel              = "omni-moderation-latest"
	openAIModerationURL           = "https://api.openai.com/v1/moderations"
)

var _ ext.Handler = (*stickerUploadHandler)(nil)

type stickerUploadHandler struct {
	cfg           config.EmotionConfig
	store         *stickerUploadStore
	httpClient    *http.Client
	adminIDs      map[int64]struct{}
	moderationKey string
	moderationURL string

	mu      sync.Mutex
	queue   []stickerUploadJob
	pending map[string]struct{}
	bot     *gotgbot.Bot
}

type stickerUploadJob struct {
	fileID       string
	fileUniqueID string
	isAnimated   bool
	isVideo      bool
	fileSize     int64
	emoji        string
	setName      string
}

type stickerUploadRecord struct {
	Status    string    `json:"status"`
	Reason    string    `json:"reason,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

type stickerUploadStore struct {
	path    string
	mu      sync.Mutex
	records map[string]stickerUploadRecord
}

type preparedStickerImage struct {
	fileUniqueID string
	tgStickerID  string
	name         string
	contentType  string
	data         []byte
	frames       [][]byte
	emoji        string
	setName      string
}

func NewStickerUploadHandler(cfg config.EmotionConfig, aiCfg config.Ai, adminUserIDs []int64) (ext.Handler, error) {
	if cfg.APIBaseURL == "" {
		cfg.APIBaseURL = defaultEmotionAPIBaseURL
	}
	if cfg.UploadedFile == "" {
		cfg.UploadedFile = defaultStickerUploadedFile
	}
	if cfg.Enable && strings.TrimSpace(aiCfg.OpenAIModerationKey) == "" {
		return nil, errors.New("sticker upload requires ai.openaiModerationKey for NSFW filtering")
	}
	store, err := newStickerUploadStore(cfg.UploadedFile)
	if err != nil {
		return nil, err
	}

	h := &stickerUploadHandler{
		cfg:           cfg,
		store:         store,
		httpClient:    &http.Client{Timeout: 2 * time.Minute},
		queue:         make([]stickerUploadJob, 0, stickerUploadBatchSize),
		pending:       make(map[string]struct{}),
		adminIDs:      buildAdminIDSet(adminUserIDs),
		moderationKey: strings.TrimSpace(aiCfg.OpenAIModerationKey),
		moderationURL: openAIModerationURL,
	}
	go h.flushPeriodically()
	return h, nil
}

func (h *stickerUploadHandler) Name() string {
	return "sticker-upload"
}

func (h *stickerUploadHandler) CheckUpdate(b *gotgbot.Bot, ctx *ext.Context) bool {
	if h == nil || !h.cfg.Enable || ctx == nil || ctx.EffectiveChat == nil || ctx.EffectiveMessage == nil || ctx.EffectiveMessage.Sticker == nil {
		return false
	}
	if !h.shouldCollectFromChat(ctx) {
		sticker := ctx.EffectiveMessage.Sticker
		log.Info().
			Int64("chat_id", ctx.EffectiveChat.Id).
			Str("chat_type", ctx.EffectiveChat.Type).
			Str("file_unique_id", sticker.FileUniqueId).
			Msg("skip sticker upload because chat is not eligible")
		return false
	}
	return true
}

func (h *stickerUploadHandler) shouldCollectFromChat(ctx *ext.Context) bool {
	if ctx == nil || ctx.EffectiveChat == nil {
		return false
	}

	switch ctx.EffectiveChat.Type {
	case "group", "supergroup":
		return true
	case "private":
		senderID := int64(0)
		if ctx.EffectiveSender != nil {
			senderID = ctx.EffectiveSender.Id()
		}
		_, ok := h.adminIDs[senderID]
		return ok
	default:
		return false
	}
}

func buildAdminIDSet(ids []int64) map[int64]struct{} {
	set := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set
}

func (h *stickerUploadHandler) HandleUpdate(b *gotgbot.Bot, ctx *ext.Context) error {
	sticker := ctx.EffectiveMessage.Sticker
	log.Info().
		Int64("chat_id", ctx.EffectiveChat.Id).
		Str("chat_type", ctx.EffectiveChat.Type).
		Str("file_unique_id", sticker.FileUniqueId).
		Str("file_id", sticker.FileId).
		Bool("is_animated", sticker.IsAnimated).
		Bool("is_video", sticker.IsVideo).
		Int64("file_size", sticker.FileSize).
		Msg("received sticker for emotion upload")
	if sticker.FileUniqueId == "" || sticker.FileId == "" {
		log.Warn().Msg("skip sticker upload because file id is empty")
		return nil
	}

	h.mu.Lock()
	h.bot = b
	h.mu.Unlock()

	if sticker.IsVideo && sticker.FileSize > videoStickerMaxFileSize {
		log.Info().
			Str("file_unique_id", sticker.FileUniqueId).
			Int64("file_size", sticker.FileSize).
			Msg("skip sticker upload because video sticker is larger than limit")
		return nil
	}
	if h.store != nil && h.store.IsNSFW(sticker.FileUniqueId) {
		log.Info().
			Str("file_unique_id", sticker.FileUniqueId).
			Msg("skip sticker because it was previously rejected as NSFW")
		return nil
	}

	job := stickerUploadJob{
		fileID:       sticker.FileId,
		fileUniqueID: sticker.FileUniqueId,
		isAnimated:   sticker.IsAnimated,
		isVideo:      sticker.IsVideo,
		fileSize:     sticker.FileSize,
		emoji:        sticker.Emoji,
		setName:      sticker.SetName,
	}

	if h.enqueue(job) {
		log.Info().
			Str("file_unique_id", sticker.FileUniqueId).
			Int("batch_size", stickerUploadBatchSize).
			Msg("sticker upload batch is ready")
		go h.flushBatch(b, false)
	}
	return nil
}

func (h *stickerUploadHandler) enqueue(job stickerUploadJob) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	if _, ok := h.pending[job.fileUniqueID]; ok {
		log.Debug().Str("file_unique_id", job.fileUniqueID).Msg("skip sticker upload because sticker is already pending")
		return false
	}
	h.queue = append(h.queue, job)
	h.pending[job.fileUniqueID] = struct{}{}
	log.Info().
		Str("file_unique_id", job.fileUniqueID).
		Int("queue_size", len(h.queue)).
		Msg("sticker queued for emotion upload")
	return len(h.queue) >= stickerUploadBatchSize
}

func (h *stickerUploadHandler) flushPeriodically() {
	ticker := time.NewTicker(stickerUploadFlushInterval)
	defer ticker.Stop()
	for range ticker.C {
		h.mu.Lock()
		b := h.bot
		h.mu.Unlock()
		h.flushBatch(b, true)
	}
}

func (h *stickerUploadHandler) flushBatch(b *gotgbot.Bot, flushAll bool) {
	jobs := h.takeBatch(flushAll)
	if len(jobs) == 0 {
		return
	}
	log.Info().Int("count", len(jobs)).Bool("flush_all", flushAll).Msg("start sticker upload flush")
	if b == nil {
		log.Warn().Int("count", len(jobs)).Msg("skip timed sticker upload flush because bot is unavailable")
		h.requeue(jobs)
		return
	}

	for _, job := range jobs {
		log.Info().Str("file_unique_id", job.fileUniqueID).Bool("is_animated", job.isAnimated).Bool("is_video", job.isVideo).Int64("file_size", job.fileSize).Msg("prepare sticker image for upload")
		image, err := h.prepareStickerImage(b, job)
		if err != nil {
			log.Warn().Err(err).Str("file_unique_id", job.fileUniqueID).Msg("sticker upload failed; queued for retry")
			h.requeue([]stickerUploadJob{job})
			continue
		}
		digest := sha256.Sum256(image.data)
		contentKey := "sha256:" + hex.EncodeToString(digest[:])
		if h.store != nil && h.store.IsNSFW(contentKey) {
			log.Info().
				Str("file_unique_id", job.fileUniqueID).
				Str("content_key", contentKey).
				Msg("skip sticker because identical content was previously rejected as NSFW")
			continue
		}
		nsfw, err := h.isNSFW(image)
		if err != nil {
			log.Warn().Err(err).Str("file_unique_id", job.fileUniqueID).Msg("sticker NSFW check failed; queued for retry")
			h.requeue([]stickerUploadJob{job})
			continue
		}
		if nsfw {
			if h.store != nil {
				h.store.Mark(job.fileUniqueID, "nsfw", "rejected by OpenAI moderation")
				h.store.Mark(contentKey, "nsfw", "rejected by OpenAI moderation")
			}
			log.Warn().
				Str("file_unique_id", job.fileUniqueID).
				Str("emotion_sticker_id", image.tgStickerID).
				Msg("skip sticker upload because NSFW check rejected it")
			continue
		}
		if err := h.uploadImage(image); err != nil {
			log.Warn().Err(err).Str("file_unique_id", job.fileUniqueID).Msg("sticker upload failed; queued for retry")
			h.requeue([]stickerUploadJob{job})
			continue
		}
	}
	log.Info().Int("count", len(jobs)).Msg("finished sticker upload flush")
}

func (h *stickerUploadHandler) takeBatch(flushAll bool) []stickerUploadJob {
	h.mu.Lock()
	defer h.mu.Unlock()

	if len(h.queue) == 0 || (!flushAll && len(h.queue) < stickerUploadBatchSize) {
		return nil
	}

	n := stickerUploadBatchSize
	if flushAll || len(h.queue) < n {
		n = len(h.queue)
	}
	jobs := append([]stickerUploadJob(nil), h.queue[:n]...)
	h.queue = h.queue[n:]
	for _, job := range jobs {
		delete(h.pending, job.fileUniqueID)
	}
	return jobs
}

func (h *stickerUploadHandler) requeue(jobs []stickerUploadJob) {
	h.mu.Lock()
	defer h.mu.Unlock()

	for _, job := range jobs {
		if _, ok := h.pending[job.fileUniqueID]; ok {
			continue
		}
		h.queue = append(h.queue, job)
		h.pending[job.fileUniqueID] = struct{}{}
	}
}

type openAIModerationRequest struct {
	Model string                  `json:"model"`
	Input []openAIModerationInput `json:"input"`
}

type openAIModerationInput struct {
	Type     string `json:"type"`
	ImageURL struct {
		URL string `json:"url"`
	} `json:"image_url"`
}

type openAIModerationResponse struct {
	Results []struct {
		Categories map[string]bool `json:"categories"`
	} `json:"results"`
}

func buildStickerContactSheet(frames [][]byte) ([]byte, error) {
	limit := len(frames)
	if limit > 5 {
		limit = 5
	}
	images := make([]image.Image, 0, limit)
	for _, frame := range frames[:limit] {
		if len(frame) == 0 {
			continue
		}
		img, err := jpeg.Decode(bytes.NewReader(frame))
		if err != nil {
			return nil, fmt.Errorf("decode sticker frame: %w", err)
		}
		images = append(images, img)
	}
	if len(images) == 0 {
		return nil, errors.New("sticker has no usable frames")
	}
	cols := 3
	if len(images) <= 4 {
		cols = 2
	}
	if len(images) == 1 {
		cols = 1
	}
	rows := (len(images) + cols - 1) / cols
	cellW, cellH := 0, 0
	for _, img := range images {
		b := img.Bounds()
		if b.Dx() > cellW {
			cellW = b.Dx()
		}
		if b.Dy() > cellH {
			cellH = b.Dy()
		}
	}
	canvas := image.NewRGBA(image.Rect(0, 0, cols*cellW, rows*cellH))
	draw.Draw(canvas, canvas.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	for i, img := range images {
		b := img.Bounds()
		x := (i % cols) * cellW
		y := (i / cols) * cellH
		draw.Draw(canvas, image.Rect(x, y, x+b.Dx(), y+b.Dy()), img, b.Min, draw.Over)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: 86}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (h *stickerUploadHandler) isNSFW(sticker preparedStickerImage) (bool, error) {
	if strings.TrimSpace(h.moderationKey) == "" {
		return false, errors.New("OpenAI moderation API key is not configured for NSFW check")
	}
	mimeType := sticker.contentType
	data := sticker.data
	if len(sticker.frames) > 0 {
		sheet, err := buildStickerContactSheet(sticker.frames)
		if err != nil {
			return false, err
		}
		mimeType = "image/jpeg"
		data = sheet
	}
	if len(data) == 0 {
		return false, errors.New("sticker image data is empty")
	}
	input := openAIModerationInput{Type: "image_url"}
	input.ImageURL.URL = "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data)
	payload, err := json.Marshal(openAIModerationRequest{
		Model: defaultNSFWModel,
		Input: []openAIModerationInput{input},
	})
	if err != nil {
		return false, err
	}
	endpoint := h.moderationURL
	if endpoint == "" {
		endpoint = openAIModerationURL
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(h.moderationKey))
	resp, err := h.httpClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return false, fmt.Errorf("OpenAI moderation HTTP %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	var out openAIModerationResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return false, err
	}
	if len(out.Results) == 0 {
		return false, errors.New("OpenAI moderation returned no results")
	}
	categories := out.Results[0].Categories
	return categories["sexual"] || categories["sexual/minors"], nil
}

func (h *stickerUploadHandler) prepareStickerImage(b *gotgbot.Bot, job stickerUploadJob) (preparedStickerImage, error) {
	file, err := b.GetFile(job.fileID, nil)
	if err != nil {
		return preparedStickerImage{}, err
	}
	if file.FilePath == "" {
		return preparedStickerImage{}, errors.New("telegram file path is empty")
	}
	fileSize := job.fileSize
	if fileSize == 0 {
		fileSize = file.FileSize
	}
	if fileSize > videoStickerMaxFileSize {
		return preparedStickerImage{}, errors.New("sticker exceeds 5MiB Worker limit")
	}
	raw, ext, err := h.downloadTelegramFile(b, file.FilePath)
	if err != nil {
		return preparedStickerImage{}, err
	}
	if job.isAnimated && !job.isVideo {
		gifData, _, gifExt, convertErr := convertStickerData(raw, ext, true)
		if convertErr != nil {
			return preparedStickerImage{}, convertErr
		}
		raw, ext = gifData, gifExt
	}
	contentType := contentTypeFromTelegramExt(ext)
	if contentType == "" {
		return preparedStickerImage{}, fmt.Errorf("unsupported Telegram sticker format: %s", ext)
	}
	var frames [][]byte
	if job.isAnimated || job.isVideo || ext == ".gif" {
		frames, err = extractScoringFrames(raw, ext)
		if err != nil {
			return preparedStickerImage{}, err
		}
	}
	return preparedStickerImage{fileUniqueID: job.fileUniqueID, tgStickerID: job.fileID, name: job.fileUniqueID + ext, contentType: contentType, data: raw, frames: frames, emoji: job.emoji, setName: job.setName}, nil
}

func (h *stickerUploadHandler) downloadTelegramFile(b *gotgbot.Bot, filePath string) ([]byte, string, error) {
	url := fmt.Sprintf(telegramFileDownloadURLFormat, b.Token, filePath)
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := h.httpClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("telegram file download failed: %s", resp.Status)
	}

	var buf bytes.Buffer
	if _, err := io.Copy(&buf, resp.Body); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), strings.ToLower(filepath.Ext(filePath)), nil
}

func (h *stickerUploadHandler) uploadImages(images []preparedStickerImage) error {
	for _, image := range images {
		if err := h.uploadImage(image); err != nil {
			return err
		}
	}
	return nil
}

func (h *stickerUploadHandler) uploadImage(image preparedStickerImage) error {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	frameNumber := 0
	part, err := writer.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {fmt.Sprintf(`form-data; name="image"; filename="%s"`, image.name)},
		"Content-Type":        {image.contentType},
	})
	if err != nil {
		return err
	}
	if _, err := part.Write(image.data); err != nil {
		return err
	}
	for _, frame := range image.frames {
		frameNumber++
		part, err := writer.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {fmt.Sprintf(`form-data; name="frame"; filename="frame-%02d.jpg"`, frameNumber)},
			"Content-Type":        {"image/jpeg"},
		})
		if err != nil {
			return err
		}
		if _, err := part.Write(frame); err != nil {
			return err
		}
	}
	for key, value := range map[string]string{
		"tg_file_id":          image.tgStickerID,
		"tg_file_unique_id":   image.fileUniqueID,
		"tg_sticker_set_name": image.setName,
		"tg_emoji":            image.emoji,
	} {
		if value != "" {
			if err := writer.WriteField(key, value); err != nil {
				return err
			}
		}
	}
	if err := writer.Close(); err != nil {
		return err
	}
	endpoint := strings.TrimRight(h.cfg.APIBaseURL, "/") + "/api/upload"
	req, err := http.NewRequest(http.MethodPost, endpoint, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if h.cfg.APIToken == "" {
		return errors.New("emotion API bearer token is not configured")
	}
	req.Header.Set("Authorization", "Bearer "+h.cfg.APIToken)
	resp, err := h.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("emotion upload failed: %s: %s", resp.Status, string(respBody))
	}
	return nil
}

func contentTypeFromTelegramExt(ext string) string {
	switch strings.ToLower(ext) {
	case ".webp":
		return "image/webp"
	case ".webm":
		return "video/webm"
	case ".gif":
		return "image/gif"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".tgs":
		return ""
	default:
		return ""
	}
}

func extractScoringFrames(data []byte, ext string) ([][]byte, error) {
	dir, err := os.MkdirTemp("", "sticker-frames-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	input := filepath.Join(dir, "input"+ext)
	if err := os.WriteFile(input, data, 0o600); err != nil {
		return nil, err
	}
	pattern := filepath.Join(dir, "frame-%02d.jpg")
	cmd := exec.Command("ffmpeg", "-v", "error", "-y", "-i", input, "-vf", "fps=2,scale=512:-1:flags=lanczos", "-frames:v", "5", pattern)
	if output, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("extract animated sticker frames: %w: %s", err, string(output))
	}
	paths, err := filepath.Glob(filepath.Join(dir, "frame-*.jpg"))
	if err != nil {
		return nil, err
	}
	if len(paths) < 2 {
		return nil, fmt.Errorf("animated sticker yielded %d scoring frames; need at least 2", len(paths))
	}
	frames := make([][]byte, 0, len(paths))
	for _, framePath := range paths {
		frame, err := os.ReadFile(framePath)
		if err != nil {
			return nil, err
		}
		frames = append(frames, frame)
	}
	return frames, nil
}

func newStickerUploadStore(path string) (*stickerUploadStore, error) {
	store := &stickerUploadStore{
		path:    path,
		records: make(map[string]stickerUploadRecord),
	}
	if err := store.load(); err != nil {
		return nil, err
	}
	return store, nil
}

func (s *stickerUploadStore) Has(fileUniqueID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.records[fileUniqueID]
	return ok
}

func (s *stickerUploadStore) IsNSFW(key string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[key]
	return ok && record.Status == "nsfw"
}

func (s *stickerUploadStore) Mark(fileUniqueID string, status string, reason string) {
	if fileUniqueID == "" {
		return
	}
	s.mu.Lock()
	s.records[fileUniqueID] = stickerUploadRecord{
		Status:    status,
		Reason:    reason,
		UpdatedAt: time.Now(),
	}
	if err := s.saveLocked(); err != nil {
		log.Error().Err(err).Str("file_unique_id", fileUniqueID).Msg("failed to save sticker upload store")
	}
	s.mu.Unlock()
}

func (s *stickerUploadStore) load() error {
	if s.path == "" {
		return errors.New("sticker upload store path is empty")
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	return json.Unmarshal(data, &s.records)
}

func (s *stickerUploadStore) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.records, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func convertStickerData(data []byte, ext string, animated bool) ([]byte, string, string, error) {
	ext = strings.ToLower(ext)
	switch ext {
	case ".tgs":
		return convertTgsToGif(data)
	case ".webm":
		return convertVideoToGif(data, ext)
	case ".gif":
		return data, "image/gif", ".gif", nil
	default:
		if animated {
			return nil, "", "", fmt.Errorf("unsupported animated sticker format: %s", ext)
		}
		pngData, err := util.ToPNG(strings.TrimPrefix(ext, "."), data)
		if err != nil {
			return nil, "", "", err
		}
		return pngData, "image/png", ".png", nil
	}
}

func convertVideoToGif(data []byte, ext string) ([]byte, string, string, error) {
	return convertWithCommand(data, ext, ".gif", "ffmpeg", []string{"-y", "-i", "{input}", "-vf", "fps=15,scale=512:-1:flags=lanczos", "{output}"}...)
}

func convertTgsToGif(data []byte) ([]byte, string, string, error) {
	if _, err := exec.LookPath("lottie_convert.py"); err == nil {
		return convertWithCommand(data, ".tgs", ".gif", "lottie_convert.py", "{input}", "{output}")
	}
	if _, err := exec.LookPath("rlottie-converter"); err == nil {
		return convertWithCommand(data, ".tgs", ".gif", "rlottie-converter", "{input}", "{output}")
	}
	return nil, "", "", errors.New("tgs sticker requires lottie_convert.py or rlottie-converter")
}

func convertWithCommand(data []byte, inputExt string, outputExt string, command string, args ...string) ([]byte, string, string, error) {
	dir, err := os.MkdirTemp("", "sticker-convert-*")
	if err != nil {
		return nil, "", "", err
	}
	defer os.RemoveAll(dir)

	inputPath := filepath.Join(dir, "input"+inputExt)
	outputPath := filepath.Join(dir, "output"+outputExt)
	if inputExt == ".tgs" {
		data, err = decompressTGS(data)
		if err != nil {
			return nil, "", "", err
		}
		inputPath = filepath.Join(dir, "input.json")
	}
	if err := os.WriteFile(inputPath, data, 0o644); err != nil {
		return nil, "", "", err
	}

	for i, arg := range args {
		args[i] = strings.ReplaceAll(strings.ReplaceAll(arg, "{input}", inputPath), "{output}", outputPath)
	}
	cmd := exec.Command(command, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, "", "", fmt.Errorf("%s failed: %w: %s", command, err, string(output))
	}

	converted, err := os.ReadFile(outputPath)
	if err != nil {
		return nil, "", "", err
	}
	return converted, "image/gif", outputExt, nil
}

func decompressTGS(data []byte) ([]byte, error) {
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return data, nil
	}
	defer reader.Close()
	return io.ReadAll(reader)
}
