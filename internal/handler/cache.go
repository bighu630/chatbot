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

func (c *chatCache) GetChatMsgAndClean(group string) (string, string, int) {
	c.chatLock.Lock()
	defer c.chatLock.Unlock()
	msgs, ok := c.chatCache[group]
	if !ok {
		return "", "", 0
	}
	l := len(msgs)
	just_now := ""
	longTimeAgo := ""
	i := 0
	for ; i < len(msgs); i++ {
		if time.Since(msgs[i].Time) > 20*time.Minute {
			break
		}
		just_now += fmt.Sprintf("%s说: %s||", msgs[i].User, msgs[i].Msg)
	}
	if len(just_now) > 2 {
		just_now = just_now[:len(just_now)-2]
	}

	for ; i < len(msgs); i++ {
		if time.Since(msgs[i].Time) > 2*time.Hour {
			break
		}
		longTimeAgo += fmt.Sprintf("%s说: %s||", msgs[i].User, msgs[i].Msg)
	}
	if len(longTimeAgo) > 2 {
		longTimeAgo = just_now[:len(longTimeAgo)-2]
	}
	log.Info().Str("历史消息", longTimeAgo).Str("最近消息", just_now).Msg("读取历史信息")
	c.chatCache[group] = []tgMsg{}
	return just_now, longTimeAgo, l
}
