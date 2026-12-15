package config

import (
	"fmt"

	"github.com/BurntSushi/toml"
)

// Config holds all application configuration loaded from config.toml.
type Config struct {
	WebHookConfig  WebHookConfig        `toml:"webHookConfig"`
	Log            Log                  `toml:"log"`
	Ytdlp          Ytdlp                `toml:"ytdlp"`
	Ai             Ai                   `toml:"ai"`
	Emotion        EmotionConfig        `toml:"emotion"`
	StickerArchive StickerArchiveConfig `toml:"stickerArchive"`
	Admin          AdminConfig          `toml:"admin"`
	Storage        StorageConfig        `toml:"storage"`
	TencentConfig  TencentConfig        `toml:"tencent"`
}

type AdminConfig struct {
	ChatIDs []int64 `toml:"chatIDs"`
}

type WebHookConfig struct {
	Token    string `json:"token" toml:"token"`     // default env: TOKEN
	Address  string `json:"address" toml:"address"` // default env: WEBHOOK_ADDRESS
	Domain   string `json:"domain" toml:"domain"`   // default env: WEBHOOK_DOMAIN
	Secret   string `json:"secret" toml:"secret"`   // default env: WEBHOOK_SECRET
	CertFile string `json:"certFile" toml:"certFile"`
	KeyFile  string `json:"keyFile" toml:"keyFile"`
}

type TencentConfig struct {
	SecretID  string `json:"secretID" toml:"secretID"`
	SecretKey string `json:"secretKey" toml:"secretKey"`
}

type Log struct {
	TimeFormat string `json:"timeFormat" toml:"timeFormat"`
	Path       string `json:"path" toml:"path"`
	Level      int    `json:"level" toml:"level"`
}

type Ytdlp struct {
	Enable bool   `json:"enable" tomel:"enable"`
	Path   string `json:"path" toml:"path"`
}

type EmotionConfig struct {
	Enable       bool   `json:"enable" toml:"enable"`
	APIBaseURL   string `json:"apiBaseUrl" toml:"apiBaseUrl"`
	APIKey       string `json:"apiKey" toml:"apiKey"`
	APIToken     string `json:"apiToken" toml:"apiToken"`
	UploadedFile string `json:"uploadedFile" toml:"uploadedFile"`
}

type StickerArchiveConfig struct {
	Enable    bool   `json:"enable" toml:"enable"`
	Directory string `json:"directory" toml:"directory"`
}

type Ai struct {
	Enable                bool   `json:"enable" tomel:"enable"`
	GeminiKey             string `json:"geminiKey" toml:"geminiKey"`
	GeminiModel           string `json:"geminiModel" toml:"geminiModel"`
	OpenAiKey             string `json:"openaiKey" toml:"openaiKey"`
	OpenAiModel           string `json:"openaiModel" toml:"openaiModel"`
	OpenAiBaseUrl         string `json:"openaiBaseUrl" toml:"openaiBaseUrl"`
	OpenAIModerationKey   string `json:"openaiModerationKey" toml:"openaiModerationKey"`
	FallbackOpenAiKey     string `json:"fallbackOpenaiKey" toml:"fallbackOpenaiKey"`
	FallbackOpenAiModel   string `json:"fallbackOpenaiModel" toml:"fallbackOpenAiModel"`
	FallbackOpenAiBaseUrl string `json:"fallbackOpenaiBaseUrl" toml:"fallbackOpenAiBaseUrl"`
}

// StorageConfig storage config
type StorageConfig struct {
	Enable   bool         `json:"enable" tomel:"enable"`
	Provider string       `mapstructure:"provider" yaml:"provider" toml:"provider"` // 存储类型
	SqlDB    *SqlDBConfig `mapstructure:"sqlite" yaml:"sqlite" toml:"sqlite"`       // sqlDB 配置
}

// SqlDBConfig SqlDB config
type SqlDBConfig struct {
	Path       string `mapstructure:"path" yaml:"path" toml:"path"` // 存储路径 (for sqlite)
	Name       string `mapstructure:"name" yaml:"name" toml:"name"` // 数据库名称 (for sqlite)
	Quotations string `mapstructure:"quotations" yaml:"quotations" toml:"quotations"`
	// MySQL specific configurations
	Host     string `mapstructure:"host" yaml:"host" toml:"host"`
	Port     string `mapstructure:"port" yaml:"port" toml:"port"`
	User     string `mapstructure:"user" yaml:"user" toml:"user"`
	Password string `mapstructure:"password" yaml:"password" toml:"password"`
	DBName   string `mapstructure:"dbname" yaml:"dbname" toml:"dbname"`
	Charset  string `mapstructure:"charset" yaml:"charset" toml:"charset"`
}

// Load reads and parses the TOML config file at path.
func Load(path string) (*Config, error) {
	cfg := new(Config)
	if _, err := toml.DecodeFile(path, cfg); err != nil {
		return nil, fmt.Errorf("load config %s: %w", path, err)
	}
	return cfg, nil
}
