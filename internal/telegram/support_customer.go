package telegram

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/dunea/dujiao-next-telegram-bot/internal/dujiao"
	"github.com/dunea/dujiao-next-telegram-bot/internal/support"
	tgbot "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

// 主站故障只影响身份展示，用独立的短超时限制转发前的等待时间。
func (a *App) lookupSupportCustomer(ctx context.Context, id int64) (dujiao.SupportCustomer, error) {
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
	return result, err
}

// 摘要随客服模式续期写入，失败时短暂退避，避免连发图片反复等待主站。
func (a *App) refreshSupportSummary(ctx context.Context, mode *support.Record) {
	if time.Now().Unix() < mode.StoreRefreshAfter {
		return
	}
	info, err := a.lookupSupportCustomer(ctx, mode.UserID)
	ttl := 2 * time.Minute
	if err != nil {
		ttl = 15 * time.Second
	}
	mode.StoreUserID, mode.StoreStatus = info.UserID, info.Status
	mode.StoreRefreshAfter = time.Now().Add(ttl).Unix()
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

func supportCustomerKeyboard(locale string, user *models.User, mode support.Record) models.InlineKeyboardMarkup {
	name := supportField(user.FirstName+" "+user.LastName, 20)
	if name == "" {
		name = tr(locale, "客户", "客戶", "Customer")
	}
	handle := tr(locale, "未设置用户名", "未設定使用者名稱", "No username")
	actions := []models.InlineKeyboardButton{{Text: tr(locale, "查看客户", "查看客戶", "View customer"), CallbackData: "cs:customer"}}
	if supportUsername(user.Username) {
		handle = "@" + user.Username
		if link := orderSupportTarget(handle, ""); link.URL != "" {
			actions = append(actions, models.InlineKeyboardButton{Text: tr(locale, "TG 主页", "TG 主頁", "TG profile"), URL: link.URL + "?profile"})
		}
	}
	rows := [][]models.InlineKeyboardButton{
		{{Text: "👤 " + name + " · " + handle, CallbackData: "cs:noop"}},
		{{Text: fmt.Sprintf("TG #%d · %s", mode.UserID, supportStoreLabel(locale, mode.StoreStatus, mode.StoreUserID)), CallbackData: "cs:noop"}},
	}
	if mode.OrderID > 0 {
		rows = append(rows, []models.InlineKeyboardButton{{Text: fmt.Sprintf(tr(locale, "订单 #%d", "訂單 #%d", "Order #%d"), mode.OrderID), CallbackData: "cs:noop"}})
	}
	return models.InlineKeyboardMarkup{InlineKeyboard: append(rows, actions)}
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
		info, _ := a.lookupSupportCustomer(ctx, route.UserID)
		text = fmt.Sprintf("TG #%d\n%s", route.UserID, supportStoreLabel(locale, info.Status, info.UserID))
		if info.UserID > 0 {
			if info.Status == "active" {
				text += tr(locale, "（正常）", "（正常）", " (active)")
			}
			if name := supportField(info.DisplayName, 32); name != "" {
				text += "\n" + tr(locale, "商城昵称：", "商城暱稱：", "Store name: ") + name
			}
			email := supportField(info.MaskedEmail, 52)
			if email == "" {
				email = tr(locale, "未绑定真实邮箱", "未綁定真實信箱", "No email linked")
			}
			text += "\n" + tr(locale, "邮箱：", "信箱：", "Email: ") + email
		}
	}
	if _, err := a.bot.AnswerCallbackQuery(ctx, &tgbot.AnswerCallbackQueryParams{CallbackQueryID: q.ID, ShowAlert: true, Text: truncate(text, 200)}); err != nil {
		a.logger.Warn("support customer alert failed")
	}
}
