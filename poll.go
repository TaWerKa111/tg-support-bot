package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/TaWerKa111/tg-support-bot/internal/support"
)

type poller struct {
	client   *http.Client
	endpoint string
}

type batch struct {
	OK         bool              `json:"ok"`
	Code       int               `json:"error_code"`
	Result     []json.RawMessage `json:"result"`
	Parameters struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

func (p poller) next(ctx context.Context, offset int64) (batch, error) {
	form := url.Values{
		"offset":          {strconv.FormatInt(offset, 10)},
		"limit":           {"25"},
		"timeout":         {"30"},
		"allowed_updates": {`["message","callback_query"]`},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return batch{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := p.client.Do(req)
	if err != nil {
		return batch{}, err
	}
	defer resp.Body.Close()
	var b batch
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (16<<20)+1))
	if err == nil && len(raw) <= 16<<20 {
		err = json.Unmarshal(raw, &b)
	} else if err == nil {
		err = errors.New("Telegram response too large")
	}
	if err == nil && b.OK && b.Result == nil {
		err = errors.New("missing Telegram update list")
	}
	if resp.StatusCode != http.StatusOK {
		b.OK = false
		b.Code = resp.StatusCode
	}
	return b, err
}

func waitRetry(ctx context.Context, delay time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(delay):
		return nil
	}
}

func (p poller) run(ctx context.Context, handle func(context.Context, *models.Update) error) error {
	var offset int64
	backoff := time.Second
	for ctx.Err() == nil {
		b, err := p.next(ctx, offset)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || !b.OK {
			switch b.Code {
			case 401, 403, 404:
				log.Print("support_poll_unauthorized")
				return errors.New("Telegram отклонил токен. Проверьте SUPPORT_BOT_TOKEN")
			case 409:
				log.Print("support_poll_conflict")
				return errors.New("этим ботом уже управляет другой процесс или вебхук")
			}
			log.Print("Не удалось получить сообщения от Telegram. Повторяю запрос.")
			delay := max(backoff, time.Duration(b.Parameters.RetryAfter)*time.Second)
			if err := waitRetry(ctx, delay); err != nil {
				return err
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		backoff = time.Second
		if len(b.Result) == 0 {
			// After an idle week Telegram can restart update IDs at a lower value.
			offset = 0
		}
		for _, raw := range b.Result {
			var update models.Update
			if err := json.Unmarshal(raw, &update); err != nil || update.ID <= 0 {
				return errors.New("не удалось разобрать входящее обновление Telegram")
			}
			if update.ID < offset {
				continue
			}
			if err := processUpdate(ctx, &update, handle); err != nil {
				return err
			}
			// Telegram confirms an update when the next getUpdates advances the offset.
			offset = update.ID + 1
		}
		log.Print("support_poll_ok")
	}
	return ctx.Err()
}

func processUpdate(ctx context.Context, u *models.Update, handle func(context.Context, *models.Update) error) error {
	backoff := time.Second
	for ctx.Err() == nil {
		err := handle(ctx, u)
		if err == nil || ctx.Err() != nil {
			return ctx.Err()
		}
		var limit *bot.TooManyRequestsError
		delay := backoff
		switch {
		case errors.As(err, &limit):
			delay = max(time.Second, time.Duration(limit.RetryAfter)*time.Second)
		case errors.Is(err, support.ErrDelivery):
			backoff = min(30*time.Second, backoff*2)
		case errors.Is(err, bot.ErrorBadRequest), errors.Is(err, bot.ErrorForbidden):
			log.Printf("Telegram отклонил действие для обновления %d", u.ID)
			return nil
		case errors.Is(err, bot.ErrorUnauthorized):
			return errors.New("Telegram отклонил токен. Проверьте SUPPORT_BOT_TOKEN")
		default:
			return fmt.Errorf("ошибка при обработке обновления %d. Оно осталось в очереди Telegram", u.ID)
		}
		log.Printf("Повтор обработки обновления %d через %s", u.ID, delay)
		if err := waitRetry(ctx, delay); err != nil {
			return err
		}
	}
	return ctx.Err()
}
