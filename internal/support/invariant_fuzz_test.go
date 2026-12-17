package support

import (
	"fmt"
	"math"
	"math/rand"
	"strings"
	"testing"

	"github.com/go-telegram/bot/models"
)

func ticketSnapshot(t *testing.T, s *Service, id int64) (state string, revision int64) {
	t.Helper()
	if err := s.db.QueryRow("SELECT state,revision FROM tickets WHERE id=?", id).Scan(&state, &revision); err != nil {
		t.Fatal(err)
	}
	return state, revision
}

func cardButtons(card outgoing) []models.InlineKeyboardButton {
	var buttons []models.InlineKeyboardButton
	for _, row := range card.keys.InlineKeyboard {
		buttons = append(buttons, row...)
	}
	return buttons
}

// TestInvariantCallbacksRespectRevisionAndOwnership checks three invariants
// over deterministic pseudo-random button sequences: foreign callbacks are
// ignored, superseded buttons are stale, and a valid owner action advances
// the ticket revision by exactly one.
func TestInvariantCallbacksRespectRevisionAndOwnership(t *testing.T) {
	for seed := int64(0); seed < 6; seed++ {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			h := newInbox(t)
			initial := h.handle(h.msg(alice, fmt.Sprintf("fuzz seed %d", seed)))
			card := h.find(initial, owner, "№1")
			history := []outgoing{card}
			rng := rand.New(rand.NewSource(seed + 1))

			for step := range 8 {
				state, revision := ticketSnapshot(t, h.service, 1)
				latest := history[len(history)-1]
				buttons := cardButtons(latest)
				if len(buttons) == 0 {
					t.Fatal("card has no action buttons")
				}
				button := buttons[rng.Intn(len(buttons))]

				switch choice := rng.Intn(10); {
				case choice < 3:
					h.silent(h.click(bob, latest, button.Text))
					afterState, afterRevision := ticketSnapshot(t, h.service, 1)
					if afterState != state || afterRevision != revision {
						t.Fatalf("step %d: foreign click changed ticket %s/%d -> %s/%d", step, state, revision, afterState, afterRevision)
					}
				case choice < 6 && len(history) > 1:
					stale := history[rng.Intn(len(history)-1)]
					staleButton := cardButtons(stale)[0]
					h.silent(h.click(owner, stale, staleButton.Text))
					afterState, afterRevision := ticketSnapshot(t, h.service, 1)
					if afterState != state || afterRevision != revision {
						t.Fatalf("step %d: stale click changed ticket %s/%d -> %s/%d", step, state, revision, afterState, afterRevision)
					}
				default:
					parts := strings.Split(button.CallbackData, ":")
					if len(parts) != 3 {
						t.Fatalf("step %d: malformed callback data %q", step, button.CallbackData)
					}
					out := h.handle(h.click(owner, latest, button.Text))
					afterState, afterRevision := ticketSnapshot(t, h.service, 1)
					if afterState != parts[2] || afterRevision != revision+1 {
						t.Fatalf("step %d: action %q produced %s/%d, want %s/%d", step, parts[2], afterState, afterRevision, parts[2], revision+1)
					}
					if parts[2] == "waiting" {
						// "Решено" prompts the author instead of sending a new owner card.
						page := h.find(h.handle(h.msg(owner, "/open")), owner, "Выберите")
						out = h.handle(h.click(owner, page, "№1"))
					}
					history = append(history, h.find(out, owner, "№1"))
				}
			}
		})
	}
}

// FuzzReceiptReplayIdempotent verifies that replaying the same Telegram update
// never produces a second ticket, receipt, or outgoing message, including
// across service restarts.
func FuzzReceiptReplayIdempotent(f *testing.F) {
	f.Add("hello", int64(1), uint8(1))
	f.Add("", int64(42), uint8(3))
	f.Add(strings.Repeat("я", 300), int64(-7), uint8(2))
	f.Add("line\nbreak <&>", int64(1_000_001), uint8(0))
	f.Add("min-int64", int64(math.MinInt64), uint8(1))

	f.Fuzz(func(t *testing.T, text string, updateID int64, repeats uint8) {
		if len(text) > 512 {
			text = text[:512]
		}
		updateID = int64(uint64(updateID)%1_000_000) + 1

		h := newInbox(t)
		u := h.msg(alice, "fuzz "+text)
		u.ID = updateID
		first := h.handle(u)
		if len(first) != 2 {
			t.Fatalf("first delivery produced %d messages, want 2", len(first))
		}

		for range int(repeats % 4) {
			h.silent(u)
		}
		h.restart()
		for range int(repeats%4) + 1 {
			h.silent(u)
		}

		var receipts, tickets, revision int64
		var state string
		if err := h.service.db.QueryRow("SELECT COUNT(*) FROM receipts WHERE update_id=?", updateID).Scan(&receipts); err != nil {
			t.Fatal(err)
		}
		if err := h.service.db.QueryRow("SELECT COUNT(*) FROM tickets").Scan(&tickets); err != nil {
			t.Fatal(err)
		}
		if err := h.service.db.QueryRow("SELECT state,revision FROM tickets WHERE id=1").Scan(&state, &revision); err != nil {
			t.Fatal(err)
		}
		if receipts != 1 || tickets != 1 || state != "open" || revision != 1 {
			t.Fatalf("after replays: receipts=%d tickets=%d state=%s revision=%d", receipts, tickets, state, revision)
		}
		if len(h.sent) != 2 {
			t.Fatalf("after replays: %d outgoing messages, want 2", len(h.sent))
		}
	})
}
