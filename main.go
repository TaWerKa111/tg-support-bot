package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/TaWerKa111/tg-support-bot/internal/support"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := readConfig(os.Args[1:], os.Getenv)
	if err == nil {
		err = run(ctx, cfg, "https://api.telegram.org")
	}
	if err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, c config, api string) error {
	client := &http.Client{
		Timeout:       45 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	tg, err := bot.New(c.token, bot.WithSkipGetMe(), bot.WithServerURL(api),
		bot.WithHTTPClient(30*time.Second, client),
		bot.WithErrorsHandler(func(error) { log.Print("Ошибка соединения с Telegram") }),
	)
	if err != nil {
		return errors.New("не удалось создать клиент Telegram")
	}
	me, err := tg.GetMe(ctx)
	if err != nil || !me.IsBot || me.ID <= 0 || me.ID != tg.ID() {
		return errors.New("не удалось проверить бота. Проверьте SUPPORT_BOT_TOKEN и соединение с Telegram")
	}
	p := poller{client: client, endpoint: api + "/bot" + c.token + "/getUpdates"}
	if c.idOnly {
		if _, err := os.Stat(c.botDir(me.ID)); !errors.Is(err, os.ErrNotExist) {
			return errOwnerChanged
		}
		log.Printf("Режим настройки. Отправьте /id боту @%s и остановите команду через Ctrl+C", me.Username)
		return p.run(ctx, func(ctx context.Context, u *models.Update) error { return showID(ctx, tg, u) })
	}
	if me.ID == c.owner {
		return errors.New("укажите ID человека в OWNER_TELEGRAM_ID")
	}
	dbPath, err := c.databasePath(me.ID)
	if errors.Is(err, errOwnerChanged) {
		return err
	}
	if err != nil {
		return errors.New("не удалось создать файл базы. Проверьте права на DATA_DIR")
	}
	s, err := support.Open(ctx, dbPath, c.owner, c.project, tg)
	if err != nil {
		return errors.New("не удалось открыть базу обращений. Проверьте DATA_DIR и миграции")
	}
	defer s.Close()
	if err := s.Resume(ctx); err != nil {
		return errors.New("не удалось завершить отправку подтверждений. Повторите запуск после восстановления связи")
	}
	setCommands(ctx, tg, c.owner)
	log.Printf("Поддержка запущена. https://t.me/%s", me.Username)
	return p.run(ctx, s.Handle)
}

func showID(ctx context.Context, tg *bot.Bot, u *models.Update) error {
	m := u.Message
	if m == nil || m.Chat.Type != models.ChatTypePrivate || m.From == nil || m.From.IsBot || m.From.ID <= 0 || m.Chat.ID != m.From.ID {
		return nil
	}
	text := "Сейчас бот настраивают. Обращения пока не принимаются."
	if m.Text == "/id" || m.Text == "/start" {
		text = fmt.Sprintf("Ваш Telegram ID\n<code>%d</code>\n\nНажмите на число, чтобы скопировать его. Права владельца не назначены.", m.From.ID)
	}
	_, err := tg.SendMessage(ctx, &bot.SendMessageParams{ChatID: m.Chat.ID, Text: text, ParseMode: models.ParseModeHTML})
	return err
}

func setCommands(ctx context.Context, tg *bot.Bot, owner int64) {
	common := []models.BotCommand{
		{Command: "new", Description: "Новое обращение"},
		{Command: "help", Description: "Как написать в поддержку"},
	}
	admin := []models.BotCommand{
		{Command: "open", Description: "Открытые обращения"},
		{Command: "ideas", Description: "Предложения пользователей"},
		{Command: "spam", Description: "Заблокированные авторы"},
		{Command: "help", Description: "Как отвечать на обращения"},
	}
	if _, err := tg.SetMyCommands(ctx, &bot.SetMyCommandsParams{Scope: &models.BotCommandScopeAllPrivateChats{}, Commands: common}); err != nil {
		log.Print("Не удалось обновить меню. Команды доступны в чате.")
	}
	if _, err := tg.SetMyCommands(ctx, &bot.SetMyCommandsParams{Scope: &models.BotCommandScopeChat{ChatID: owner}, Commands: admin}); err != nil {
		log.Print("Не удалось обновить меню владельца. Проверьте OWNER_TELEGRAM_ID и отправьте боту /start.")
	}
}
