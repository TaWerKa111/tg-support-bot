package support

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

const (
	owner = 10
	alice = 11
	bob   = 12
)

type outgoing struct {
	models.Message
	keys       models.InlineKeyboardMarkup
	copiedFrom string
	copiedID   string
	reply      models.ReplyParameters
}

type inbox struct {
	t       *testing.T
	path    string
	service *Service
	sent    []outgoing
	seq     int64
	reject  func(outgoing) int
}

func newInbox(t *testing.T) *inbox {
	t.Helper()
	h := &inbox{t: t, path: filepath.Join(t.TempDir(), "support.sqlite")}
	h.restart()
	t.Cleanup(func() {
		if err := h.service.Close(); err != nil {
			t.Error(err)
		}
	})
	return h
}

func (h *inbox) restart() {
	h.t.Helper()
	if h.service != nil {
		if err := h.service.Close(); err != nil {
			h.t.Fatal(err)
		}
	}
	tg, err := bot.New("99:offline", bot.WithSkipGetMe(), bot.WithHTTPClient(time.Second, h))
	if err != nil {
		h.t.Fatal(err)
	}
	h.service, err = Open(h.t.Context(), h.path, owner, "Маяк", tg)
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *inbox) Do(r *http.Request) (*http.Response, error) {
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		h.t.Fatal(err)
	}
	response := func(body string) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	method := filepath.Base(r.URL.Path)
	if method == "answerCallbackQuery" {
		return response(`{"ok":true,"result":true}`)
	}
	if method != "sendMessage" && method != "copyMessage" {
		h.t.Fatalf("unexpected Telegram method %s", method)
	}
	if r.FormValue("parse_mode") != "" || r.FormValue("entities") != "" {
		h.t.Fatal("outgoing markup")
	}
	chat, err := strconv.ParseInt(r.FormValue("chat_id"), 10, 64)
	if err != nil {
		h.t.Fatal(err)
	}
	var msg outgoing
	msg.Chat = models.Chat{ID: chat, Type: models.ChatTypePrivate}
	msg.From = &models.User{ID: 99, IsBot: true}
	msg.ID = 1000 + len(h.sent)
	msg.Text = r.FormValue("text")
	if method == "copyMessage" {
		msg.Caption = r.FormValue("caption")
		msg.copiedFrom = r.FormValue("from_chat_id")
		msg.copiedID = r.FormValue("message_id")
	}
	for key, dst := range map[string]any{"reply_markup": &msg.keys, "reply_parameters": &msg.reply} {
		if value := r.FormValue(key); value != "" {
			if err := json.Unmarshal([]byte(value), dst); err != nil {
				h.t.Fatal(err)
			}
		}
	}
	if h.reject != nil {
		if code := h.reject(msg); code != 0 {
			return response(fmt.Sprintf(`{"ok":false,"error_code":%d,"description":"private-error"}`, code))
		}
	}
	h.sent = append(h.sent, msg)
	return response(fmt.Sprintf(`{"ok":true,"result":{"message_id":%d}}`, msg.ID))
}

func (h *inbox) msg(who int64, text string) *models.Update {
	h.seq++
	return &models.Update{ID: h.seq, Message: &models.Message{
		ID: int(h.seq), Text: text, From: &models.User{ID: who, FirstName: "Лена <&>"},
		Chat: models.Chat{ID: who, Type: models.ChatTypePrivate},
	}}
}

func (h *inbox) click(who int64, m outgoing, label string) *models.Update {
	h.t.Helper()
	for _, row := range m.keys.InlineKeyboard {
		for _, b := range row {
			if strings.HasPrefix(b.Text, label) {
				h.seq++
				return &models.Update{ID: h.seq, CallbackQuery: &models.CallbackQuery{
					ID: strconv.FormatInt(h.seq, 10), From: models.User{ID: who}, Data: b.CallbackData,
					Message: models.MaybeInaccessibleMessage{Message: &m.Message},
				}}
			}
		}
	}
	h.t.Fatalf("missing button %q", label)
	return nil
}

func (h *inbox) handle(u *models.Update) []outgoing {
	h.t.Helper()
	start := len(h.sent)
	if err := h.service.Handle(h.t.Context(), u); err != nil {
		h.t.Fatal(err)
	}
	return h.sent[start:]
}

func (h *inbox) find(sent []outgoing, chat int64, part string) outgoing {
	h.t.Helper()
	for _, m := range sent {
		if m.Chat.ID == chat && strings.Contains(m.Text+m.Caption, part) {
			return m
		}
	}
	h.t.Fatalf("no matching message for %d containing %q", chat, part)
	return outgoing{}
}

func (h *inbox) silent(u *models.Update) {
	h.t.Helper()
	if len(h.handle(u)) != 0 {
		h.t.Fatal("unexpected chat delivery")
	}
}

func TestPrivateReplyAndTopics(t *testing.T) {
	h := newInbox(t)
	for _, edit := range []func(*models.Message){
		func(m *models.Message) { m.Chat.Type = models.ChatTypeGroup },
		func(m *models.Message) { m.From = nil },
		func(m *models.Message) { m.From.IsBot = true },
		func(m *models.Message) { m.Chat.ID = bob },
		func(m *models.Message) { m.ViaBot = &models.User{IsBot: true} },
	} {
		u := h.msg(alice, "привет")
		edit(u.Message)
		h.silent(u)
	}
	welcome := h.find(h.handle(h.msg(alice, "/start login")), alice, "Маяк")
	if !strings.Contains(welcome.Text, "пароли") {
		t.Fatal("no privacy warning")
	}
	h.handle(h.click(alice, welcome, "Вопрос"))
	u := h.msg(alice, "<b>вопрос</b>")
	sent := h.handle(u)
	first := h.find(sent, owner, "№1")
	if !strings.Contains(first.Text, "Вопрос") || !strings.Contains(first.Text, "Лена <&>") || !strings.Contains(first.Text, "Вход") {
		t.Fatal("incomplete card")
	}
	content := h.find(sent, owner, u.Message.Text)
	h.find(sent, alice, "№1")
	h.silent(h.click(alice, welcome, "Идея"))
	h.find(h.handle(h.msg(alice, "детали")), owner, "№1")
	h.find(h.handle(h.msg(bob, "другой вопрос")), owner, "№2")
	h.handle(h.msg(alice, "/new"))
	h.find(h.handle(h.msg(alice, "другая тема")), owner, "№3")
	h.restart()
	h.silent(u)
	for _, target := range []outgoing{first, content} {
		reply := h.msg(owner, "личный ответ")
		reply.Message.ReplyToMessage = &target.Message
		got := h.handle(reply)
		if len(got) != 1 || got[0].Chat.ID != alice || got[0].Text != "личный ответ" {
			t.Fatal("wrong reply destination")
		}
		h.silent(reply)
	}
	wrongBot := first.Message
	wrongBot.From = &models.User{ID: 123456, IsBot: true}
	foreign := first.Message
	foreign.Chat.ID = bob
	unknown := first.Message
	unknown.ID = 99999
	for _, r := range []*models.Message{nil, &foreign, &unknown, &wrongBot} {
		reply := h.msg(owner, "секрет")
		reply.Message.ReplyToMessage = r
		for _, m := range h.handle(reply) {
			if m.Chat.ID != owner || strings.Contains(m.Text, "секрет") {
				t.Fatal("misrouted owner message")
			}
		}
	}
}

func TestStatusAndStaleButtons(t *testing.T) {
	h := newInbox(t)
	card := h.find(h.handle(h.msg(alice, "Здравствуйте")), owner, "№1")
	h.silent(h.click(bob, card, "Спам"))
	work := h.find(h.handle(h.click(owner, card, "В работу")), owner, "В работе")
	h.silent(h.click(owner, card, "Решено"))
	prompt := h.find(h.handle(h.click(owner, work, "Решено")), alice, "Помогло?")
	h.restart()
	stolen := h.click(bob, prompt, "Да")
	stolen.CallbackQuery.Message.Message.Chat.ID = bob
	h.silent(stolen)
	open := h.find(h.handle(h.click(alice, prompt, "Нет")), owner, "Открыто")
	if !strings.Contains(open.Text, "не помог") {
		t.Fatal("owner cannot distinguish negative feedback from a new ticket")
	}
	reply := h.msg(owner, "На каком шаге возникла проблема?")
	reply.Message.ReplyToMessage = &open.Message
	h.find(h.handle(reply), alice, reply.Message.Text)
	again := h.find(h.handle(h.click(owner, open, "Решено")), alice, "Помогло?")
	h.silent(h.click(alice, prompt, "Да"))
	closed := h.find(h.handle(h.click(alice, again, "Да")), owner, "Закрыто")
	if !strings.Contains(closed.Text, "ответ помог") {
		t.Fatal("owner cannot distinguish positive feedback from a manual close")
	}
	h.silent(h.click(alice, again, "Нет"))
	h.find(h.handle(h.msg(owner, "/open")), owner, "пусто")
	next := h.find(h.handle(h.msg(alice, "Ещё вопрос")), owner, "№2")
	h.find(h.handle(h.click(owner, next, "Спам")), owner, "Спам")
	h.restart()
	h.silent(h.msg(alice, "спам"))
	h.find(h.handle(h.msg(bob, "привет")), owner, "№3")
	blocked := h.find(h.handle(h.msg(owner, "/spam")), owner, "Заблокированные")
	spam := h.find(h.handle(h.click(owner, blocked, "№2")), owner, "Спам")
	h.handle(h.click(owner, spam, "Разблокировать"))
	h.silent(h.click(owner, next, "Спам"))
	h.find(h.handle(h.msg(alice, "вернулся")), owner, "№2")
}

func TestMediaAndThrottle(t *testing.T) {
	h := newInbox(t)
	for _, u := range []*models.Update{h.msg(alice, "/unknown"), h.msg(alice, "")} {
		if u.Message.Text == "" {
			u.Message.Document = &models.Document{}
		}
		sent := h.handle(u)
		if len(sent) != 1 || sent[0].Chat.ID != alice || sent[0].Text == "" {
			t.Fatal("unsupported message not explained privately")
		}
	}
	for i := range 6 {
		u := h.msg(alice, "")
		switch i % 3 {
		case 0:
			u.Message.Photo = []models.PhotoSize{{}}
		case 1:
			u.Message.Voice = &models.Voice{}
		case 2:
			u.Message.Video = &models.Video{}
		}
		sent := h.handle(u)
		content := h.find(sent, owner, "№1")
		if len(sent) != 2 || content.Chat.ID != owner || content.copiedFrom != "11" || content.copiedID != strconv.Itoa(u.Message.ID) || len(content.keys.InlineKeyboard) == 0 {
			t.Fatal("expected media and controls in one notification")
		}

		reply := h.msg(owner, "")
		reply.Message.ReplyToMessage = &content.Message
		reply.Message.Photo = []models.PhotoSize{{}}
		got := h.handle(reply)
		if len(got) != 1 || got[0].Chat.ID != alice || got[0].copiedFrom != "10" || got[0].copiedID != strconv.Itoa(reply.Message.ID) {
			t.Fatal("wrong owner copy")
		}
	}
	h.restart()
	sent := h.handle(h.msg(alice, "ещё"))
	if len(sent) != 1 || sent[0].Chat.ID != alice || !strings.Contains(sent[0].Text, "минуту") {
		t.Fatal("flood reached owner")
	}
	h.find(h.handle(h.msg(bob, "тест")), owner, "№2")
}

func TestEarlierIdeasAndOpenTickets(t *testing.T) {
	h := newInbox(t)
	for user := int64(20); user < 27; user++ {
		h.handle(h.msg(user, "/start idea"))
		h.handle(h.msg(user, "вариант"))
	}
	h.restart()
	for _, cmd := range []string{"/ideas", "/open"} {
		first := h.find(h.handle(h.msg(owner, cmd)), owner, "Выберите")
		second := h.find(h.handle(h.click(owner, first, "Дальше")), owner, "Выберите")
		old := h.find(h.handle(h.click(owner, second, "№1")), owner, "Идея")
		reply := h.msg(owner, "спасибо")
		reply.Message.ReplyToMessage = &old.Message
		h.find(h.handle(reply), 20, "спасибо")
	}
	h.handle(h.msg(bob, "/start secret_input"))
	for _, out := range h.handle(h.msg(bob, "привет")) {
		if strings.Contains(out.Text, "secret_input") {
			t.Fatal("unexpected payload disclosure")
		}
	}
}

func TestRetryResumesAfterLastDelivery(t *testing.T) {
	for _, stage := range []string{"content", "confirmation"} {
		t.Run(stage, func(t *testing.T) {
			h := newInbox(t)
			h.reject = func(m outgoing) int {
				if stage == "content" && m.copiedFrom != "" || stage == "confirmation" && m.Chat.ID == alice {
					return 500
				}
				return 0
			}
			u := h.msg(alice, "")
			u.Message.Voice = &models.Voice{}
			if err := h.service.Handle(t.Context(), u); err == nil || strings.Contains(err.Error(), "private-error") {
				t.Fatal("expected sanitized retryable error")
			}
			for _, m := range h.sent {
				if m.Chat.ID == alice {
					t.Fatal("premature confirmation")
				}
			}
			h.restart()
			h.reject = nil
			h.handle(u)
			h.silent(u)
			h.find(h.sent, owner, "№1")
			h.find(h.sent, alice, "доставлено")
			copies := 0
			for _, m := range h.sent {
				if m.copiedFrom == "11" {
					copies++
				}
			}
			if copies != 1 || len(h.sent) != 2 {
				t.Fatal("missing or duplicate delivery")
			}
		})
	}
}

func TestRejectedDeliveryDoesNotAdvanceState(t *testing.T) {
	h := newInbox(t)
	h.reject = func(m outgoing) int {
		if m.Chat.ID == owner {
			return 403
		}
		return 0
	}
	failed := h.msg(alice, "вопрос")
	got := h.handle(failed)
	if len(got) != 1 || got[0].Chat.ID != alice || !strings.Contains(got[0].Text, "Не удалось") {
		t.Fatal("incorrect delivery report")
	}
	h.silent(failed)
	h.reject = nil
	h.find(h.handle(h.msg(owner, "/open")), owner, "пусто")
	card := h.find(h.handle(h.msg(alice, "новое сообщение")), owner, "№1")
	h.reject = func(m outgoing) int {
		if m.Chat.ID == alice {
			return 403
		}
		return 0
	}
	h.silent(h.click(owner, card, "Решено"))
	reply := h.msg(owner, "ответ")
	reply.Message.ReplyToMessage = &card.Message
	h.find(h.handle(reply), owner, "Не удалось")
	h.reject = nil
	h.find(h.handle(h.click(owner, card, "Решено")), alice, "Помогло?")
}

func TestOneNotificationPerMessageWithoutTruncation(t *testing.T) {
	h := newInbox(t)
	for i, text := range []string{"Не пришло письмо", strings.Repeat("Я", 4096), ""} {
		u := h.msg(alice, text)
		if text == "" {
			u.Message.Photo = []models.PhotoSize{{}}
			u.Message.Caption = strings.Repeat("ы", 1024)
		}
		out := h.handle(u)
		if len(out) != 2 || out[0].Chat.ID != owner || out[1].Chat.ID != alice {
			t.Fatal("one owner notification and one author receipt expected")
		}
		got := out[0]
		if !strings.Contains(got.Text, text) || !strings.Contains(got.Caption, u.Message.Caption) || len([]rune(got.Text)) > 4096 || len([]rune(got.Caption)) > 1024 {
			t.Fatal("original message truncated or over Telegram limit")
		}
		if !strings.Contains(got.Text+got.Caption+fmt.Sprint(got.keys), fmt.Sprintf("№%d", i+1)) {
			t.Fatal("missing ticket number")
		}
		h.find(h.handle(h.click(owner, got, "В работу")), owner, "В работе")
		h.handle(h.msg(alice, "/new"))
	}
}

func TestReplyKeepsTheOriginalTopicInBothDirections(t *testing.T) {
	h := newInbox(t)
	first := h.msg(alice, "Не могу войти")
	firstOut := h.handle(first)
	card := h.find(firstOut, owner, "№1")
	confirmation := h.find(firstOut, alice, "№1")
	h.handle(h.msg(alice, "Второе сообщение по той же теме"))
	h.handle(h.msg(alice, "/new"))
	second := h.find(h.handle(h.msg(alice, "Новая тема")), alice, "№2")
	h.handle(h.msg(bob, "Другая переписка"))
	h.restart()
	answer := h.msg(owner, "Попробуйте войти заново")
	answer.Message.ReplyToMessage = &card.Message
	delivered := h.find(h.handle(answer), alice, answer.Message.Text)
	if delivered.reply.MessageID != first.Message.ID {
		t.Errorf("answer quoted %d, want %d", delivered.reply.MessageID, first.Message.ID)
	}
	h.restart()
	for _, ref := range []struct {
		msg    *models.Message
		number string
	}{
		{&delivered.Message, "№1"}, {&second.Message, "№2"}, {&confirmation.Message, "№1"},
	} {
		follow := h.msg(alice, "Уточнение")
		follow.Message.ReplyToMessage = ref.msg
		h.find(h.handle(follow), owner, ref.number)
	}
}

func TestNewDetailsAndBlockInvalidateOldButtons(t *testing.T) {
	h := newInbox(t)
	first := h.find(h.handle(h.msg(alice, "Первая тема")), owner, "№1")
	current := h.find(h.handle(h.msg(alice, "Детали")), owner, "№1")
	h.silent(h.click(owner, first, "Решено"))
	prompt := h.find(h.handle(h.click(owner, current, "Решено")), alice, "Помогло?")
	h.handle(h.msg(alice, "/new"))
	second := h.find(h.handle(h.msg(alice, "Вторая тема")), owner, "№2")
	menu := h.find(h.handle(h.msg(alice, "/help")), alice, "Маяк")
	blocked := h.find(h.handle(h.click(owner, second, "Спам")), owner, "Спам")
	h.restart()
	h.handle(h.click(owner, blocked, "Разблокировать"))
	h.silent(h.click(alice, prompt, "Да"))
	h.silent(h.click(alice, menu, "Идея"))
	h.find(h.handle(h.msg(alice, "Дополнение")), owner, "№2")
	page := h.find(h.handle(h.msg(owner, "/open")), owner, "Выберите")
	h.find(h.handle(h.click(owner, page, "№1")), owner, "Открыто")
}

func TestReplyAfterReopeningAndManualClose(t *testing.T) {
	h := newInbox(t)
	u := h.msg(alice, "Ошибка входа")
	card := h.find(h.handle(u), owner, "№1")
	prompt := h.find(h.handle(h.click(owner, card, "Решено")), alice, "Помогло?")
	page := h.find(h.handle(h.msg(owner, "/open")), owner, "Выберите")
	waiting := h.find(h.handle(h.click(owner, page, "№1")), owner, "Ждём ответа")
	closed := h.find(h.handle(h.click(owner, waiting, "Закрыть")), owner, "Закрыто")
	if strings.Contains(closed.Text, "помог") {
		t.Fatal("manual closure was reported as user feedback")
	}
	h.silent(h.click(alice, prompt, "Нет"))
	h.find(h.handle(h.msg(alice, "Другой вопрос")), owner, "№2")
	h.restart()
	m := h.msg(alice, "Та же ошибка")
	m.Message.ReplyToMessage = u.Message
	h.find(h.handle(m), owner, "№1")
	h.silent(h.click(owner, card, "Спам"))
	h.find(h.handle(h.msg(alice, "Дополнение")), owner, "№1")
}

func TestForeignMessageAndReplayedUpdateCannotDivertAnAnswer(t *testing.T) {
	h := newInbox(t)
	first := h.msg(alice, "Вопрос Алисы")
	aliceCard := h.find(h.handle(first), owner, "№1")
	second := h.msg(bob, "Вопрос другого автора")
	second.Message.ID = first.Message.ID
	bobCard := h.find(h.handle(second), owner, "№2")
	for _, c := range []struct {
		card outgoing
		id   int64
	}{{bobCard, bob}, {aliceCard, alice}} {
		answer := h.msg(owner, "Проверка связи")
		answer.Message.ReplyToMessage = &c.card.Message
		got := h.handle(answer)
		if len(got) != 1 || got[0].Chat.ID != c.id {
			t.Fatal("wrong author")
		}
		h.restart()
		h.silent(answer)
	}
	foreign := h.msg(alice, "Из другого чата")
	foreign.Message.ReplyToMessage = second.Message
	out := h.handle(foreign)
	if len(out) != 1 || out[0].Chat.ID != alice || !strings.Contains(out[0].Text, "Не удалось найти") {
		t.Fatal("foreign reply was accepted")
	}
}

func TestOwnerCanCloseWhenUserHasBlockedTheBot(t *testing.T) {
	h := newInbox(t)
	card := h.find(h.handle(h.msg(alice, "Помогите")), owner, "№1")
	h.reject = func(m outgoing) int {
		if m.Chat.ID == alice {
			return 403
		}
		return 0
	}
	h.silent(h.click(owner, card, "Решено"))
	page := h.find(h.handle(h.msg(owner, "/open")), owner, "Выберите")
	details := h.find(h.handle(h.click(owner, page, "№1")), owner, "№1")
	h.find(h.handle(h.click(owner, details, "Закрыть")), owner, "Закрыто")
	h.find(h.handle(h.msg(owner, "/open")), owner, "пусто")
	h.find(h.handle(h.msg(owner, "/spam")), owner, "пусто")
	h.reject = nil
	h.find(h.handle(h.msg(alice, "Новая проблема")), owner, "№2")
}

func TestResumeWithoutRedeliveryFromTelegram(t *testing.T) {
	h := newInbox(t)
	u := h.msg(alice, "Вопрос до перезапуска")
	h.reject = func(m outgoing) int {
		if m.Chat.ID == alice {
			return 500
		}
		return 0
	}
	if err := h.service.Handle(t.Context(), u); err == nil {
		t.Fatal("confirmation should fail")
	}
	if len(h.sent) != 1 || h.sent[0].Chat.ID != owner {
		t.Fatal("expected exactly one delivery to owner")
	}
	h.restart()
	h.reject = nil
	for range 2 {
		if err := h.service.Resume(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	h.silent(u)
	if len(h.sent) != 2 || h.sent[1].Chat.ID != alice || h.sent[1].reply.MessageID != u.Message.ID || !strings.Contains(h.sent[1].Text, "доставлено") {
		t.Fatal("pending confirmation lost or duplicated")
	}
}
