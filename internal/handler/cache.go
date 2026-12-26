package handler

import (
	"fmt"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

type tgMsg struct {
	User string
	Time time.Time
	Msg  string
}

type chatCache struct {
	chatCache map[string][]tgMsg
	chatLock  sync.Mutex // 大粒度的锁目前没问题
}

func NewChatCache() *chatCache {
	return &chatCache{
		chatCache: make(map[string][]tgMsg),
	}
}

func (c *chatCache) AddMsg(group string, user string, msg string) {
	c.chatLock.Lock()
	defer c.chatLock.Unlock()
	log.Info().Str("group", group).Str("user", user).Str("msgs", msg).Msg("收到一个群消息")
	c.chatCache[group] = append(c.chatCache[group], tgMsg{user, time.Now(), msg})
	if len(c.chatCache[group]) > 30 {
		c.chatCache[group] = c.chatCache[group][len(c.chatCache[group])-30:]
	}
}

func (c *chatCache) GetChatMsgAndClean(group string) (string, string, string, int) {
	c.chatLock.Lock()
	defer c.chatLock.Unlock()
	msgs, ok := c.chatCache[group]
	if !ok {
		return "空", "空", "空", 0
	}
	l := len(msgs)
	just_now := ""
	longTimeAgo := ""
	oneDayAgo := ""
	for _, m := range msgs {
		age := time.Since(m.Time)
		switch {
		case age <= 20*time.Minute:
			just_now += formatChatMsg(m)
		case age <= 2*time.Hour:
			longTimeAgo += formatChatMsg(m)
		case age <= 24*time.Hour:
			oneDayAgo += formatChatMsg(m)
		}
	}
	just_now = trimChatMsgSuffix(just_now)
	longTimeAgo = trimChatMsgSuffix(longTimeAgo)
	oneDayAgo = trimChatMsgSuffix(oneDayAgo)

	just_now = emptyChatMsgPlaceholder(just_now)
	longTimeAgo = emptyChatMsgPlaceholder(longTimeAgo)
	oneDayAgo = emptyChatMsgPlaceholder(oneDayAgo)
	log.Info().Str("更早消息", oneDayAgo).Str("历史消息", longTimeAgo).Str("最近消息", just_now).Msg("读取历史信息")
	c.chatCache[group] = []tgMsg{}
	return just_now, longTimeAgo, oneDayAgo, l
}

func formatChatMsg(msg tgMsg) string {
	text := msg.Msg
	if text == "" {
		text = "空"
	}
	return fmt.Sprintf("%s说: %s||", msg.User, text)
}

func trimChatMsgSuffix(msg string) string {
	if len(msg) > 2 {
		return msg[:len(msg)-2]
	}
	return ""
}

func emptyChatMsgPlaceholder(msg string) string {
	if msg == "" {
		return "空"
	}
	return msg
}
