package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

// decodeBatches turns fuzz bytes into Telegram batches. A zero byte ends the
// current batch, so empty batches and duplicate/descending update IDs are
// exercised too.
func decodeBatches(raw []byte) [][]int64 {
	if len(raw) > 64 {
		raw = raw[:64]
	}
	batches := make([][]int64, 0, 8)
	current := make([]int64, 0, 8)
	sealed := false
	for _, b := range raw {
		if b == 0 {
			batches = append(batches, current)
			current = make([]int64, 0, 8)
			sealed = true
			if len(batches) == 32 {
				return batches
			}
			continue
		}
		current = append(current, int64(b))
		sealed = false
	}
	if !sealed || len(current) > 0 {
		batches = append(batches, current)
	}
	return batches
}

// expectedPoll mirrors the poller's acknowledgement rules: an empty batch
// resets the offset, IDs below the current offset are skipped, and every
// completed update (including one rejected by Telegram before acknowledging)
// advances the offset to ID+1.
func expectedPoll(batches [][]int64) (offsets []string, processed []int64) {
	var offset int64
	for _, batch := range batches {
		offsets = append(offsets, strconv.FormatInt(offset, 10))
		if len(batch) == 0 {
			offset = 0
			continue
		}
		for _, id := range batch {
			if id < offset {
				continue
			}
			processed = append(processed, id)
			offset = id + 1
		}
	}
	offsets = append(offsets, strconv.FormatInt(offset, 10))
	return offsets, processed
}

func FuzzPollerOffsetMonotonic(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{1})
	f.Add([]byte{20, 21, 0, 22, 23})
	f.Add([]byte{10, 0, 0, 5, 6, 0, 30})
	f.Add([]byte{255, 254, 254, 0, 1})

	f.Fuzz(func(t *testing.T, raw []byte) {
		batches := decodeBatches(raw)
		wantOffsets, wantProcessed := expectedPoll(batches)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var offsets []string
		var processed []int64
		requests := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			offsets = append(offsets, r.FormValue("offset"))
			i := requests
			requests++
			if i >= len(batches) {
				cancel()
				fmt.Fprint(w, `{"ok":true,"result":[]}`)
				return
			}
			var body strings.Builder
			body.WriteString(`{"ok":true,"result":[`)
			for j, id := range batches[i] {
				if j > 0 {
					body.WriteByte(',')
				}
				fmt.Fprintf(&body, `{"update_id":%d}`, id)
			}
			body.WriteString(`]}`)
			fmt.Fprint(w, body.String())
		}))
		defer srv.Close()

		p := poller{srv.Client(), srv.URL}
		err := p.run(ctx, func(_ context.Context, u *models.Update) error {
			processed = append(processed, u.ID)
			if u.ID%7 == 0 {
				return bot.ErrorForbidden
			}
			return nil
		})
		srv.Close()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("poll error = %v, want context cancellation", err)
		}
		if !slices.Equal(offsets, wantOffsets) {
			t.Fatalf("requested offsets = %v, want %v (batches=%v)", offsets, wantOffsets, batches)
		}
		if !slices.Equal(processed, wantProcessed) {
			t.Fatalf("processed updates = %v, want %v (batches=%v)", processed, wantProcessed, batches)
		}
	})
}
