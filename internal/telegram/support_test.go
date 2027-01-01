package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dunea/dujiao-next-telegram-bot/internal/dujiao"
	"github.com/dunea/dujiao-next-telegram-bot/internal/session"
	"github.com/dunea/dujiao-next-telegram-bot/internal/support"
	"github.com/go-telegram/bot/models"
)

type supportCopy struct {
	to, from       int64
	source, result int
	markup         string
}
type supportFixture struct {
	mu               sync.Mutex
	copies           []supportCopy
	methods          []string
	texts            []string
	id               int
	copyCode         int
	rejectUserLink   bool
	drop             bool
	orders           []string
	identities       []string
	identityResponse string
	profiles         []string
	profileResponse  string
	answers          []string
	alerts           []string
	markups          []string
}

func newSupportFixture(t *testing.T) (*App, *supportFixture) {
	t.Helper()
	f := &supportFixture{id: 1000}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/channel/identities/telegram/support" {
			var payload map[string]string
			if r.Method != "POST" || r.Header.Get("Dujiao-Next-Channel-Signature") == "" || json.NewDecoder(r.Body).Decode(&payload) != nil || len(payload) != 1 || payload["channel_user_id"] == "" {
				t.Error("unexpected support request")
			}
			f.mu.Lock()
			f.identities = append(f.identities, payload["channel_user_id"])
			response := f.identityResponse
			f.mu.Unlock()
			if response == "timeout" {
				select {
				case <-r.Context().Done():
				case <-time.After(2 * time.Second):
				}
				return
			}
			if response == "" {
				response = `{"bound":false}`
			}
			fmt.Fprintf(w, `{"status_code":0,"data":%s}`, response)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/channel/orders/") {
			f.mu.Lock()
			f.orders = append(f.orders, r.URL.RequestURI())
			f.mu.Unlock()
			if r.URL.Query().Get("channel_user_id") != "42" || !strings.HasSuffix(r.URL.Path, "/7") {
				w.WriteHeader(404)
				fmt.Fprint(w, `{"status_code":404,"error_code":"order_not_found"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status_code": 0, "data": dujiao.OrderDetail{OrderID: 7, OrderNo: "SYNTHETIC-7", Status: "completed"}})
			return
		}
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if method == "getMe" {
			fmt.Fprint(w, `{"ok":true,"result":{"id":999,"is_bot":true,"first_name":"Test"}}`)
			return
		}
		_ = r.ParseMultipartForm(1 << 20)
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.id++
		f.methods = append(f.methods, method)
		if f.rejectUserLink && strings.Contains(r.FormValue("reply_markup"), "tg://user?id=") {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"Bad Request: BUTTON_USER_PRIVACY_RESTRICTED"}`)
			return
		}
		switch method {
		case "getChat":
			id := r.FormValue("chat_id")
			f.profiles = append(f.profiles, id)
			response := f.profileResponse
			if response == "" {
				response = fmt.Sprintf(`{"id":%s,"type":"private","first_name":"Alex","last_name":"Chen"}`, id)
			}
			fmt.Fprintf(w, `{"ok":true,"result":%s}`, response)
		case "copyMessage":
			to, _ := strconv.ParseInt(r.FormValue("chat_id"), 10, 64)
			from, _ := strconv.ParseInt(r.FormValue("from_chat_id"), 10, 64)
			mid, _ := strconv.Atoi(r.FormValue("message_id"))
			f.copies = append(f.copies, supportCopy{to, from, mid, f.id, r.FormValue("reply_markup")})
			if f.drop {
				c, _, e := w.(http.Hijacker).Hijack()
				if e != nil {
					t.Error(e)
				} else {
					_ = c.Close()
				}
				return
			}
			if f.copyCode != 0 {
				w.WriteHeader(f.copyCode)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": f.copyCode, "description": "synthetic send failed"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]int{"message_id": f.id}})
		case "sendMessage", "editMessageText":
			f.texts = append(f.texts, r.FormValue("text"))
			f.markups = append(f.markups, r.FormValue("reply_markup"))
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": f.id, "chat": map[string]any{"id": 42, "type": "private"}}})
		case "answerCallbackQuery":
			f.answers = append(f.answers, r.FormValue("text"))
			if r.FormValue("show_alert") == "true" {
				f.alerts = append(f.alerts, r.FormValue("text"))
			}
			fmt.Fprint(w, `{"ok":true,"result":true}`)
		default:
			t.Errorf("unexpected Telegram method %s", method)
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(server.Close)
	api, err := dujiao.NewClient(server.URL, "synthetic-key", "synthetic-secret", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	a, err := New("999:synthetic", api, dujiao.BotConfig{Enabled: true}, "en-US", time.Second, server.URL, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err = a.ConfigureSupport(-100, []int64{900}); err != nil {
		t.Fatal(err)
	}
	return a, f
}
func supportMessageFixture(userID, chatID int64, id int, text string) *models.Message {
	return &models.Message{ID: id, From: &models.User{ID: userID}, Chat: models.Chat{ID: chatID}, Text: text}
}
func TestHumanSupportMultipleCustomersMediaAndRepliesAfterExit(t *testing.T) {
	a, f := newSupportFixture(t)
	ctx := context.Background()
	a.openSupport(ctx, 42, &models.User{ID: 42}, 0)
	a.openSupport(ctx, 43, &models.User{ID: 43}, 0)
	one := supportMessageFixture(42, 42, 11, "")
	one.Photo = []models.PhotoSize{{FileID: "synthetic-photo"}}
	two := supportMessageFixture(43, 43, 12, "")
	two.Document = &models.Document{FileID: "synthetic-file"}
	if !a.handleSupportMessage(ctx, one) || !a.handleSupportMessage(ctx, two) {
		t.Fatal("media not handled")
	}
	f.mu.Lock()
	copies := append([]supportCopy(nil), f.copies...)
	f.mu.Unlock()
	if len(copies) != 2 || copies[0].to != -100 || copies[0].from != 42 || copies[1].from != 43 {
		t.Fatal("customer routing", copies)
	}
	for _, copy := range copies {
		assertSupportButtons(t, copy.markup, "👤 Customer", "💬 Chat", fmt.Sprintf("tg://user?id=%d", copy.from))
		a.handleCallback(ctx, supportClick(900, -100, copy.result))
	}
	f.mu.Lock()
	if strings.Join(f.identities, ",") != "42,43" || strings.Join(f.profiles, ",") != "42,43" {
		t.Error("same name must resolve by the copied message route", f.identities, f.profiles)
	}
	f.mu.Unlock()
	if err := a.stopSupport(ctx, 42); err != nil {
		t.Fatal(err)
	}
	reply := supportMessageFixture(900, -100, 21, "answer")
	reply.ReplyToMessage = &models.Message{ID: copies[0].result}
	a.handleSupportMessage(ctx, reply)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.copies) != 3 || f.copies[2].to != 42 || f.copies[2].from != -100 {
		t.Fatal("reply after mode exit routed incorrectly", f.copies)
	}
}
func TestHumanSupportRejectsUntrustedStaffAndMissingRoutes(t *testing.T) {
	a, f := newSupportFixture(t)
	ctx := context.Background()
	a.openSupport(ctx, 42, &models.User{ID: 42}, 0)
	a.handleSupportMessage(ctx, supportMessageFixture(42, 42, 10, "question"))
	f.mu.Lock()
	id := f.copies[0].result
	f.mu.Unlock()
	for _, m := range []*models.Message{
		supportMessageFixture(901, -100, 20, "unauthorized"), supportMessageFixture(900, -101, 21, "wrong group"), supportMessageFixture(900, -100, 22, "missing route"),
	} {
		m.ReplyToMessage = &models.Message{ID: id + 1}
		a.handleSupportMessage(ctx, m)
	}
	anonymous := supportMessageFixture(900, -100, 23, "anonymous")
	anonymous.SenderChat = &models.Chat{ID: -100}
	anonymous.ReplyToMessage = &models.Message{ID: id}
	a.handleSupportMessage(ctx, anonymous)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.copies) != 1 {
		t.Fatal("untrusted staff forwarded", f.copies)
	}
}
func TestHumanSupportDuplicateAndUnknownSendsAreNotRepeated(t *testing.T) {
	for _, drop := range []bool{false, true} {
		t.Run(fmt.Sprint(drop), func(t *testing.T) {
			a, f := newSupportFixture(t)
			ctx := context.Background()
			a.openSupport(ctx, 42, &models.User{ID: 42}, 0)
			f.mu.Lock()
			f.drop = drop
			f.mu.Unlock()
			m := supportMessageFixture(42, 42, 10, "question")
			a.handleSupportMessage(ctx, m)
			a.handleSupportMessage(ctx, m)
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.copies) != 1 {
				t.Fatal("duplicate send", f.copies)
			}
			if drop && !strings.Contains(strings.Join(f.texts, "\n"), "could not be confirmed") {
				t.Fatal("unknown result not explained")
			}
		})
	}
}
func TestHumanSupportExplicitSendFailureAllowsDeliberateRetry(t *testing.T) {
	a, f := newSupportFixture(t)
	ctx := context.Background()
	a.openSupport(ctx, 42, &models.User{ID: 42}, 0)
	m := supportMessageFixture(42, 42, 10, "question")
	f.mu.Lock()
	f.copyCode = 403
	f.mu.Unlock()
	a.handleSupportMessage(ctx, m)
	f.mu.Lock()
	f.copyCode = 0
	f.mu.Unlock()
	a.handleSupportMessage(ctx, m)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.copies) != 2 {
		t.Fatal("explicit failure not retryable")
	}
}
func TestHumanSupportEnteringClearsInputButKeepsFinancialProtection(t *testing.T) {
	a, _ := newSupportFixture(t)
	ctx := context.Background()
	a.sessions.Update(42, func(s *session.State) {
		s.Flow = "manual_form"
		s.Purchase = &session.PurchaseDraft{ID: "draft", ExpiresAt: time.Now().Add(time.Hour)}
		s.WithdrawalGuard = &session.WithdrawalGuard{ID: "protected", Status: "unknown"}
	})
	a.openSupport(ctx, 42, &models.User{ID: 42}, 0)
	state := a.sessions.Get(42)
	if state.Purchase != nil || state.Flow != "" || state.WithdrawalGuard == nil {
		t.Fatal("support bypassed guard or retained shopping input")
	}
	if a.handleSupportMessage(ctx, supportMessageFixture(42, 42, 20, "/products")) {
		t.Fatal("navigation was consumed")
	}
	if r, _, err := a.support.store.Get(ctx, support.ModeKey(42)); err != nil || r.Status != "closed" {
		t.Fatal("navigation did not leave support", err)
	}
}
func TestHumanSupportOrderContextChecksOwnership(t *testing.T) {
	a, f := newSupportFixture(t)
	ctx := context.Background()
	a.openSupport(ctx, 43, &models.User{ID: 43}, 7)
	if _, found, _ := a.support.store.Get(ctx, support.ModeKey(43)); found {
		t.Fatal("foreign order activated support")
	}
	a.openSupport(ctx, 42, &models.User{ID: 42}, 7)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.orders) != 2 || !strings.Contains(strings.Join(f.texts, "\n"), "SYNTHETIC-7") {
		t.Fatal("verified order context missing")
	}
}

type failingSupportStore struct {
	delegate support.Store
	all      bool
	routes   bool
}

func (s failingSupportStore) Get(ctx context.Context, key string) (support.Record, bool, error) {
	if s.all {
		return support.Record{}, false, support.ErrUnavailable
	}
	return s.delegate.Get(ctx, key)
}
func (s failingSupportStore) Update(ctx context.Context, key string, fn func(*support.Record) error) (support.Record, error) {
	if s.all || s.routes && strings.HasPrefix(key, "route:") {
		return support.Record{}, support.ErrUnavailable
	}
	return s.delegate.Update(ctx, key, fn)
}
func TestHumanSupportStorageFailureStopsForwardingAndUnmappedSendStaysUnknown(t *testing.T) {
	for _, all := range []bool{true, false} {
		t.Run(fmt.Sprint(all), func(t *testing.T) {
			a, f := newSupportFixture(t)
			ctx := context.Background()
			a.openSupport(ctx, 42, &models.User{ID: 42}, 0)
			a.support.store = failingSupportStore{delegate: a.support.store, all: all, routes: true}
			m := supportMessageFixture(42, 42, 10, "question")
			a.handleSupportMessage(ctx, m)
			a.handleSupportMessage(ctx, m)
			f.mu.Lock()
			defer f.mu.Unlock()
			want := 1
			if all {
				want = 0
			}
			if len(f.copies) != want {
				t.Fatal("storage failure authorized another send", f.copies)
			}
			if !strings.Contains(strings.Join(f.texts, "\n"), "could not be confirmed") {
				t.Fatal("failure missing feedback")
			}
		})
	}
}

func TestHumanSupportOpenAndCloseCallbacksAcknowledgeBeforeWork(t *testing.T) {
	a, f := newSupportFixture(t)
	for _, data := range []string{"cs:open:0", "cs:close"} {
		q := &models.CallbackQuery{ID: "synthetic-" + data, From: models.User{ID: 42}, Data: data, Message: models.MaybeInaccessibleMessage{Message: &models.Message{ID: 10, Chat: models.Chat{ID: 42, Type: models.ChatTypePrivate}}}}
		a.handleCallback(context.Background(), q)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.methods) != 4 || f.methods[0] != "answerCallbackQuery" || f.methods[1] != "sendMessage" || f.methods[2] != "answerCallbackQuery" || f.methods[3] != "sendMessage" {
		t.Fatalf("callbacks were not acknowledged once before work: %#v", f.methods)
	}
}

func assertSupportButtons(t *testing.T, raw, label, chatLabel, url string) {
	t.Helper()
	var keyboard models.InlineKeyboardMarkup
	if err := json.Unmarshal([]byte(raw), &keyboard); err != nil {
		t.Fatal(err)
	}
	rows := keyboard.InlineKeyboard
	want := 2
	if url == "" {
		want = 1
	}
	if len(rows) != 1 || len(rows[0]) != want {
		t.Fatalf("expected one row with %d buttons: %s", want, raw)
	}
	button := rows[0][0]
	if button.Text != label || button.CallbackData != "cs:customer" || button.URL != "" {
		t.Errorf("unexpected support button: %s", raw)
	}
	if url != "" {
		chat := rows[0][1]
		if chat.Text != chatLabel || chat.URL != url || chat.CallbackData != "" {
			t.Errorf("unexpected chat button: %s", raw)
		}
	}
}

func supportClick(staff, group int64, message int) *models.CallbackQuery {
	return &models.CallbackQuery{
		ID: "customer", Data: "cs:customer", From: models.User{ID: staff},
		Message: models.MaybeInaccessibleMessage{Message: &models.Message{ID: message, Chat: models.Chat{ID: group}}},
	}
}

func TestSupportCustomerIdentityAndAccess(t *testing.T) {
	a, f := newSupportFixture(t)
	ctx := context.Background()
	user := &models.User{ID: 42, FirstName: "Alex", LastName: "Chen", Username: "old_username"}
	a.openSupport(ctx, 42, user, 7)
	for i := 1; i <= 2; i++ {
		m := supportMessageFixture(42, 42, i, "help")
		m.From = user
		a.handleSupportMessage(ctx, m)
	}
	f.mu.Lock()
	if len(f.identities) != 0 || len(f.profiles) != 0 || len(f.copies) != 2 || len(f.markups) == 0 {
		f.mu.Unlock()
		t.Fatal("forwarding should not need profile lookups")
	}
	markups := []string{f.markups[0], f.copies[0].markup, f.copies[1].markup}
	mid := f.copies[0].result
	f.identityResponse = `{"bound":true,"user_id":19,"display_name":"Updated","status":"disabled","masked_email":"u***@example.com"}`
	f.profileResponse = `{"id":42,"type":"private","first_name":"Alex","last_name":"Lin","username":"new_user"}`
	f.mu.Unlock()
	for _, markup := range markups {
		assertSupportButtons(t, markup, "👤 Alex Chen", "💬 Chat", "https://t.me/old_username")
	}
	a.handleCallback(ctx, supportClick(901, -100, mid))
	a.handleCallback(ctx, supportClick(900, -101, mid))
	bot := supportClick(900, -100, mid)
	bot.From.IsBot = true
	a.handleCallback(ctx, bot)
	a.handleCallback(ctx, supportClick(900, -100, 99999))
	legacy := supportClick(900, -100, mid)
	legacy.Data = "cs:noop"
	a.handleCallback(ctx, legacy)
	a.handleCallback(ctx, supportClick(900, -100, mid))
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.Join(f.identities, ",") != "42" || strings.Join(f.profiles, ",") != "42" || len(f.alerts) != 2 || !strings.Contains(f.alerts[0], "expired") {
		t.Fatalf("bad route or access: %v %v %v", f.identities, f.profiles, f.alerts)
	}
	if len(f.answers) != 6 || !strings.Contains(f.answers[4], "Reply to this message") {
		t.Fatal("legacy button not acknowledged", f.answers)
	}
	for _, part := range []string{"Alex Lin", "@new_user", "TG #42", "Order #7", "#19", "disabled", "Updated", "u***@example.com"} {
		if !strings.Contains(f.alerts[1], part) {
			t.Errorf("missing live detail %s in %v", part, f.alerts)
		}
		if strings.Contains(strings.Join(f.texts, " "), part) {
			t.Errorf("detail appeared in chat: %q", part)
		}
	}
}

func TestSupportCustomerFallback(t *testing.T) {
	for _, tc := range []struct {
		response string
		want     string
	}{{"timeout", "Store unavailable"}, {`{}`, "Store unavailable"}, {`{"bound":false}`, "No linked account"}} {
		t.Run(tc.response, func(t *testing.T) {
			a, f := newSupportFixture(t)
			ctx := context.Background()
			f.identityResponse = tc.response
			a.openSupport(ctx, 42, &models.User{ID: 42}, 0)
			a.handleSupportMessage(ctx, supportMessageFixture(42, 42, 1, "question"))
			a.handleSupportMessage(ctx, supportMessageFixture(42, 42, 2, "question"))
			f.mu.Lock()
			if len(f.identities) != 0 || len(f.profiles) != 0 || len(f.copies) != 2 {
				f.mu.Unlock()
				t.Fatal("forwarding performed eager lookup or failed")
			}
			id := f.copies[0].result
			f.mu.Unlock()
			a.handleCallback(ctx, supportClick(900, -100, id))
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.alerts) != 1 || !strings.Contains(f.alerts[0], tc.want) || !strings.Contains(f.alerts[0], "No username") || !strings.Contains(f.alerts[0], "TG #42") {
				t.Fatal("wrong store status or TG fallback", f.alerts)
			}
		})
	}
}

func TestSupportCustomerRefreshAndUsernameChange(t *testing.T) {
	a, f := newSupportFixture(t)
	ctx := context.Background()
	a.openSupport(ctx, 42, &models.User{ID: 42}, 0)
	a.handleSupportMessage(ctx, supportMessageFixture(42, 42, 10, "question"))
	f.mu.Lock()
	id := f.copies[0].result
	f.identityResponse = `{"bound":true,"user_id":17,"status":"active"}`
	f.profileResponse = `{"id":42,"type":"private","username":"first_name"}`
	f.mu.Unlock()
	a.handleCallback(ctx, supportClick(900, -100, id))
	f.mu.Lock()
	f.identityResponse = `{"bound":true,"user_id":29,"status":"active"}`
	f.profileResponse = `{"id":42,"type":"private","username":"new_name"}`
	f.mu.Unlock()
	a.handleCallback(ctx, supportClick(900, -100, id))
	f.mu.Lock()
	f.profileResponse = `{"id":43,"type":"private","username":"unrelated"}`
	f.mu.Unlock()
	a.handleCallback(ctx, supportClick(900, -100, id))
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.alerts) != 3 || !strings.Contains(f.alerts[0], "#17 (active)") || !strings.Contains(f.alerts[0], "@first_name") ||
		!strings.Contains(f.alerts[1], "@new_name") || !strings.Contains(f.alerts[1], "#29 (active)") ||
		!strings.Contains(f.alerts[2], "TG profile unavailable") || strings.Contains(f.alerts[2], "unrelated") || !strings.Contains(f.alerts[2], "#29 (active)") {
		t.Fatal("stale or wrong identity", f.alerts)
	}
}

func TestSupportCustomerPrivateLinkRejected(t *testing.T) {
	a, f := newSupportFixture(t)
	ctx := context.Background()
	f.rejectUserLink = true
	a.openSupport(ctx, 42, &models.User{ID: 42}, 7)
	m := supportMessageFixture(42, 42, 10, "help")
	a.handleSupportMessage(ctx, m)
	a.handleSupportMessage(ctx, m)
	f.mu.Lock()
	if len(f.markups) == 0 || len(f.copies) != 1 || strings.Count(strings.Join(f.methods, ","), "copyMessage") != 2 {
		f.mu.Unlock()
		t.Fatal("expected one delivered copy after link rejection")
	}
	header, delivered := f.markups[0], f.copies[0]
	f.mu.Unlock()
	assertSupportButtons(t, header, "👤 Customer", "", "")
	assertSupportButtons(t, delivered.markup, "👤 Customer", "", "")
	a.handleCallback(ctx, supportClick(900, -100, delivered.result))
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.alerts) != 1 || !strings.Contains(f.alerts[0], "TG #42") || !strings.Contains(f.alerts[0], "Order #7") {
		t.Fatal("fallback lost customer or order route", f.alerts)
	}
}

func TestSupportCustomerLinkUsesOnlyTelegramUsername(t *testing.T) {
	for _, username := range []string{"", "share", "a/b", "name?start=x", "example.com", "@someone"} {
		user := &models.User{ID: 4503599627370495, FirstName: "@someone", Username: username}
		raw, err := json.Marshal(supportCustomerKeyboard("zh-CN", user))
		if err != nil {
			t.Fatal(err)
		}
		assertSupportButtons(t, string(raw), "👤 @someone", "💬 私聊", "tg://user?id=4503599627370495")
	}
}

func TestSupportCustomerLocalesAndLength(t *testing.T) {
	for _, tc := range []struct{ locale, label, order, status string }{
		{"zh-CN", "私聊", "订单", "已禁用"},
		{"zh-TW", "私聊", "訂單", "已停用"},
		{"en-US", "Chat", "Order", "disabled"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			user := &models.User{ID: 42, FirstName: "Alex\n\u202eChen", Username: "Alex_Chen"}
			raw, err := json.Marshal(supportCustomerKeyboard(tc.locale, user))
			if err != nil {
				t.Fatal(err)
			}
			assertSupportButtons(t, string(raw), "👤 Alex Chen", "💬 "+tc.label, "https://t.me/Alex_Chen")
			info := dujiao.SupportCustomer{
				UserID: ^uint(0), Status: "disabled", DisplayName: strings.Repeat("\u202e顾客\n", 100),
				MaskedEmail: "a***@" + strings.Repeat("a", 60) + ".com",
			}
			profile := &models.ChatFullInfo{FirstName: strings.Repeat("🫶\n", 200), Username: strings.Repeat("a", 32)}
			route := support.Record{UserID: 4503599627370495, OrderID: ^uint(0)}
			text := supportCustomerAlert(tc.locale, route, profile, info)
			if len([]rune(text)) > 200 || strings.Contains(text, "\u202e") || strings.Count(text, "\n") > 5 {
				t.Fatalf("unsafe alert length or control characters: %q", text)
			}
			for _, part := range []string{"TG #4503599627370495", fmt.Sprintf("%s #%d", tc.order, route.OrderID), tc.status, "@" + profile.Username, "a***@"} {
				if !strings.Contains(text, part) {
					t.Errorf("missing %q in %q", part, text)
				}
			}
		})
	}
}
