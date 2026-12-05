package util

import (
	"strconv"

	"github.com/PaulSonOfLars/gotgbot/v2/ext"
)

func GetUserName(ctx *ext.Context) string {
	userName := ctx.EffectiveSender.Name()
	if userName == "" {
		userName = ctx.EffectiveSender.Username()
	}
	if userName == "" {
		userName = strconv.Itoa(int(ctx.EffectiveSender.Id()))
	}
	return userName
}
