package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type config struct {
	token   string
	owner   int64
	project string
	dataDir string
	idOnly  bool
}

var tokenPattern = regexp.MustCompile("^[1-9][0-9]*:[A-Za-z0-9_-]+$")

func readConfig(args []string, getenv func(string) string) (config, error) {
	var c config
	switch {
	case len(args) == 0:
	case len(args) == 1 && args[0] == "id":
		c.idOnly = true
	default:
		return c, errors.New("запустите бота без аргументов или с командой id")
	}
	c.token = strings.TrimSpace(getenv("SUPPORT_BOT_TOKEN"))
	if !tokenPattern.MatchString(c.token) {
		return c, errors.New("укажите в SUPPORT_BOT_TOKEN токен отдельного бота из @BotFather")
	}
	c.dataDir = strings.TrimSpace(getenv("DATA_DIR"))
	if c.dataDir == "" {
		c.dataDir = "data"
	}
	if c.idOnly {
		if strings.TrimSpace(getenv("OWNER_TELEGRAM_ID")) != "" {
			return c, errors.New("режим id нужен только при первом запуске без OWNER_TELEGRAM_ID")
		}
		return c, nil
	}
	id, err := strconv.ParseInt(strings.TrimSpace(getenv("OWNER_TELEGRAM_ID")), 10, 64)
	if err != nil || id <= 0 || id >= 1<<52 {
		return c, errors.New("укажите числовой OWNER_TELEGRAM_ID. Чтобы узнать свой ID, запустите команду id")
	}
	c.owner = id
	c.project = strings.TrimSpace(getenv("PROJECT_NAME"))
	if c.project == "" || !utf8.ValidString(c.project) || utf8.RuneCountInString(c.project) > 64 || strings.IndexFunc(c.project, unicode.IsControl) >= 0 {
		return c, errors.New("укажите PROJECT_NAME в одну строку длиной до 64 символов")
	}
	return c, nil
}

var errOwnerChanged = errors.New("бот уже настроен. Проверьте прежний OWNER_TELEGRAM_ID и наличие базы в DATA_DIR")

func (c config) botDir(botID int64) string {
	return filepath.Join(c.dataDir, fmt.Sprintf("bot-%d", botID))
}

func (c config) databasePath(botID int64) (string, error) {
	if err := os.MkdirAll(c.dataDir, 0700); err != nil {
		return "", err
	}
	dir := c.botDir(botID)
	flags := os.O_RDWR
	if err := os.Mkdir(dir, 0700); err == nil {
		flags |= os.O_CREATE | os.O_EXCL
	} else if !errors.Is(err, os.ErrExist) {
		return "", err
	}
	path := filepath.Join(dir, fmt.Sprintf("owner-%d.sqlite", c.owner))
	f, err := os.OpenFile(path, flags, 0600)
	if errors.Is(err, os.ErrNotExist) {
		return "", errOwnerChanged
	}
	if err != nil {
		return "", err
	}
	return path, f.Close()
}
