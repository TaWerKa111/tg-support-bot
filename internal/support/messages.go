package support

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/go-telegram/bot/models"
)

type button = models.InlineKeyboardButton
type keyboard = models.InlineKeyboardMarkup

func key(label, data string) button { return button{Text: label, CallbackData: data} }

const usage = "Чтобы написать автору, нажмите «Ответить» на его сообщении или карточке.\n\n/open · Открытые обращения\n/ideas · Предложения\n/spam · Заблокированные авторы"
const formats = "Пришлите текст, фото, голосовое сообщение или видео."

var categories = []string{"Ошибка", "Вопрос", "Идея", "Отзыв"}
var sources = map[string]string{
	"login": "Вход", "profile": "Профиль", "import": "Импорт", "bot": "Бот", "idea": "Предложение",
}

func isBlocked(tx *sql.Tx, user int64) (bool, error) {
	var blocked bool
	err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM tickets WHERE author=? AND state='spam')", user).Scan(&blocked)
	return blocked, err
}

func (s *Service) message(ctx context.Context, tx *sql.Tx, m *models.Message) (confirmTicket int64, err error) {
	user := m.Chat.ID
	owner := user == s.owner
	if !owner {
		blocked, err := isBlocked(tx, user)
		if err != nil || blocked {
			return 0, err
		}
	}
	tell := func(text string) (int64, error) {
		_, err := s.send(ctx, user, text, nil, 0)
		return 0, err
	}
	text := strings.TrimSpace(m.Text)
	if strings.HasPrefix(text, "/") {
		fields := strings.Fields(text)
		cmd := fields[0]
		if owner {
			switch cmd {
			case "/start", "/help":
				return tell(usage)
			case "/open", "/ideas", "/spam":
				return 0, s.list(ctx, tx, cmd, 0)
			default:
				return tell("Не знаю такой команды.\n" + usage)
			}
		}
		switch cmd {
		case "/start", "/help", "/new":
			source := ""
			if cmd == "/start" && len(fields) == 2 {
				if _, ok := sources[fields[1]]; ok {
					source = fields[1]
				}
			}
			return 0, s.greet(ctx, tx, user, cmd == "/new" || source != "", source)
		default:
			return tell("Не знаю такой команды. Подсказки есть в /help.")
		}
	}
	if strings.HasPrefix(strings.TrimSpace(m.Caption), "/") || (text == "" && len(m.Photo) == 0 && m.Voice == nil && m.Video == nil) {
		return tell(formats)
	}
	if owner {
		r := m.ReplyToMessage
		if !s.ownMessage(r, m.From) || m.ExternalReply != nil {
			return tell(usage)
		}
		var id int64
		var original int
		err := tx.QueryRow("SELECT ticket,original FROM routes WHERE chat=? AND message=?", user, r.ID).Scan(&id, &original)
		if errors.Is(err, sql.ErrNoRows) {
			return tell(usage)
		}
		if err != nil {
			return 0, err
		}
		t, err := loadTicket(tx, id)
		if err != nil {
			return 0, err
		}
		blocked, err := isBlocked(tx, t.author)
		if err != nil {
			return 0, err
		}
		if blocked {
			return tell("Автор заблокирован. Снять блокировку можно через /spam.")
		}
		if t.state != "open" && t.state != "work" {
			return tell("Сначала верните обращение в работу через карточку.")
		}
		sent, err := s.relay(ctx, t, m, original)
		if err != nil {
			return 0, err
		}
		return 0, remember(tx, t.author, sent, id, original)
	}
	var count int
	if err := tx.QueryRow("SELECT count(*) FROM receipts WHERE sender=? AND received>unixepoch()-60", user).Scan(&count); err != nil {
		return 0, err
	}
	if count >= 6 {
		return tell("Сообщений много. Подождите минуту и отправьте ещё раз.")
	}
	return s.inbound(ctx, tx, m)
}

func (s *Service) greet(ctx context.Context, tx *sql.Tx, user int64, reset bool, source string) error {
	text := "Поддержка · " + s.project + "\n\n" + formats + " Можно сразу написать или выбрать тему ниже.\n\nВаше имя и сообщение увидит владелец проекта. Не присылайте пароли, коды и данные карт."
	if source == "idea" {
		text += "\n\nУже выбрана тема «Идея». Что стоит улучшить?"
	} else if reset {
		text += "\n\nСледующее сообщение начнёт новую тему."
	} else {
		text += "\n\nДля новой темы отправьте /new."
	}
	var buttons []button
	for _, c := range categories {
		buttons = append(buttons, key(c, "category:"+c))
	}
	keys := keyboard{InlineKeyboard: [][]button{buttons[:2], buttons[2:]}}
	menu, err := s.send(ctx, user, text, keys, 0)
	if err != nil {
		return err
	}
	category := "Обращение"
	if source == "idea" {
		category = "Идея"
	}
	_, err = tx.Exec(`INSERT INTO contacts(user_id,menu,source,category) VALUES(?,?,?,?)
        ON CONFLICT(user_id) DO UPDATE SET menu=excluded.menu,
        current_ticket=CASE WHEN ? THEN NULL ELSE current_ticket END,
        source=CASE WHEN ? THEN excluded.source ELSE source END,
        category=CASE WHEN ? THEN excluded.category ELSE category END`, user, menu, source, category, reset, reset, reset)
	return err
}

func (s *Service) inbound(ctx context.Context, tx *sql.Tx, m *models.Message) (int64, error) {
	user := m.Chat.ID
	if _, err := tx.Exec("INSERT OR IGNORE INTO contacts(user_id) VALUES(?)", user); err != nil {
		return 0, err
	}
	var id int64
	var menu int
	err := tx.QueryRow("SELECT coalesce(current_ticket,0),menu FROM contacts WHERE user_id=?", user).Scan(&id, &menu)
	if err != nil {
		return 0, err
	}
	if r := m.ReplyToMessage; r != nil && r.ID != menu {
		err = tx.QueryRow("SELECT ticket FROM routes WHERE chat=? AND message=?", user, r.ID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) || r.Chat.ID != user || m.ExternalReply != nil {
			_, err = s.send(ctx, user, "Не удалось найти обращение. Напишите без цитаты или начните новую тему через /new.", nil, 0)
			return 0, err
		}
		if err != nil {
			return 0, err
		}
	}
	if id == 0 {
		name := strings.Join(strings.Fields(m.From.FirstName+" "+m.From.LastName), " ")
		if name == "" {
			name = "Без имени"
		}
		err = tx.QueryRow(`INSERT INTO tickets(author,name,category,source)
            SELECT user_id,?,category,source FROM contacts WHERE user_id=? RETURNING id`, name, user).Scan(&id)
	} else {
		err = tx.QueryRow(`UPDATE tickets SET prompt=0,revision=revision+1,
            state=CASE WHEN state='work' THEN 'work' ELSE 'open' END
            WHERE id=? AND author=? AND state!='spam' RETURNING id`, id, user).Scan(&id)
	}
	if err != nil {
		return 0, err
	}
	if _, err = tx.Exec(`UPDATE contacts SET current_ticket=?,menu=0,category='Обращение',source='' WHERE user_id=?`, id, user); err != nil {
		return 0, err
	}
	t, err := loadTicket(tx, id)
	if err != nil {
		return 0, err
	}
	content, err := s.relay(ctx, t, m, 0)
	if err != nil {
		return 0, err
	}
	if _, err = tx.Exec("UPDATE tickets SET original=?,content=? WHERE id=?", m.ID, content, id); err != nil {
		return 0, err
	}
	if err := remember(tx, user, m.ID, id, m.ID); err != nil {
		return 0, err
	}
	return id, remember(tx, s.owner, content, id, m.ID)
}
