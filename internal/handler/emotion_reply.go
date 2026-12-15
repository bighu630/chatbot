package handler

import (
	"bytes"
	"chatbot/internal/ai"
	"chatbot/pkg/config"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/rs/zerolog/log"
)

const emotionReplyTriggerRate = 0.8
const emotionReplyDownloadLimit = 20 * 1024 * 1024
const emotionReplyEnabled = true

type emotionReplyClient struct {
	cfg        config.EmotionConfig
	httpClient *http.Client
}

type emotionSearchAPIResponse struct {
	Results []emotionSearchMatch `json:"results"`
}

type emotionSearchMatch struct {
	ID                string  `json:"id"`
	ImageURL          string  `json:"image_url"`
	TelegramStickerID string  `json:"tg_file_id"`
	Distance          float64 `json:"distance"`
}

type emotionImageMatch struct {
	imageURL    string
	tgStickerID string
}

func newEmotionReplyClient(cfg config.EmotionConfig) *emotionReplyClient {
	if !cfg.Enable {
		return nil
	}
	if cfg.APIBaseURL == "" {
		cfg.APIBaseURL = defaultEmotionAPIBaseURL
	}
	return &emotionReplyClient{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: 30 * time.Second},
	}
}

func (g *geminiHandler) maybeSendEmotionReply(b *gotgbot.Bot, ctx *ext.Context, chatContext string, userMessage string, botReply string) {
	if !emotionReplyFeatureEnabled() {
		log.Debug().Msg("skip emotion reply because feature is disabled")
		return
	}
	if g.emotionClient == nil || ctx.EffectiveChat == nil {
		return
	}
	if ctx.EffectiveChat.Type != "group" && ctx.EffectiveChat.Type != "supergroup" {
		return
	}
	if !TriggerWithPercentage(emotionReplyTriggerRate) {
		log.Debug().Float64("rate", emotionReplyTriggerRate).Msg("skip emotion reply because trigger did not hit")
		return
	}
	nsfwMode := defaultGroupEmotionNSFWMode
	if g.groupEmotionNSFW != nil {
		nsfwMode = g.groupEmotionNSFW.mode(ctx.EffectiveChat.Id)
	}
	if nsfwMode != groupEmotionNSFWModeSafe {
		log.Debug().Int("nsfw_mode", nsfwMode).Msg("skip emotion reply because Worker results have no NSFW classification")
		return
	}
	builder, ok := g.ai.(ai.EmotionSearchBuilder)
	if !ok {
		log.Warn().Msg("skip emotion reply because ai provider cannot build emotion search params")
		return
	}
	params, err := builder.BuildEmotionSearchParams(chatContext, userMessage, botReply)
	if err != nil {
		log.Warn().Err(err).Msg("failed to build emotion search params")
		return
	}
	log.Info().Float64("joy", params.Scores.Joy).Float64("anger", params.Scores.Anger).Float64("sadness", params.Scores.Sadness).Float64("fear", params.Scores.Fear).Float64("disgust", params.Scores.Disgust).Float64("surprise", params.Scores.Surprise).Int("nsfw_mode", nsfwMode).Msg("built emotion search params")
	match, err := g.emotionClient.searchImage(params)
	if err != nil {
		log.Warn().Err(err).Msg("failed to search emotion image")
		return
	}
	if match.imageURL == "" && match.tgStickerID == "" {
		return
	}
	if match.tgStickerID != "" {
		if _, err := b.SendSticker(ctx.EffectiveChat.Id, gotgbot.InputFileByID(match.tgStickerID), nil); err != nil {
			log.Warn().Err(err).Str("tg_sticker_id", match.tgStickerID).Msg("failed to send emotion sticker")
			return
		}
		log.Info().Str("tg_sticker_id", match.tgStickerID).Msg("sent emotion sticker")
		return
	}
	name, data, err := g.emotionClient.downloadEmotionImage(match.imageURL)
	if err != nil {
		log.Warn().Err(err).Str("image_url", match.imageURL).Msg("failed to download protected emotion image")
		return
	}
	if _, err := b.SendPhoto(ctx.EffectiveChat.Id, gotgbot.InputFileByReader(name, bytes.NewReader(data)), nil); err != nil {
		log.Warn().Err(err).Str("image_url", match.imageURL).Msg("failed to send emotion image")
		return
	}
	log.Info().Str("image_url", match.imageURL).Msg("sent emotion image")
}

func buildEmotionSearchParamsForNSFWOnly() ai.EmotionSearchParams {
	params := ai.EmotionSearchParams{
		TopK: 5,
	}
	return params
}

func (c *emotionReplyClient) searchImage(params ai.EmotionSearchParams) (emotionImageMatch, error) {
	if c.cfg.APIToken == "" {
		return emotionImageMatch{}, fmt.Errorf("emotion API bearer token is not configured")
	}
	body, err := json.Marshal(map[string]any{"scores": map[string]int{
		"joy": int(params.Scores.Joy * 100), "sadness": int(params.Scores.Sadness * 100),
		"anger": int(params.Scores.Anger * 100), "fear": int(params.Scores.Fear * 100),
		"disgust": int(params.Scores.Disgust * 100), "surprise": int(params.Scores.Surprise * 100),
	}, "n": 10})
	if err != nil {
		return emotionImageMatch{}, err
	}
	url := strings.TrimRight(c.cfg.APIBaseURL, "/") + "/api/nearest"
	log.Info().
		Str("url", url).
		Str("params_json", string(body)).
		Msg("send emotion search request")
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return emotionImageMatch{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIToken)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return emotionImageMatch{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return emotionImageMatch{}, fmt.Errorf("emotion search failed: %s: %s", resp.Status, string(respBody))
	}

	var result emotionSearchAPIResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return emotionImageMatch{}, err
	}
	if len(result.Results) == 0 {
		log.Info().Msg("emotion search returned no matches")
		return emotionImageMatch{}, nil
	}
	match, ok := selectRandomEmotionMatch(result.Results)
	if !ok {
		return emotionImageMatch{}, nil
	}
	if strings.HasPrefix(match.ImageURL, "/") {
		match.ImageURL = strings.TrimRight(c.cfg.APIBaseURL, "/") + match.ImageURL
	}
	return emotionImageMatch{imageURL: match.ImageURL, tgStickerID: match.TelegramStickerID}, nil
}

func selectRandomEmotionMatch(matches []emotionSearchMatch) (emotionSearchMatch, bool) {
	valid := make([]emotionSearchMatch, 0, len(matches))
	for _, match := range matches {
		if match.ImageURL != "" || match.TelegramStickerID != "" {
			valid = append(valid, match)
		}
	}
	if len(valid) == 0 {
		return emotionSearchMatch{}, false
	}
	return valid[rand.N(len(valid))], true
}

func (c *emotionReplyClient) downloadEmotionImage(imageURL string) (string, []byte, error) {
	req, err := http.NewRequest(http.MethodGet, imageURL, nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIToken)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", nil, fmt.Errorf("download emotion image failed: %s: %s", resp.Status, string(body))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, emotionReplyDownloadLimit+1))
	if err != nil {
		return "", nil, err
	}
	if len(data) > emotionReplyDownloadLimit {
		return "", nil, fmt.Errorf("emotion image is larger than %d bytes", emotionReplyDownloadLimit)
	}
	return deriveEmotionImageName(imageURL), data, nil
}

func deriveEmotionImageName(imageURL string) string {
	parsed, err := url.Parse(imageURL)
	if err != nil {
		return "emotion-image"
	}
	name := path.Base(parsed.Path)
	if name == "." || name == "/" || name == "" {
		return "emotion-image"
	}
	return name
}

func emotionReplyFeatureEnabled() bool {
	return emotionReplyEnabled
}
