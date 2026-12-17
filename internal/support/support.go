// Package support handles serial Telegram updates for one private support inbox.
package support

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite"
)

//go:embed *.sql
var migrations embed.FS

type Service struct {
	db      *sql.DB
	owner   int64
	project string
	tg      *bot.Bot
}

func Open(ctx context.Context, dbPath string, ownerID int64, project string, tg *bot.Bot) (*Service, error) {
	if dbPath == "" || ownerID <= 0 || tg == nil || strings.TrimSpace(project) == "" {
		return nil, errors.New("support: invalid configuration")
	}
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: filepath.ToSlash(abs), RawQuery: "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	p, err := goose.NewProvider(goose.DialectSQLite3, db, migrations, goose.WithDisableGlobalRegistry(true), goose.WithLogger(goose.NopLogger()))
	if err == nil {
		_, err = p.Up(ctx)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Service{db: db, owner: ownerID, project: project, tg: tg}, nil
}

func (s *Service) Close() error { return s.db.Close() }

func private(m *models.Message, u *models.User) bool {
	return m != nil && m.ID > 0 && u != nil && !u.IsBot && u.ID > 0 &&
		m.Chat.Type == models.ChatTypePrivate && m.Chat.ID == u.ID &&
		m.SenderChat == nil && m.ViaBot == nil && m.SenderBusinessBot == nil &&
		m.BusinessConnectionID == "" && m.GuestQueryID == ""
}

func (s *Service) ownMessage(m *models.Message, u *models.User) bool {
	return private(m, u) && m.From != nil && m.From.IsBot && m.From.ID > 0 && m.From.ID == s.tg.ID()
}

// Handle completes one update before the poller acknowledges it. Retry errors
// with the same update. Each committed send advances its own durable checkpoint.
func (s *Service) Handle(ctx context.Context, update *models.Update) error {
	if update == nil || update.ID <= 0 {
		return nil
	}
	m, q := update.Message, update.CallbackQuery
	switch {
	case m != nil && q == nil && private(m, m.From):
	case q != nil && m == nil && q.ID != "" && q.InlineMessageID == "" &&
		q.Message.Type == models.MaybeInaccessibleMessageTypeMessage && s.ownMessage(q.Message.Message, &q.From):
	default:
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ticketID, answer, err := s.process(ctx, update)
	if errors.Is(err, errRejected) {
		answer = "Не удалось доставить сообщение. Попробуйте позже."
		if m != nil {
			if _, e := s.send(ctx, m.Chat.ID, answer, nil, 0); e != nil && e != errRejected {
				return e
			}
		}
		_, err = s.db.Exec("INSERT INTO receipts(update_id) VALUES(?)", update.ID)
	}
	if err != nil {
		return err
	}
	if q != nil && answer != "" {
		s.answerButton(ctx, q.ID, answer)
	}
	if ticketID != 0 {
		return s.confirm(ctx, update.ID, m.Chat.ID, m.ID, ticketID)
	}
	return nil
}

func (s *Service) answerButton(ctx context.Context, queryID, text string) {
	_, _ = s.tg.AnswerCallbackQuery(ctx, &bot.AnswerCallbackQueryParams{CallbackQueryID: queryID, Text: text})
}

func (s *Service) process(ctx context.Context, u *models.Update) (confirmTicket int64, answer string, err error) {
	// Commit an accepted Telegram send even when shutdown cancels the poll.
	tx, err := s.db.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback()
	result, err := tx.Exec("INSERT INTO receipts(update_id) VALUES(?) ON CONFLICT DO NOTHING", u.ID)
	if err != nil {
		return 0, "", err
	}
	fresh, err := result.RowsAffected()
	if err != nil {
		return 0, "", err
	}
	if fresh == 0 {
		if m := u.Message; m != nil {
			err = tx.QueryRow("SELECT coalesce(ticket,0) FROM receipts WHERE update_id=? AND sender=? AND step='confirm'", u.ID, m.Chat.ID).Scan(&confirmTicket)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return 0, "", err
			}
		}
		return confirmTicket, "", nil
	}
	if q := u.CallbackQuery; q != nil {
		answer, err = s.callback(ctx, tx, q)
	} else {
		confirmTicket, err = s.message(ctx, tx, u.Message)
		if err == nil && confirmTicket != 0 {
			_, err = tx.Exec("UPDATE receipts SET ticket=?,sender=?,step='confirm' WHERE update_id=?", confirmTicket, u.Message.Chat.ID, u.ID)
		}
	}
	if err != nil {
		return 0, "", err
	}
	return confirmTicket, answer, tx.Commit()
}

// Resume completes interrupted receipts before the next Telegram update.
func (s *Service) Resume(ctx context.Context) error {
	for {
		var updateID, sender, id int64
		var original int
		err := s.db.QueryRowContext(ctx, `SELECT r.update_id,r.sender,t.original,t.id
			FROM receipts r JOIN tickets t ON r.ticket=t.id AND r.sender=t.author
			WHERE r.step='confirm' LIMIT 1`).Scan(&updateID, &sender, &original, &id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := s.confirm(ctx, updateID, sender, original, id); err != nil {
			return err
		}
	}
}

func (s *Service) confirm(ctx context.Context, updateID, sender int64, original int, id int64) error {
	tx, err := s.db.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	confirmation, err := s.send(ctx, sender, fmt.Sprintf("Сообщение по обращению №%d доставлено. Для другой темы отправьте /new.", id), nil, original)
	if err == nil {
		err = remember(tx, sender, confirmation, id, original)
	}
	if err != nil && !errors.Is(err, errRejected) {
		return err
	}
	if _, err = tx.Exec("UPDATE receipts SET step='done' WHERE update_id=?", updateID); err != nil {
		return err
	}
	return tx.Commit()
}

var (
	errRejected = errors.New("support: Telegram rejected delivery")
	ErrDelivery = errors.New("support: Telegram delivery failed")
)

func delivered(id int, err error) (int, error) {
	var limit *bot.TooManyRequestsError
	if errors.As(err, &limit) {
		return 0, &bot.TooManyRequestsError{RetryAfter: limit.RetryAfter}
	}
	if errors.Is(err, bot.ErrorBadRequest) || errors.Is(err, bot.ErrorForbidden) {
		return 0, errRejected
	}
	if errors.Is(err, bot.ErrorUnauthorized) || errors.Is(err, bot.ErrorNotFound) {
		return 0, bot.ErrorUnauthorized
	}
	if err != nil || id <= 0 {
		return 0, ErrDelivery
	}
	return id, nil
}

func replyTo(id int) *models.ReplyParameters {
	if id == 0 {
		return nil
	}
	return &models.ReplyParameters{MessageID: id, AllowSendingWithoutReply: true}
}

func (s *Service) send(ctx context.Context, to int64, text string, keys models.ReplyMarkup, reply int) (int, error) {
	msg, err := s.tg.SendMessage(ctx, &bot.SendMessageParams{
		ChatID: to, Text: text, ReplyMarkup: keys, ReplyParameters: replyTo(reply),
		LinkPreviewOptions: &models.LinkPreviewOptions{IsDisabled: new(true)},
	})
	return delivered(msg.ID, err)
}

func (s *Service) relay(ctx context.Context, t ticket, m *models.Message, reply int) (int, error) {
	to := t.author
	body, limit := m.Text, 4096
	if m.Text == "" {
		body, limit = m.Caption, 1024
	}
	var markup models.ReplyMarkup
	if m.Chat.ID != s.owner {
		to = s.owner
		keys := t.buttons(states[t.state].actions)
		header := t.header()
		if body == "" {
			body = header
		} else if len(header)+2+len(body) <= limit {
			body = header + "\n\n" + body
		} else {
			label := fmt.Sprintf("№%d · %s · %.22s", t.id, t.category, t.name)
			keys.InlineKeyboard = append([][]button{{key(label, fmt.Sprintf("%d:show", t.id))}}, keys.InlineKeyboard...)
		}
		markup = keys
	}
	if m.Text != "" {
		return s.send(ctx, to, body, markup, reply)
	}
	msg, err := s.tg.CopyMessage(ctx, &bot.CopyMessageParams{
		ChatID: to, FromChatID: m.Chat.ID, MessageID: m.ID, Caption: body, ReplyParameters: replyTo(reply), ReplyMarkup: markup,
	})
	return delivered(msg.ID, err)
}

func remember(tx *sql.Tx, chat int64, message int, ticket int64, original int) error {
	_, err := tx.Exec("INSERT INTO routes(chat,message,ticket,original) VALUES(?,?,?,?)", chat, message, ticket, original)
	return err
}
