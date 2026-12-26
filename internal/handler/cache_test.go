package handler

import (
	"testing"
	"time"
)

func TestChatCacheThreePeriods(t *testing.T) {
	c := NewChatCache()
	now := time.Now()
	c.chatCache["g"] = []tgMsg{
		{User: "old", Time: now.Add(-25 * time.Hour), Msg: "too old"},
		{User: "day", Time: now.Add(-5 * time.Hour), Msg: "m1"},
		{User: "hist", Time: now.Add(-1 * time.Hour), Msg: ""},
		{User: "now", Time: now.Add(-5 * time.Minute), Msg: "m3"},
	}

	justNow, longTimeAgo, oneDayAgo, total := c.GetChatMsgAndClean("g")
	if total != 4 {
		t.Fatalf("total = %d, want 4", total)
	}
	if justNow != "now说: m3" {
		t.Fatalf("justNow = %q", justNow)
	}
	if longTimeAgo != "hist说: 空" {
		t.Fatalf("longTimeAgo = %q", longTimeAgo)
	}
	if oneDayAgo != "day说: m1" {
		t.Fatalf("oneDayAgo = %q", oneDayAgo)
	}
}

func TestChatCacheEmptyReturnsPlaceholder(t *testing.T) {
	c := NewChatCache()
	justNow, longTimeAgo, oneDayAgo, total := c.GetChatMsgAndClean("missing")
	if justNow != "空" || longTimeAgo != "空" || oneDayAgo != "空" || total != 0 {
		t.Fatalf("got %q, %q, %q, %d", justNow, longTimeAgo, oneDayAgo, total)
	}
}
