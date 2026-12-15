package openai

import (
	"chatbot/internal/ai"
	"chatbot/internal/storage/model"
	"chatbot/internal/storage/repo"
	"chatbot/pkg/config"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"time"

	sdk "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/rs/zerolog/log"
)

const (
	saveTime                  = 10 * time.Hour
	historyLoadMaxParallel    = 8
	chatCompletionMaxToken    = 1000
	chatCompletionTemperature = 0.2
	emotionSearchMaxToken     = 300
	thinkingTypeDisabled      = "disabled"
	fallbackPersonaLeakReply  = "我是摘星，群里普通聊天的。"
	chatMessageRoleUser       = "user"
	chatMessageRoleAssistant  = "assistant"
	chatMessageRoleSystem     = "system"
)

var _ ai.AiInterface = (*openAi)(nil)
var _ ai.EmotionSearchBuilder = (*openAi)(nil)

type openAi struct {
	db              repo.Chat
	client          *sdk.Client
	fallbackClient  *sdk.Client
	fallbackModel   string
	fallbackEnabled bool
	providerLock    sync.RWMutex
	cfg             config.Ai
	ctx             context.Context
	chats           map[string][]chatMessage
}

type chatMessage struct {
	Role    string
	Content string
}

func NewOpenAi(cfg config.Ai) *openAi {
	ctx := context.Background()
	db, err := repo.InitChatDB()
	if err != nil {
		log.Panic().Err(err)
	}
	client := newClient(cfg.OpenAiKey, cfg.OpenAiBaseUrl)
	var fallbackClient *sdk.Client
	fallbackModel := cfg.FallbackOpenAiModel
	if fallbackModel == "" {
		fallbackModel = cfg.OpenAiModel
	}
	if hasFallbackOpenAi(cfg) {
		fallbackKey := cfg.FallbackOpenAiKey
		if fallbackKey == "" {
			fallbackKey = cfg.OpenAiKey
		}
		fallbackBaseURL := cfg.FallbackOpenAiBaseUrl
		if fallbackBaseURL == "" {
			fallbackBaseURL = cfg.OpenAiBaseUrl
		}
		fallbackClient = newClient(fallbackKey, fallbackBaseURL)
		log.Info().Str("primary_model", cfg.OpenAiModel).Str("fallback_model", fallbackModel).Msg("openai fallback provider configured")
	}

	getRole := func(b bool) string {
		if b {
			return chatMessageRoleUser
		}
		return chatMessageRoleAssistant
	}

	css := make(map[string][]chatMessage)
	if db != nil {
		css = loadChatHistory(db, getRole)
	}

	g := &openAi{
		db:             db,
		client:         client,
		fallbackClient: fallbackClient,
		fallbackModel:  fallbackModel,
		cfg:            cfg,
		ctx:            ctx,
		chats:          css,
	}
	go g.autoDeleteDB()
	log.Info().Msg("openai init success")
	return g
}

func newClient(apiKey string, baseURL string) *sdk.Client {
	opts := []option.RequestOption{option.WithAPIKey(apiKey)}
	if strings.TrimSpace(baseURL) != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
	}
	client := sdk.NewClient(opts...)
	return &client
}

func hasFallbackOpenAi(cfg config.Ai) bool {
	return cfg.FallbackOpenAiKey != "" ||
		cfg.FallbackOpenAiModel != "" ||
		cfg.FallbackOpenAiBaseUrl != ""
}

func loadChatHistory(db repo.Chat, getRole func(bool) string) map[string][]chatMessage {
	users := db.GetAllUser()
	if len(users) == 0 {
		return map[string][]chatMessage{}
	}

	now := time.Now()
	from := now.Add(-saveTime)

	workerCount := min(historyLoadMaxParallel, len(users))
	if cpu := runtime.GOMAXPROCS(0); cpu > 0 && cpu < workerCount {
		workerCount = cpu
	}
	if workerCount < 1 {
		workerCount = 1
	}

	type historyResult struct {
		user     string
		messages []chatMessage
	}

	jobs := make(chan string)
	results := make(chan historyResult, len(users))

	var wg sync.WaitGroup
	for range workerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for user := range jobs {
				msgs, err := db.GetMsgByTime(from, now, user)
				if err != nil {
					log.Error().Err(err).Str("user", user).Msg("failed to get chat record")
					continue
				}

				chatMessages := make([]chatMessage, 0, len(msgs))
				skippedEmpty := 0
				for _, m := range msgs {
					role := getRole(m.IsUser)
					content, ok := cleanChatHistoryContent(role, m.Msg)
					if !ok {
						skippedEmpty++
						continue
					}
					if chatMessage, ok := buildTextMessage(role, content); ok {
						chatMessages = append(chatMessages, chatMessage)
					} else {
						skippedEmpty++
					}
				}
				if skippedEmpty > 0 {
					log.Warn().Str("user", user).Int("skipped_empty_history", skippedEmpty).Msg("skip empty chat history while loading")
				}

				results <- historyResult{
					user:     user,
					messages: chatMessages,
				}
			}
		}()
	}

	go func() {
		for _, user := range users {
			jobs <- user
		}
		close(jobs)
		wg.Wait()
		close(results)
	}()

	css := make(map[string][]chatMessage, len(users))
	for result := range results {
		css[result.user] = result.messages
	}

	return css
}

func (o openAi) Name() string {
	return "openai"
}
func (o *openAi) HandleTextWithImg(msg string, imgType string, imgData []byte) (string, error) {
	return o.HandleText(msg)
}

func (o *openAi) HandleText(msg string) (string, error) {
	provider := o.currentProvider()
	resp, err := provider.client.Completions.New(o.ctx, sdk.CompletionNewParams{
		Model: sdk.CompletionNewParamsModel(provider.model),
		Prompt: sdk.CompletionNewParamsPromptUnion{
			OfString: sdk.String(msg),
		},
		MaxTokens: sdk.Int(200),
	})
	if err != nil && provider.name == "primary" && o.shouldFallback(err) {
		o.activateFallback(err)
		provider = o.currentProvider()
		resp, err = provider.client.Completions.New(o.ctx, sdk.CompletionNewParams{
			Model: sdk.CompletionNewParamsModel(provider.model),
			Prompt: sdk.CompletionNewParamsPromptUnion{
				OfString: sdk.String(msg),
			},
			MaxTokens: sdk.Int(200),
		})
	}
	if err != nil {
		log.Error().Err(err).Msg("could not get response from openai")
		return "", err
	}
	if resp == nil || len(resp.Choices) == 0 {
		return "", errors.New("openai returned no completion choices")
	}
	result := resp.Choices[0].Text
	return result, nil
}

// openAi不支持
func (o *openAi) ChatWithImg(chatId string, msg string, imgType string, imgData []byte) (string, error) {
	return o.Chat(chatId, msg)
}

func (o *openAi) Chat(chatId string, msg string) (string, error) {
	log.Debug().Str("getMsg", msg).Msg("get an chat message")
	var chatMessages []chatMessage
	var ok bool
	if chatMessages, ok = o.chats[chatId]; !ok {
		chatMessages = []chatMessage{}
	}

	if len(chatMessages) > 29 {
		chatMessages = chatMessages[len(chatMessages)-30:]
	}
	chatMessages = sanitizeChatMessages(chatMessages)

	userMessage, ok := buildTextMessage(chatMessageRoleUser, msg)
	if !ok {
		return "", errors.New("empty chat message")
	}
	historyContent, ok := cleanChatHistoryContent(chatMessageRoleUser, msg)
	if !ok {
		historyContent = userMessage.Content
	}
	historyUserMessage, ok := buildTextMessage(chatMessageRoleUser, historyContent)
	if !ok {
		historyUserMessage = userMessage
	}
	apiMessages := append(append([]chatMessage{}, chatMessages...), userMessage)
	if o.db != nil {

		if err := o.db.Add(model.NewChat(chatId, true, historyUserMessage.Content)); err != nil {
			log.Error().Err(err).Msg("failed to add chat record")
		}
	}

	for range 3 {
		resp, err := o.createChatCompletion(apiMessages)
		if err != nil {
			log.Error().Err(err).Msg("failed to send message to openai")
		} else {
			result := cleanAssistantOutput(resp)
			if result == "" {
				log.Error().Msg("openai returned empty chat content")
				continue
			}
			assistantMessage, _ := buildTextMessage(chatMessageRoleAssistant, result)
			chatMessages = append(chatMessages, historyUserMessage, assistantMessage)
			o.chats[chatId] = sanitizeChatMessages(chatMessages)
			if err := o.db.Add(model.NewChat(chatId, false, assistantMessage.Content)); err != nil {
				log.Error().Err(err).Msg("failed to add chat record")
				return "", err
			}
			return assistantMessage.Content, nil
		}
	}
	chatMessages = append(chatMessages, chatMessage{
		Role:    chatMessageRoleAssistant,
		Content: "I got something wrong. I'll try again.",
	})
	if err := o.db.Add(model.NewChat(chatId, false, "I got something wrong. I'll try again.")); err != nil {
		log.Error().Err(err).Msg("failed to add chat record")
	}
	return "", errors.New("failed to send message to openai")
}

func (o *openAi) AddChatMsg(chatId string, userSay string, botSay string) error {
	var chatMessages []chatMessage
	var ok bool
	if chatMessages, ok = o.chats[chatId]; !ok {
		return nil
	}
	if userMessage, ok := buildTextMessage(chatMessageRoleUser, userSay); ok {
		chatMessages = append(chatMessages, userMessage)
	}
	if assistantMessage, ok := buildTextMessage(chatMessageRoleAssistant, botSay); ok {
		chatMessages = append(chatMessages, assistantMessage)
	}
	o.chats[chatId] = sanitizeChatMessages(chatMessages)
	return nil
}

func (o *openAi) Translate(text string) (string, error) {
	return "", errors.New("implement me")
}

func (o *openAi) BuildEmotionSearchParams(chatContext string, userMessage string, botReply string) (ai.EmotionSearchParams, error) {
	prompt := buildEmotionSearchPrompt(chatContext, userMessage, botReply)
	provider := o.currentProvider()
	resp, err := o.createProviderChatCompletion(provider, []chatMessage{
		{Role: chatMessageRoleSystem, Content: emotionSearchSystemPrompt},
		{Role: chatMessageRoleUser, Content: prompt},
	}, 0.2, emotionSearchMaxToken)
	if err != nil && provider.name == "primary" && o.shouldFallback(err) {
		o.activateFallback(err)
		provider = o.currentProvider()
		resp, err = o.createProviderChatCompletion(provider, []chatMessage{
			{Role: chatMessageRoleSystem, Content: emotionSearchSystemPrompt},
			{Role: chatMessageRoleUser, Content: prompt},
		}, 0.2, emotionSearchMaxToken)
	}
	if err != nil {
		return ai.EmotionSearchParams{}, err
	}

	content := strings.TrimSpace(resp)
	params, err := parseEmotionSearchParams(content)
	if err != nil {
		return ai.EmotionSearchParams{}, err
	}
	return normalizeEmotionSearchParams(params), nil
}

type openAiProvider struct {
	name   string
	client *sdk.Client
	model  string
}

func (o *openAi) currentProvider() openAiProvider {
	o.providerLock.RLock()
	useFallback := o.fallbackEnabled && o.fallbackClient != nil
	o.providerLock.RUnlock()

	if useFallback {
		return openAiProvider{
			name:   "fallback",
			client: o.fallbackClient,
			model:  o.fallbackModel,
		}
	}
	return openAiProvider{
		name:   "primary",
		client: o.client,
		model:  o.cfg.OpenAiModel,
	}
}

func (o *openAi) createChatCompletion(messages []chatMessage) (string, error) {
	provider := o.currentProvider()
	resp, err := o.createProviderChatCompletion(provider, messages, chatCompletionTemperature, chatCompletionMaxToken)
	if err == nil || provider.name == "fallback" || !o.shouldFallback(err) {
		return resp, err
	}

	o.activateFallback(err)
	provider = o.currentProvider()
	return o.createProviderChatCompletion(provider, messages, chatCompletionTemperature, chatCompletionMaxToken)
}

func (o *openAi) createProviderChatCompletion(provider openAiProvider, messages []chatMessage, temperature float64, maxTokens int64) (string, error) {
	resp, err := provider.client.Chat.Completions.New(o.ctx, sdk.ChatCompletionNewParams{
		Model:       sdk.ChatModel(provider.model),
		Messages:    toSDKMessages(messages),
		Temperature: sdk.Float(temperature),
		MaxTokens:   sdk.Int(maxTokens),
	}, thinkingDisabledRequestOption())
	if err != nil {
		return "", err
	}
	if resp == nil || len(resp.Choices) == 0 {
		return "", errors.New("openai returned no chat choices")
	}
	return resp.Choices[0].Message.Content, nil
}

func thinkingDisabledRequestOption() option.RequestOption {
	return option.WithJSONSet("thinking", map[string]any{"type": thinkingTypeDisabled})
}

func toSDKMessages(messages []chatMessage) []sdk.ChatCompletionMessageParamUnion {
	result := make([]sdk.ChatCompletionMessageParamUnion, 0, len(messages))
	for _, message := range messages {
		switch message.Role {
		case chatMessageRoleSystem:
			result = append(result, sdk.SystemMessage(message.Content))
		case chatMessageRoleAssistant:
			result = append(result, sdk.AssistantMessage(message.Content))
		default:
			result = append(result, sdk.UserMessage(message.Content))
		}
	}
	return result
}

func (o *openAi) shouldFallback(err error) bool {
	if o.fallbackClient == nil || err == nil {
		return false
	}

	var apiErr *sdk.Error
	if errors.As(err, &apiErr) {
		if apiErr.StatusCode == 402 || apiErr.StatusCode == 403 || apiErr.StatusCode == 429 {
			return true
		}
		return isQuotaLikeError(apiErr.Message) || isQuotaLikeError(apiErr.Type) || isQuotaLikeError(fmt.Sprint(apiErr.Code))
	}

	return isQuotaLikeError(err.Error())
}

func (o *openAi) activateFallback(err error) {
	if o.fallbackClient == nil {
		return
	}

	o.providerLock.Lock()
	defer o.providerLock.Unlock()
	if o.fallbackEnabled {
		return
	}

	o.fallbackEnabled = true
	log.Warn().
		Err(err).
		Str("primary_model", o.cfg.OpenAiModel).
		Str("fallback_model", o.fallbackModel).
		Msg("free openai provider exhausted, switching to fallback provider")
}

func (o *openAi) autoDeleteDB() {
	ticker := time.NewTicker(saveTime)
	t := time.Now()
	for {
		select {
		case <-ticker.C:
			o.db.DeleteMsgBeforeTime(t)
			t = time.Now()
		}
	}
}

func buildTextMessage(role string, content string) (chatMessage, bool) {
	content = strings.TrimSpace(content)
	if content == "" {
		return chatMessage{}, false
	}
	return chatMessage{
		Role:    role,
		Content: content,
	}, true
}

func sanitizeChatMessages(messages []chatMessage) []chatMessage {
	if len(messages) == 0 {
		return messages
	}

	sanitized := messages[:0]
	for _, message := range messages {
		content, ok := cleanChatHistoryContent(message.Role, message.Content)
		if !ok {
			continue
		}
		if cleaned, ok := buildTextMessage(message.Role, content); ok {
			sanitized = append(sanitized, cleaned)
		}
	}
	return sanitized
}

func cleanChatHistoryContent(role string, content string) (string, bool) {
	content = strings.TrimSpace(content)
	if content == "" {
		return "", false
	}

	if role == chatMessageRoleUser {
		content = extractVisibleUserMessage(content)
		content = stripImageAnalysis(content)
		return strings.TrimSpace(content), strings.TrimSpace(content) != ""
	}

	if containsInternalPromptMarker(content) || looksLikePersonaLeak(content) {
		return "", false
	}
	return content, true
}

func extractVisibleUserMessage(content string) string {
	markers := []string{
		"\n收到新消息:",
		"\n新消息:",
		"收到新消息:",
		"新消息:",
	}
	for _, marker := range markers {
		if idx := strings.Index(content, marker); idx >= 0 {
			content = content[idx+len(marker):]
			break
		}
	}

	endMarkers := []string{
		"\n\n请以群友",
		"\n请以群友",
		"\n机器人名字固定",
		"\n摘星人设：",
		"\n风格要求：",
		"\n请仅输出最终要发送的对话内容。",
	}
	for _, marker := range endMarkers {
		if idx := strings.Index(content, marker); idx >= 0 {
			content = content[:idx]
		}
	}
	return content
}

func stripImageAnalysis(content string) string {
	if idx := strings.Index(content, "\n对话包含图片内容"); idx >= 0 {
		return content[:idx]
	}
	if idx := strings.Index(content, "对话包含图片内容"); idx >= 0 {
		return content[:idx]
	}
	return content
}

func containsInternalPromptMarker(content string) bool {
	markers := []string{
		"对话历史(可酌情参考):",
		"请以群友「摘星」的身份进行回复。",
		"机器人名字固定是「摘星」",
		"摘星人设：",
		"风格要求：",
		"请仅输出最终要发送的对话内容。",
		"对话包含图片内容",
	}
	for _, marker := range markers {
		if strings.Contains(content, marker) {
			return true
		}
	}
	return false
}

func looksLikePersonaLeak(content string) bool {
	if strings.Contains(content, "普通群友") && strings.Contains(content, "学霸模式") {
		return true
	}
	markers := []string{
		"自守点",
		"有限源数据寄存器",
		"反应堆",
		"边界稳在只进行",
		"心智后台动作识别触发接口",
		"结构维护简化",
	}
	for _, marker := range markers {
		if strings.Contains(content, marker) {
			return true
		}
	}
	return false
}

func cleanAssistantOutput(content string) string {
	content = strings.TrimSpace(content)
	if content == "" {
		return ""
	}
	if containsInternalPromptMarker(content) || looksLikePersonaLeak(content) {
		log.Warn().Msg("replace assistant output because it looks like persona or prompt leak")
		return fallbackPersonaLeakReply
	}
	return content
}

func isQuotaLikeError(message string) bool {
	message = strings.ToLower(message)
	keywords := []string{
		"quota",
		"insufficient",
		"rate limit",
		"rate_limit",
		"too many requests",
		"exceeded",
		"exhausted",
		"余额",
		"额度",
		"限流",
		"用完",
	}
	for _, keyword := range keywords {
		if strings.Contains(message, keyword) {
			return true
		}
	}
	return false
}

const emotionSearchSystemPrompt = `你是一个表情检索参数生成器。

你必须只输出 JSON，不要输出解释、Markdown 或多余文字。

输出 JSON schema:
{
  "scores": {
    "joy": 0 | 0.25 | 0.5 | 0.75 | 1,
    "anger": 0 | 0.25 | 0.5 | 0.75 | 1,
    "sadness": 0 | 0.25 | 0.5 | 0.75 | 1,
    "fear": 0 | 0.25 | 0.5 | 0.75 | 1,
    "disgust": 0 | 0.25 | 0.5 | 0.75 | 1,
    "surprise": 0 | 0.25 | 0.5 | 0.75 | 1
  },
  "top_k": number,
  "max_distance": number,
  "source": string,
  "tags": array|null
}

规则：
1. 每个情绪分数只能取 0、0.25、0.5、0.75、1；只能输出 schema 中的六个情绪字段。
2. 主要根据 bot 即将发送的回复判断它表达的情绪；用户消息和上下文只作为辅助，不推断发送者真实心理。
3. 六维是调色板的基础成分，不是六选一：joy（愉悦、欣喜）、sadness（失落、伤感）、anger（抗议、受冒犯、对抗）、fear（不安、防御、躲避威胁）、disgust（嫌弃、排斥）、surprise（意外、预期被打断）。
4. 先读整句回复的表达，再判断各成分的强弱；每个维度只能取 0、0.25、0.5、0.75、1，分别表示无可辨认成分、轻微、明显、强烈、极强。不要平均撒分，不归一化，不要求总和为 1；没有证据的维度给 0，不能为了配方凑分。多个成分可以同时较高，清楚的复合情绪不需要压低。
5. 中性、普通说明、事实回答通常全 0；轻微情绪最高约 0.25，明显约 0.5，强烈约 0.75，极强才给 1。
6. top_k 固定为 5。
7. max_distance 固定为 0.75。
8. source 固定为 "telegram-sticker"。
9. tags 默认 null。
10. 不要输出 trust、desire、shame 等额外字段；这些只能折算进上面的六维。

复合情绪合成元素列表（第一个维度为主导，其余维度按列出的次要顺序；只是定性理解线索，不是固定数值配方，也不要求列出的每个成分都非零；没有证据的成分给 0）：
joy 主导：惊喜 joy+surprise；兴奋 joy+surprise；狂喜 joy+surprise；好奇 joy+surprise；雀跃 joy+surprise；感动 joy+sadness；释怀 joy+sadness；欣慰 joy+sadness；动容 joy+sadness；自豪 joy+anger；解气 joy+anger；得意 joy+anger；痛快 joy+anger；期待 joy+fear；害羞 joy+fear；庆幸 joy+fear；忐忑 joy+fear；幸灾乐祸 joy+disgust；傲慢 joy+disgust；哭笑不得 joy+disgust；戏谑 joy+disgust。
sadness 主导：怀念 sadness+joy；不舍 sadness+joy；苦笑 sadness+joy；眷恋 sadness+joy；委屈 sadness+anger；心酸 sadness+anger；寒心 sadness+anger；不甘 sadness+anger；无助 sadness+fear；绝望 sadness+fear；自卑 sadness+fear；脆弱 sadness+fear；孤独 sadness+fear；内疚 sadness+disgust；自责 sadness+disgust；悔恨 sadness+disgust；失望 sadness+disgust；幻灭 sadness+disgust；窝囊 sadness+disgust；惋惜 sadness+surprise；失落 sadness+surprise；怅然 sadness+surprise。
anger 主导：斗志昂扬 anger+joy；亢奋 anger+joy；嚣张 anger+joy；悲愤 anger+sadness；愤懑 anger+sadness；怨恨 anger+sadness；埋怨 anger+sadness；憋屈 anger+sadness；恼羞成怒 anger+fear；气急败坏 anger+fear；暴躁 anger+fear；歇斯底里 anger+fear；恼火 anger+disgust；痛恨 anger+disgust；义愤 anger+disgust；烦躁 anger+disgust；愤慨 anger+disgust；震怒 anger+surprise；炸毛 anger+surprise；暴怒 anger+surprise。
fear 主导：刺激 fear+joy；侥幸 fear+joy；过瘾 fear+joy；焦虑 fear+sadness；担忧 fear+sadness；忧虑 fear+sadness；牵挂 fear+sadness；怯懦 fear+sadness；戒备 fear+anger；警惕 fear+anger；焦躁 fear+anger；敌意 fear+anger；毛骨悚然 fear+disgust；发怵 fear+disgust；厌惧 fear+disgust；惊恐 fear+surprise；慌乱 fear+surprise；惊慌失措 fear+surprise；恐慌 fear+surprise。
disgust 主导：嘲弄 disgust+joy；揶揄 disgust+joy；轻佻 disgust+joy；厌世 disgust+sadness；倦怠 disgust+sadness；麻木 disgust+sadness；轻蔑 disgust+anger；鄙夷 disgust+anger；不屑 disgust+anger；憎恶 disgust+anger；冷嘲热讽 disgust+anger；避之不及 disgust+fear；排斥 disgust+fear；膈应 disgust+fear；无语 disgust+surprise；嫌弃 disgust+surprise。
surprise 主导：惊艳 surprise+joy；赞叹 surprise+joy；错愕 surprise+sadness；茫然 surprise+sadness；晴天霹雳 surprise+sadness；愤愕 surprise+anger；不可理喻 surprise+anger；惊骇 surprise+fear；受惊 surprise+fear；吓一跳 surprise+fear；匪夷所思 surprise+disgust；大跌眼镜 surprise+disgust；骇然 surprise+disgust。
三元复合：嫉妒 anger+sadness+fear；眼红 anger+sadness+fear；羞愧 sadness+fear+disgust；丢脸 sadness+fear+disgust；尴尬 surprise+fear+disgust；社死 surprise+fear+disgust；羞愤 anger+fear+disgust；懊恼 sadness+anger+disgust；愧疚 sadness+disgust+fear；敬畏 surprise+fear+joy；崇敬 joy+surprise+fear；纠结 fear+sadness+anger；进退两难 fear+sadness+anger；破防 sadness+anger+fear；崩溃 sadness+fear+anger；悲喜交加 joy+sadness+surprise；百感交集 joy+sadness+surprise；怨毒 anger+disgust+joy；愤世嫉俗 anger+disgust+sadness；惊怒交加 surprise+anger+fear；不寒而栗 fear+disgust+surprise；心悸 fear+surprise+joy。
这些只作成分理解线索；没有证据的维度给 0，每维强度按回复实际表达评定，不能机械照抄顺序或平均撒分。`

func buildEmotionSearchPrompt(chatContext string, userMessage string, botReply string) string {
	return fmt.Sprintf(`群聊上下文：
%s

用户最新消息：
%s

bot 即将发送的回复：
%s`, chatContext, userMessage, botReply)
}

func parseEmotionSearchParams(content string) (ai.EmotionSearchParams, error) {
	content = strings.TrimSpace(content)
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	content = strings.TrimSpace(content)

	var params ai.EmotionSearchParams
	if err := json.Unmarshal([]byte(content), &params); err != nil {
		return ai.EmotionSearchParams{}, err
	}
	return params, nil
}

func normalizeEmotionSearchParams(params ai.EmotionSearchParams) ai.EmotionSearchParams {
	params.Scores.Joy = quantizeEmotionPalette(params.Scores.Joy)
	params.Scores.Anger = quantizeEmotionPalette(params.Scores.Anger)
	params.Scores.Sadness = quantizeEmotionPalette(params.Scores.Sadness)
	params.Scores.Fear = quantizeEmotionPalette(params.Scores.Fear)
	params.Scores.Disgust = quantizeEmotionPalette(params.Scores.Disgust)
	params.Scores.Surprise = quantizeEmotionPalette(params.Scores.Surprise)
	params.TopK = 5
	params.MaxDistance = 0.75
	params.Source = "telegram-sticker"
	if len(params.Tags) == 0 {
		params.Tags = nil
	}
	return params
}

func quantizeEmotionPalette(value float64) float64 {
	value = clamp01(value)
	return float64(int(value*4+0.5)) / 4
}

func clamp01(value float64) float64 {
	if value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}
