# 摘星

一个基于 Telegram 的群聊机器人项目。

当前最重要的能力是 `chat`:
- 在群聊中和群友对话
- 结合最近群消息形成短上下文
- 以更像普通群友的方式回复

除聊天外，项目还包含：
- YouTube Music 链接下载
- 语录功能
- 入群验证
- 反馈转管理员
- 定时任务框架

## 当前状态

代码当前的实际行为和旧 README 有一些差异，以下说明以仓库里的实现为准。

- 聊天入口已经接入，主逻辑位于 `internal/handler/chat.go`
- AI provider 抽象存在，当前聊天实现实际走 OpenAI client
- 图片消息支持先做图像描述，再并入聊天输入
- Telegram 接入默认使用 webhook

## 核心功能

### 1. 群聊 AI 对话

支持以下触发方式：
- 私聊 bot
- 群聊中发送 `/chat <消息>`
- 在群里直接回复 bot 的消息
- 在群里以 `@bot` 开头提及 bot
- 极低概率随机插话

群管理员或机器人管理员可以用 `/activity 0-10` 设置当前群随机插话活跃度；也支持 `/setactivity 0-10`。`0` 表示关闭随机插话，`10` 表示基础概率放大 10 倍。

群聊普通消息在未触发聊天时会先进入短期缓存；一旦触发聊天，bot 会把最近一批群消息拼成上下文，连同新消息一起发给 AI。表情贴纸发送对所有群统一处理，不再区分 NSFW 模式，也不再提供 `/nsfw` 命令。

### 2. 图片辅助聊天

如果当前消息或被回复消息里包含图片，程序会先调用 Gemini 做图片描述，再把描述文本附加到聊天输入中，帮助 AI 理解图片内容。

### 3. YouTube Music 下载

启用后，bot 会识别消息中的 YouTube Music 链接并尝试下载音频。

### 4. 语录与互动

项目包含群互动与语录相关能力，主要代码在 `internal/handler/quotation`。

### 5. 反馈

用户可以通过 `/feedback <内容>` 提交反馈。

bot 会将反馈分两条消息发送给管理员：
- 第一条是带分隔符的来源信息
- 第二条是用户反馈原文，便于管理员直接复制

## 运行方式

### 环境要求

- Go 1.24.5 或更高
- 一个 Telegram Bot Token
- 可被 Telegram 访问到的 HTTPS webhook 地址
- 已配置的 AI 服务

### 1. 准备配置

复制配置文件：

```bash
cp "config copy.toml" config.toml
```

按需填写：
- `webHookConfig.token`
- `webHookConfig.address`
- `webHookConfig.domain`
- `webHookConfig.secret`
- `ai.*`
- `storage.*`

如果不想把 token 写进文件，也可以通过环境变量提供：
- `TOKEN`
- `WEBHOOK_ADDRESS`
- `WEBHOOK_DOMAIN`
- `WEBHOOK_SECRET`

### 2. 构建

```bash
make
```

或构建所有可执行程序：

```bash
make all
```

### 3. 启动

```bash
go run ./cmd/bot -config ./config.toml
```

## 配置说明

### `webHookConfig`

- `token`: Telegram bot token
- `address`: 本地 webhook 监听地址，例如 `:8080`
- `domain`: Telegram 可访问到的 HTTPS 域名
- `secret`: webhook secret，可留空自动生成
- `certFile` / `keyFile`: 直连 HTTPS 时使用

### `ai`

- `enable`: 是否启用聊天能力
- `openaiKey`: OpenAI 或兼容接口的 API Key
- `openaiModel`: 聊天模型名
- `openaiBaseUrl`: 兼容接口地址
- `fallbackOpenaiKey` / `fallbackOpenaiModel` / `fallbackOpenaiBaseUrl`: 付费兜底模型配置；免费模型额度或限流时自动切换
- `geminiKey`: 用于图片理解
- `geminiModel`: Gemini 模型名

说明：
- 当前聊天主链路会初始化 OpenAI client
- 如果配置了 `geminiKey`，图片会额外走 Gemini 做描述
- 随机插话基础概率是 0.003，每个群可在 `./data/group_reply_trigger.json` 里按 chat id 配置 0-10 倍率；0 表示该群绝不随机插话，10 表示概率放大 10 倍
- 每个群的表情 NSFW 模式保存在 `./data/group_emotion_nsfw.json`；默认值是 `0`，也就是只搜正常图

`./data/group_reply_trigger.json` 示例：

```json
{
  "default": 1,
  "groups": {
    "-1001234567890": 0,
    "-1009876543210": 10
  }
}
```

也可以只写群 ID 到倍率的简单映射：

```json
{
  "-1001234567890": 0,
  "-1009876543210": 10
}
```

### `emotion`

- `enable`: 是否启用群聊贴纸采集上传
- `apiBaseUrl`: emotion API 地址，默认 `https://sticker-emotion-api.bighunb666.workers.dev`
- `apiKey`: 旧服务字段，Worker 模式不使用
- `apiToken`: Worker Bearer token；不要提交到 Git，生产配置应从私密环境变量或部署 secret 注入
- `uploadedFile`: 本地 NSFW 拒绝缓存文件路径（按 `file_unique_id` 和内容 SHA-256 记住被拒绝的贴纸，避免重复调用 OpenAI Moderation）；历史 processed 记录不会拦截上传

启用 `[emotion]` 后，群聊收到的贴纸会立即进入上传流程：先用 `ai.openaiModerationKey` 调 OpenAI `omni-moderation-latest` 对静态图或动图多帧接触表做 NSFW 审核，审核拒绝的贴纸直接跳过、不会请求 Worker，并写入本地 NSFW 缓存，后续相同 `file_unique_id` 或相同内容哈希不再调用审核接口；非 NSFW 贴纸逐张上传到 Worker 并自动评分，内容去重完全由 Worker 按 SHA-256 处理。群聊回复会按六维 palette 分数查询近邻，结果优先用 Telegram `file_id` 发送，缺少该 ID 时由 bot 使用 Bearer token 下载图片再上传到 Telegram。静态贴纸按原格式上传；动图保留原文件并提取 2–5 帧 JPEG 供评分，抽帧、NSFW 审核或 Worker 请求失败时会重试。所有群统一按安全模式处理，不再区分 NSFW 模式。

**启动前需设置：** `emotion.enable = true`、有效的 Worker token 写入 `emotion.apiToken`，并配置 `ai.openaiModerationKey` 用于上传前 NSFW 过滤。当前样例默认关闭且 token 留空。

### `stickerArchive`

- `enable`: 是否把机器人收到的 Telegram 贴纸归档到本地；默认关闭
- `directory`: 归档目录，默认 `./data/stickers`

贴纸以 Telegram `file_unique_id` 去重，每个唯一贴纸存一份原始文件和 `metadata.json`。元数据保留 `file_id`、`file_unique_id`、贴纸格式/尺寸/emoji/贴纸集名称，以及首次收到的 chat、message、sender 信息。`file_id` 可用于机器人后续复用；`file_unique_id` 是跨消息稳定去重键。

目录结构示例：

```text
data/stickers/
  <file_unique_id>/
    sticker.webp  # 也可能是 .tgs 或 .webm，保存原始 Telegram 文件
    metadata.json
```

当归档启用时，Telegram Bot API 的 `getFile` 和文件下载链接会用到 bot token；程序不会把 token 写入元数据。

### `admin`

- `chatIDs`: 接收用户反馈的管理员 chat id 列表

### `storage`

支持：
- `sqlite`
- `mysql`

聊天记录会持久化到数据库中，用于恢复部分上下文。

## 项目结构

```text
cmd/
  bot/                Telegram bot 入口
internal/
  app/                应用装配
  ai/                 AI provider 抽象与实现
  bot/                Telegram webhook / polling 接入
  handler/            消息处理逻辑
  scheduler/          定时任务
  storage/            数据库与 repo
pkg/
  config/             配置加载
  logger/             日志初始化
  util/               下载等通用工具
```

## 聊天链路

主要流程：

1. `cmd/bot/main.go` 读取配置并启动应用
2. `internal/app/app.go` 装配 handler、存储、调度器和 webhook
3. `internal/handler/chat.go` 判断消息是否触发聊天
4. 触发后拼接群聊上下文、图片描述和用户输入
5. 调用 AI provider
6. 将 AI 回复拆分后发送回 Telegram

## 已知事实

- README 以当前代码为准，不再沿用旧描述
- 默认启动路径是 webhook，不是 polling
- 群聊上下文目前是内存短缓存，不是完整会话编排
- AI 行为风格主要由 `internal/handler/chat.go` 中的 prompt 控制

## 开发建议

如果后续主要维护 `chat`，优先关注这些位置：
- `internal/handler/chat.go`
- `internal/handler/cache.go`
- `internal/handler/update/update.go`
- `internal/ai/openai/client.go`
- `internal/app/app.go`

## 备注

初始化维护说明见 `docs/INIT.md`。
