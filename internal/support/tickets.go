package support

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/go-telegram/bot/models"
)

type ticket struct {
	id, author, revision          int64
	name, category, source, state string
	prompt, original, content     int
}

func loadTicket(tx *sql.Tx, id int64) (ticket, error) {
	var t ticket
	err := tx.QueryRow(`SELECT id,author,revision,name,category,source,state,prompt,original,content
        FROM tickets WHERE id=?`, id).Scan(&t.id, &t.author, &t.revision, &t.name, &t.category, &t.source, &t.state, &t.prompt, &t.original, &t.content)
	return t, err
}

type action struct{ label, next string }

var states = map[string]struct {
	label   string
	actions []action
}{
	"open":    {"Открыто", []action{{"В работу", "work"}, {"Решено", "waiting"}, {"Спам", "spam"}, {"Закрыть без опроса", "closed"}}},
	"work":    {"В работе", []action{{"Решено", "waiting"}, {"Спам", "spam"}, {"Закрыть без опроса", "closed"}}},
	"waiting": {"Ждём ответа", []action{{"В работу", "work"}, {"Закрыть", "closed"}, {"Спам", "spam"}}},
	"closed":  {"Закрыто", []action{{"В работу", "work"}}},
	"spam":    {"Спам", []action{{"Разблокировать", "open"}}},
}

var feedback = []action{{"Да", "closed"}, {"Нет", "open"}}

func (t ticket) buttons(actions []action) keyboard {
	var row []button
	var extra []button
	for _, a := range actions {
		b := key(a.label, fmt.Sprintf("%d:%d:%s", t.id, t.revision, a.next))
		if a.next == "closed" && (t.state == "open" || t.state == "work") {
			extra = append(extra, b)
		} else {
			row = append(row, b)
		}
	}
	keys := keyboard{InlineKeyboard: [][]button{row}}
	if len(extra) > 0 {
		keys.InlineKeyboard = append(keys.InlineKeyboard, extra)
	}
	return keys
}

func (t ticket) header() string {
	state := states[t.state]
	text := fmt.Sprintf("№%d · %s · %s\n%s", t.id, t.category, state.label, t.name)
	if label := sources[t.source]; label != "" {
		text += " · " + label
	}
	return text
}

func (s *Service) card(ctx context.Context, tx *sql.Tx, t ticket, note string) error {
	text := t.header()
	if note != "" {
		text += "\n\n" + note
	}
	id, err := s.send(ctx, s.owner, text, t.buttons(states[t.state].actions), t.content)
	if err != nil {
		return err
	}
	return remember(tx, s.owner, id, t.id, t.original)
}

const stale = "Эта кнопка уже не действует."

func (s *Service) callback(ctx context.Context, tx *sql.Tx, q *models.CallbackQuery) (string, error) {
	user, msg := q.From.ID, q.Message.Message.ID
	owner := user == s.owner
	if c, ok := strings.CutPrefix(q.Data, "category:"); ok && !owner && slices.Contains(categories, c) {
		result, err := tx.Exec(`UPDATE contacts SET current_ticket=NULL,category=?,menu=0
            WHERE user_id=? AND menu=? AND NOT EXISTS(SELECT 1 FROM tickets WHERE author=? AND state='spam')`, c, user, msg, user)
		if err != nil {
			return "", err
		}
		n, err := result.RowsAffected()
		if n == 0 || err != nil {
			return stale, err
		}
		return c + ". Теперь отправьте сообщение.", nil
	}
	prefix, rest, ok := strings.Cut(q.Data, ":")
	if !ok {
		return stale, nil
	}
	if owner && strings.HasPrefix(prefix, "/") {
		cursor, err := strconv.ParseInt(rest, 10, 64)
		if err != nil || cursor <= 0 {
			return stale, nil
		}
		return "Готово", s.list(ctx, tx, prefix, cursor)
	}
	id, err := strconv.ParseInt(prefix, 10, 64)
	if err != nil || id <= 0 {
		return stale, nil
	}
	t, err := loadTicket(tx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return stale, nil
	}
	if err != nil {
		return "", err
	}
	blocked, err := isBlocked(tx, t.author)
	if err != nil || (blocked && t.state != "spam") {
		return stale, err
	}
	if owner && rest == "show" {
		return "Карточка отправлена", s.card(ctx, tx, t, "")
	}
	rev, next, ok := strings.Cut(rest, ":")
	if !ok || rev != strconv.FormatInt(t.revision, 10) {
		return stale, nil
	}

	actions := states[t.state].actions
	if owner {
		var linked bool
		err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM routes WHERE chat=? AND message=? AND ticket=?)", user, msg, id).Scan(&linked)
		if err != nil || !linked {
			return stale, err
		}
	} else {
		if user != t.author || t.state != "waiting" || msg != t.prompt {
			return stale, nil
		}
		actions = feedback
	}
	if !slices.ContainsFunc(actions, func(a action) bool { return a.next == next }) {
		return stale, nil
	}

	if next == "spam" || t.state == "spam" {
		if _, err := tx.Exec("UPDATE contacts SET menu=0 WHERE user_id=?", t.author); err != nil {
			return "", err
		}
		if _, err := tx.Exec(`UPDATE tickets SET revision=revision+1,prompt=0,
			state=CASE WHEN state='waiting' THEN 'open' ELSE state END
			WHERE author=? AND id<>?`, t.author, t.id); err != nil {
			return "", err
		}
	}
	if next == "closed" {
		if _, err := tx.Exec("UPDATE contacts SET current_ticket=NULL WHERE user_id=? AND current_ticket=?", t.author, t.id); err != nil {
			return "", err
		}
	} else if !owner && next == "open" {
		if _, err := tx.Exec("UPDATE contacts SET current_ticket=?,menu=0 WHERE user_id=?", t.id, t.author); err != nil {
			return "", err
		}
	}
	t.state = next
	t.revision++
	t.prompt = 0
	answer := states[next].label
	if next == "waiting" {
		t.prompt, err = s.send(ctx, t.author, fmt.Sprintf("Обращение №%d. Помогло?", id), t.buttons(feedback), t.original)
		if err == nil {
			err = remember(tx, t.author, t.prompt, id, t.original)
		}
	} else {
		var note string
		if !owner && next == "open" {
			note = "Автор сообщил, что ответ не помог."
			answer = "Снова открыли обращение. Напишите, что осталось решить."
		}
		if !owner && next == "closed" {
			note = "Автор подтвердил, что ответ помог."
			answer = "Спасибо! Обращение закрыто."
		}
		err = s.card(ctx, tx, t, note)
	}
	if err != nil {
		return "", err
	}
	_, err = tx.Exec("UPDATE tickets SET state=?,revision=?,prompt=? WHERE id=?", t.state, t.revision, t.prompt, id)
	return answer, err
}

func (s *Service) list(ctx context.Context, tx *sql.Tx, cmd string, before int64) error {
	title, filter := "", ""
	switch cmd {
	case "/open":
		title, filter = "Открытые обращения", "state IN ('open','work','waiting')"
	case "/ideas":
		title, filter = "Идеи", "category='Идея'"
	case "/spam":
		title, filter = "Заблокированные авторы", "state='spam'"
	default:
		return nil
	}
	if cmd != "/spam" {
		filter += " AND author NOT IN (SELECT author FROM tickets WHERE state='spam')"
	}
	const pageSize = 6
	rows, err := tx.Query("SELECT id,name,state FROM tickets WHERE "+filter+" AND (?=0 OR id<?) ORDER BY id DESC LIMIT ?", before, before, pageSize+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	var keys keyboard
	var last int64
	for rows.Next() {
		if len(keys.InlineKeyboard) == pageSize {
			keys.InlineKeyboard = append(keys.InlineKeyboard, []button{key("Дальше", fmt.Sprintf("%s:%d", cmd, last))})
			break
		}
		var name, state string
		if err = rows.Scan(&last, &name, &state); err != nil {
			return err
		}
		label := fmt.Sprintf("№%d · %.24s · %s", last, name, states[state].label)
		keys.InlineKeyboard = append(keys.InlineKeyboard, []button{key(label, fmt.Sprintf("%d:show", last))})
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if last == 0 {
		_, err = s.send(ctx, s.owner, title+". Пока пусто.", nil, 0)
	} else {
		_, err = s.send(ctx, s.owner, title+". Выберите обращение.", keys, 0)
	}
	return err
}
