package main

import (
	"os"
	"strings"
	"testing"
)

func TestSetupDoesNotSelectAnOwner(t *testing.T) {
	env := map[string]string{"SUPPORT_BOT_TOKEN": "42:offline"}
	get := func(key string) string { return env[key] }
	cfg, err := readConfig([]string{"id"}, get)
	if err != nil || !cfg.idOnly || cfg.owner != 0 {
		t.Fatalf("id mode: %v", err)
	}
	if _, err := readConfig(nil, get); err == nil {
		t.Fatal("started without owner")
	}
	env["PROJECT_NAME"] = "Тестовый проект"
	env["OWNER_TELEGRAM_ID"] = "5234567890"
	if _, err := readConfig([]string{"id"}, get); err == nil {
		t.Fatal("setup can consume updates intended for an existing owner")
	}
	cfg, err = readConfig(nil, get)
	if err != nil || cfg.owner != 5234567890 || cfg.project != "Тестовый проект" || cfg.idOnly {
		t.Fatalf("invalid settings: %v", err)
	}
	if _, err := readConfig([]string{"typo"}, get); err == nil {
		t.Error("accepted unknown mode")
	}
	for _, tc := range []struct{ key, bad string }{
		{"SUPPORT_BOT_TOKEN", "42:private/token"},
		{"SUPPORT_BOT_TOKEN", ""},
		{"OWNER_TELEGRAM_ID", "0"},
		{"OWNER_TELEGRAM_ID", "-12345"},
		{"OWNER_TELEGRAM_ID", "@not-an-id"},
		{"PROJECT_NAME", " "},
		{"PROJECT_NAME", "X\nY"},
	} {
		prev := env[tc.key]
		env[tc.key] = tc.bad
		_, err := readConfig(nil, get)
		if err == nil || !strings.Contains(err.Error(), tc.key) || strings.Contains(err.Error(), "private") {
			t.Errorf("%s: %v", tc.key, err)
		}
		env[tc.key] = prev
	}
}

func TestDatabaseIsolation(t *testing.T) {
	cfg := config{owner: 1, dataDir: t.TempDir()}
	path := func(botID int64) string {
		p, err := cfg.databasePath(botID)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	original := path(10)
	info, err := os.Stat(original)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0077 != 0 {
		t.Fatal("database is not private")
	}
	if original != path(10) || original == path(20) {
		t.Fatal("storage is not scoped to bot")
	}
	cfg.owner = 2
	if _, err := cfg.databasePath(10); err == nil {
		t.Fatal("bot could replay old updates to another owner")
	}
	cfg.owner = 1
	if original != path(10) {
		t.Fatal("incorrect owner prevented a subsequent safe restart")
	}
}
