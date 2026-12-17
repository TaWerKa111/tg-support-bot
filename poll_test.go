package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/TaWerKa111/tg-support-bot/internal/support"
)

func TestPollAcknowledgesOnlyCompletedUpdates(t *testing.T) {
	var offsets []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("allowed_updates") != `["message","callback_query"]` {
			t.Error("unexpected subscription")
		}
		offsets = append(offsets, r.FormValue("offset"))
		if len(offsets) == 1 {
			fmt.Fprint(w, `{"ok":true,"result":[{"update_id":20},{"update_id":21}]}`)
		} else {
			fmt.Fprint(w, `{"ok":true,"result":[{"update_id":22},{"update_id":23}]}`)
		}
	}))
	p := poller{srv.Client(), srv.URL}
	var got []int64
	err := p.run(t.Context(), func(_ context.Context, u *models.Update) error {
		got = append(got, u.ID)
		switch u.ID {
		case 20:
			return bot.ErrorForbidden
		case 22:
			return errors.New("database unavailable: sensitive details")
		default:
			return nil
		}
	})
	srv.Close()
	if err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("expected sanitized error, got %v", err)
	}
	if fmt.Sprint(offsets) != "[0 22]" || fmt.Sprint(got) != "[20 21 22]" {
		t.Fatalf("offsets %v, processed %v", offsets, got)
	}
}

func TestConflictingPollerStopsWithoutLeakingToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"ok":false,"error_code":409,"description":"private data"}`)
	}))
	defer srv.Close()
	err := (poller{srv.Client(), srv.URL + "/secret"}).run(t.Context(), nil)
	if err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "private data") {
		t.Errorf("expected a safe error: %v", err)
	}
}

func TestRetryHonorsTelegramDelayAndCanStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		tries := 0
		err := processUpdate(t.Context(), &models.Update{ID: 10}, func(_ context.Context, u *models.Update) error {
			if u.ID != 10 {
				t.Fatalf("skipped to %d", u.ID)
			}
			tries++
			switch tries {
			case 1:
				return &bot.TooManyRequestsError{RetryAfter: 12}
			case 2:
				return support.ErrDelivery
			default:
				return nil
			}
		})
		if err != nil || tries != 3 || time.Since(start) < 13*time.Second {
			t.Fatalf("retry lost: attempts=%d, err=%v", tries, err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		err = processUpdate(ctx, &models.Update{ID: 11}, func(context.Context, *models.Update) error {
			return &bot.TooManyRequestsError{RetryAfter: 600}
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("retry ignored shutdown")
		}
	})
}

func TestPollRequiresCompleteUpdateList(t *testing.T) {
	for _, raw := range []string{`{"ok":true}`, `{"ok":true,"result":null}`, `{"ok":true,"result":[]}garbage`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, raw)
		}))
		_, err := (poller{srv.Client(), srv.URL}).next(t.Context(), 0)
		srv.Close()
		if err == nil {
			t.Errorf("accepted invalid batch %s", raw)
		}
	}
}
