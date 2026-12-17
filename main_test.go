package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestIDModeOnlyAnswersInTheSendersPrivateChat(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cfg := config{token: "42:offline", dataDir: t.TempDir(), idOnly: true}
	var sent []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bot42:offline/getMe":
			fmt.Fprint(w, `{"ok":true,"result":{"id":42,"is_bot":true,"username":"test_bot"}}`)
		case "/bot42:offline/getUpdates":
			if r.FormValue("offset") == "0" {
				fmt.Fprint(w, `{"ok":true,"result":[
					{"update_id":1,"message":{"message_id":1,"chat":{"id":1,"type":"group"},"from":{"id":1},"text":"/id"}},
					{"update_id":2,"message":{"message_id":3,"chat":{"id":2,"type":"private"},"from":{"id":1},"text":"/id"}},
					{"update_id":3,"message":{"message_id":4,"chat":{"id":3,"type":"private"},"from":{"id":3,"is_bot":true},"text":"/id"}},
					{"update_id":4,"message":{"message_id":5,"chat":{"id":11111,"type":"private"},"from":{"id":11111},"text":"/id"}},
					{"update_id":5,"message":{"message_id":6,"chat":{"id":22222,"type":"private"},"from":{"id":22222},"text":"/start"}}
				]}`)
				return
			}
			if r.FormValue("offset") != "6" {
				t.Error("setup did not process batch")
			}
			cancel()
		case "/bot42:offline/sendMessage":
			id := r.FormValue("chat_id")
			if !strings.Contains(r.FormValue("text"), "<code>"+id+"</code>") {
				t.Error("wrong ID in private reply")
			}
			sent = append(sent, id)
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":12}}`)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			http.Error(w, "", http.StatusUnauthorized)
		}
	}))
	err := run(ctx, cfg, server.URL)
	server.Close()
	if !errors.Is(err, context.Canceled) || fmt.Sprint(sent) != "[11111 22222]" {
		t.Fatalf("sent %v, err %v", sent, err)
	}
	if entries, err := os.ReadDir(cfg.dataDir); err != nil || len(entries) != 0 {
		t.Fatal("id mode must not create a database")
	}
}

func TestStartupRejectsWrongBotIdentity(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"result":{"id":99,"is_bot":true,"username":"other"}}`)
	}))
	defer srv.Close()
	cfg := config{token: "42:private", dataDir: t.TempDir(), owner: 7, project: "Тест"}
	if err := run(t.Context(), cfg, srv.URL); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestSupportStartupAndFirstMessage(t *testing.T) {
	cfg := config{token: "42:offline", dataDir: t.TempDir(), owner: 700, project: "Тестовый сервис"}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var ownerMenu, userMenu, welcome, toOwner, toSender bool
	var nextID int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			t.Error("unexpected HTTP method")
		}
		switch r.URL.Path {
		case "/bot42:offline/getMe":
			fmt.Fprint(w, `{"ok":true,"result":{"id":42,"is_bot":true,"username":"test_bot"}}`)
		case "/bot42:offline/setMyCommands":
			var scope struct {
				Type string `json:"type"`
				Chat int64  `json:"chat_id"`
			}
			if err := json.Unmarshal([]byte(r.FormValue("scope")), &scope); err != nil {
				t.Error(err)
			}
			cmds := r.FormValue("commands")
			switch scope.Type {
			case "all_private_chats":
				userMenu = strings.Contains(cmds, `"new"`) && !strings.Contains(cmds, `"open"`)
			case "chat":
				ownerMenu = scope.Chat == cfg.owner && strings.Contains(cmds, `"open"`) && strings.Contains(cmds, `"ideas"`)
			}
			fmt.Fprint(w, `{"ok":true,"result":true}`)
		case "/bot42:offline/getUpdates":
			if r.FormValue("offset") == "0" {
				fmt.Fprint(w, `{"ok":true,"result":[
					{"update_id":100,"message":{"message_id":11,"chat":{"id":123,"type":"private"},"from":{"id":123,"first_name":"Ирина"},"text":"/start"}},
					{"update_id":101,"message":{"message_id":12,"chat":{"id":123,"type":"private"},"from":{"id":123,"first_name":"Ирина"},"text":"Не могу войти"}}
				]}`)
			} else {
				if r.FormValue("offset") != "102" {
					t.Error("incorrect offset")
				}
				cancel()
			}
		case "/bot42:offline/sendMessage", "/bot42:offline/copyMessage":
			nextID++
			switch r.FormValue("chat_id") {
			case "123":
				if strings.Contains(r.FormValue("text"), cfg.project) {
					welcome = true
				}
				if toOwner {
					toSender = true
				}
			case "700":
				toOwner = strings.Contains(r.FormValue("text"), "Не могу войти") || r.FormValue("message_id") == "12" || toOwner
			default:
				t.Error("message to unexpected recipient")
			}
			fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d}}`, nextID)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			http.Error(w, "", http.StatusUnauthorized)
		}
	}))
	err := run(ctx, cfg, srv.URL)
	srv.Close()
	if !errors.Is(err, context.Canceled) || !ownerMenu || !userMenu || !welcome || !toOwner || !toSender {
		t.Fatalf("err=%v menu owner=%t users=%t greeting=%t relay=%t confirmation=%t", err, ownerMenu, userMenu, welcome, toOwner, toSender)
	}
}

func TestConfiguredBotWillNotPollForAnotherOwnerOrInSetup(t *testing.T) {
	cfg := config{token: "42:offline", dataDir: t.TempDir(), owner: 700, project: "Поддержка"}
	if _, err := cfg.databasePath(42); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bot42:offline/getMe" {
			t.Errorf("unexpected Telegram call for another owner: %s", r.URL.Path)
			http.Error(w, "", http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"ok":true,"result":{"id":42,"is_bot":true,"username":"test_bot"}}`)
	}))
	defer srv.Close()
	cfg.owner = 701
	if err := run(t.Context(), cfg, srv.URL); !errors.Is(err, errOwnerChanged) {
		t.Fatal("did not reject new owner")
	}
	cfg.owner = 0
	cfg.idOnly = true
	if err := run(t.Context(), cfg, srv.URL); !errors.Is(err, errOwnerChanged) {
		t.Fatal("did not reject second setup")
	}
}
