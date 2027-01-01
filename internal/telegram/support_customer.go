package telegram

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dunea/dujiao-next-telegram-bot/internal/dujiao"
	"github.com/dunea/dujiao-next-telegram-bot/internal/support"
	tgbot "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

// 主站和 Telegram 分别限制查询耗时，任何一方失败仍可显示另一方的资料。
func (a *App) lookupSupportCustomer(ctx context.Context, id int64) dujiao.SupportCustomer {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()
	result, err := a.api.SupportCustomer(ctx, id)
	if err != nil {
		var apiErr *dujiao.APIError
		var code int
		var requestID string
		if errors.As(err, &apiErr) {
			code, requestID = apiErr.HTTPStatus, apiErr.RequestID
		}
		a.logger.Warn("support identity unavailable", "request_id", requestID, "http_status", code, "timeout", errors.Is(err, context.DeadlineExceeded), "elapsed_ms", time.Since(start).Milliseconds())
	}
	return result
}

func (a *App) supportTelegramProfile(ctx context.Context, id int64) *models.ChatFullInfo {
	ctx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()
	profile, err := a.bot.GetChat(ctx, &tgbot.GetChatParams{ChatID: id})
	if err != nil || profile == nil || profile.ID != id || profile.Type != models.ChatTypePrivate {
		return nil
	}
	return profile
}

// 用户可自行编辑昵称。清理换行和方向控制字符，避免伪造相邻身份字段。
func supportField(value string, limit int) string {
	value = strings.Join(strings.Fields(value), " ")
	return truncate(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, value), limit)
}

func supportStoreLabel(locale, status string, id uint) string {
	switch status {
	case "active", "disabled":
		label := fmt.Sprintf(tr(locale, "商城 #%d", "商城 #%d", "Store #%d"), id)
		if status == "disabled" {
			label += tr(locale, "（已禁用）", "（已停用）", " (disabled)")
		}
		return label
	case "unbound":
		return tr(locale, "未关联商城账号", "未關聯商城帳號", "No linked account")
	default:
		return tr(locale, "商城信息暂不可用", "商城資訊暫不可用", "Store unavailable")
	}
}

func supportNameKeyboard(locale string, user *models.User) models.InlineKeyboardMarkup {
	name := supportField(user.FirstName+" "+user.LastName, 16)
	if name == "" {
		name = tr(locale, "客户", "客戶", "Customer")
	}
	button := models.InlineKeyboardButton{
		Text:         "👤 " + name,
		CallbackData: "cs:customer",
	}
	return models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{{button}}}
}

func supportCustomerKeyboard(locale string, user *models.User) models.InlineKeyboardMarkup {
	keyboard := supportNameKeyboard(locale, user)
	url := ""
	if supportUsername(user.Username) {
		url = orderSupportTarget("@"+user.Username, "").URL
	}
	if url == "" {
		url = fmt.Sprintf("tg://user?id=%d", user.ID)
	}
	keyboard.InlineKeyboard[0] = append(keyboard.InlineKeyboard[0], models.InlineKeyboardButton{
		Text: "💬 " + tr(locale, "私聊", "私聊", "Chat"),
		URL:  url,
	})
	return keyboard
}

// 仅在 Telegram 明确拒绝按钮时去掉链接重发，超时等结果不明的请求不能重发。
func supportLinkRejected(err error) bool {
	if !errors.Is(err, tgbot.ErrorBadRequest) {
		return false
	}
	reason := strings.ToUpper(err.Error())
	return strings.Contains(reason, "BUTTON_USER_PRIVACY_RESTRICTED") ||
		strings.Contains(reason, "BUTTON_USER_INVALID") ||
		strings.Contains(reason, "USER_ID_INVALID") ||
		strings.Contains(reason, "BUTTON_URL_INVALID") ||
		strings.Contains(reason, "INLINE KEYBOARD BUTTON")
}

func supportCustomerAlert(locale string, route support.Record, profile *models.ChatFullInfo, info dujiao.SupportCustomer) string {
	status := supportStoreLabel(locale, info.Status, info.UserID)
	if info.Status == "active" {
		status += tr(locale, "（正常）", "（正常）", " (active)")
	}
	text := fmt.Sprintf("TG #%d\n%s", route.UserID, status)
	if route.OrderID > 0 {
		text += fmt.Sprintf(tr(locale, "\n订单 #%d", "\n訂單 #%d", "\nOrder #%d"), route.OrderID)
	}
	handle := tr(locale, "TG 资料暂不可用", "TG 資料暫不可用", "TG profile unavailable")
	var name string
	if profile != nil {
		name = supportField(profile.FirstName+" "+profile.LastName, 24)
		handle = tr(locale, "未设置用户名", "未設定使用者名稱", "No username")
		if supportUsername(profile.Username) {
			handle = "@" + profile.Username
		}
	}
	var details string
	if info.UserID > 0 {
		email := supportField(info.MaskedEmail, 52)
		if email == "" {
			email = tr(locale, "未绑定真实邮箱", "未綁定真實信箱", "No email linked")
		}
		details = "\n" + tr(locale, "邮箱：", "信箱：", "Email: ") + email
		if nickname := supportField(info.DisplayName, 24); nickname != "" {
			details += "\n" + tr(locale, "商城昵称：", "商城暱稱：", "Store name: ") + nickname
		}
	}
	// 弹窗上限 200 字符。优先保留数字 ID、状态、订单和用户名，长昵称让出空间。
	const limit = 200
	room := limit - utf8.RuneCountInString(text+"\n"+handle+details+" · ")
	if name != "" && room > 1 {
		handle = truncate(name, room) + " · " + handle
	}
	return truncate(text+"\n"+handle+details, limit)
}

// 仅信任指定群的有效消息路由。详情不写到群里，也不依赖可能过时的会话摘要。
func (a *App) showSupportCustomer(ctx context.Context, q *models.CallbackQuery, m *models.Message) {
	if a.support == nil || m.Chat.ID != a.support.groupID || q.From.IsBot || !a.support.staff[q.From.ID] {
		_, _ = a.bot.AnswerCallbackQuery(ctx, &tgbot.AnswerCallbackQueryParams{CallbackQueryID: q.ID})
		return
	}
	locale := a.sessions.Get(q.From.ID).Locale
	route, found, err := a.support.store.Get(ctx, support.RouteKey(m.Chat.ID, m.ID))
	text := tr(locale, "客户映射不可用或已过期。", "客戶對應不可用或已過期。", "Customer route unavailable or expired.")
	if err == nil && found && route.Kind == "route" {
		var profile *models.ChatFullInfo
		var wg sync.WaitGroup
		wg.Go(func() { profile = a.supportTelegramProfile(ctx, route.UserID) })
		info := a.lookupSupportCustomer(ctx, route.UserID)
		wg.Wait()
		text = supportCustomerAlert(locale, route, profile, info)
	}
	if _, err := a.bot.AnswerCallbackQuery(ctx, &tgbot.AnswerCallbackQueryParams{CallbackQueryID: q.ID, ShowAlert: true, Text: text}); err != nil {
		a.logger.Warn("support customer alert failed")
	}
}
