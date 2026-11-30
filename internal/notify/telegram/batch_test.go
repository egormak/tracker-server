package telegram

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"tracker-server/internal/domain/entity"
	"tracker-server/internal/notify"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// captureBatch runs send against a fake Telegram that accepts everything and returns the last
// request's path and decoded body.
func captureBatch(t *testing.T, send func(tg *Telegram) error) (path, body string) {
	t.Helper()
	tg, server := newTestTelegram(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		body, _ = url.QueryUnescape(string(raw))
		resp := tgbotapi.APIResponse{Ok: true, Result: json.RawMessage(`{"message_id": 555, "date": 1, "chat": {"id": 12345}}`)}
		_ = json.NewEncoder(w).Encode(resp)
	})
	defer server.Close()
	if err := send(tg); err != nil {
		t.Fatalf("send failed: %v", err)
	}
	return path, body
}

func wantAll(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("expected %q in body: %s", want, body)
		}
	}
}

func threeSteps() []entity.BatchStep {
	return []entity.BatchStep{
		{TaskName: "home_task", Minutes: 40, DebtShare: 80, State: entity.StepRunning},
		{TaskName: "video", Minutes: 25, DebtShare: 80, State: entity.StepWaiting},
		{TaskName: "telegram", Minutes: 25, DebtShare: 80, State: entity.StepWaiting},
	}
}

func TestSendBatchCard_RunningStepAndButtons(t *testing.T) {
	b := entity.Batch{ID: "abc", Preset: "вечер", State: entity.BatchRunning, Steps: threeSteps()}
	var msgID int
	path, body := captureBatch(t, func(tg *Telegram) (err error) {
		msgID, err = tg.SendBatchCard(b)
		return err
	})

	if !strings.HasSuffix(path, "/sendMessage") {
		t.Errorf("path = %s, want …/sendMessage", path)
	}
	if msgID != 555 {
		t.Errorf("message id = %d, want 555", msgID)
	}
	wantAll(t, body,
		"🧩 <b>Батч</b> · вечер · 1/3",
		"▶️ home_task — 40 мин", "⏳ video — 25 мин", "⏳ telegram — 25 мин",
		"💳 80% в долг",
		"b_pause:abc", "b_skip:abc:0", "b_stop:abc",
		"parse_mode=HTML",
	)
}

func TestEditBatchCard_PausedStep(t *testing.T) {
	steps := threeSteps()
	steps[0].DoneMinutes = 12
	b := entity.Batch{ID: "abc", State: entity.BatchPaused, Steps: steps}
	path, body := captureBatch(t, func(tg *Telegram) error { return tg.EditBatchCard(77, b) })

	if !strings.HasSuffix(path, "/editMessageText") {
		t.Errorf("path = %s, want …/editMessageText", path)
	}
	wantAll(t, body, "🧩 <b>Батч</b> · 1/3 · ⏸ на паузе", "⏸ home_task — 12 из 40 мин", "b_resume:abc", "message_id=77")
}

func TestEditBatchCard_FinishedHasNoKeyboard(t *testing.T) {
	steps := threeSteps()
	steps[0].State = entity.StepStopped
	steps[0].DoneMinutes = 7
	b := entity.Batch{ID: "abc", State: entity.BatchStopped, Steps: steps}
	_, body := captureBatch(t, func(tg *Telegram) error { return tg.EditBatchCard(77, b) })

	if strings.Contains(body, "reply_markup") {
		t.Errorf("a finished batch must have no keyboard: %s", body)
	}
	wantAll(t, body, "🧩 <b>Батч остановлен</b> ⏹", "⏹ home_task — 7 мин")
}

func TestEditBatchCard_ErrorMapping(t *testing.T) {
	edit := func(description string) error {
		tg, server := newTestTelegram(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(tgbotapi.APIResponse{Ok: false, ErrorCode: 400, Description: description})
		})
		defer server.Close()
		return tg.EditBatchCard(77, entity.Batch{ID: "abc", State: entity.BatchRunning, Steps: threeSteps()})
	}

	if err := edit("Bad Request: message to edit not found"); !errors.Is(err, notify.ErrMessageGone) {
		t.Errorf("not found: err = %v, want ErrMessageGone", err)
	}
	if err := edit("Bad Request: message can't be edited"); !errors.Is(err, notify.ErrMessageGone) {
		t.Errorf("can't be edited: err = %v, want ErrMessageGone", err)
	}
	if err := edit("Bad Request: message is not modified"); err != nil {
		t.Errorf("not modified: err = %v, want nil", err)
	}
	if err := edit("Too Many Requests"); err == nil || errors.Is(err, notify.ErrMessageGone) {
		t.Errorf("other error: err = %v, want it as is", err)
	}
}

func TestSendBatchSummary(t *testing.T) {
	b := entity.Batch{ID: "abc", State: entity.BatchCompleted, ClosedDays: []string{"Среда"}, Steps: []entity.BatchStep{
		{TaskName: "home_task", Minutes: 40, DebtShare: 80, State: entity.StepDone, DoneMinutes: 40, DebtMinutes: 20},
		{TaskName: "video", Minutes: 25, DebtShare: 80, State: entity.StepDone, DoneMinutes: 25},
		{TaskName: "telegram", Minutes: 25, DebtShare: 80, State: entity.StepSkipped},
	}}
	_, body := captureBatch(t, func(tg *Telegram) error { return tg.SendBatchSummary(b) })

	wantAll(t, body, "🎉 Батч завершён: 2/3 шагов, 65 мин", "✅ home_task — 40 мин · 💳 20", "⏭ telegram — 0 мин", "День закрыт — Среда")
	if strings.Contains(body, "в долг") || strings.Contains(body, "reply_markup") {
		t.Errorf("the summary has no debt line and no keyboard: %s", body)
	}
}

func TestBatchCard_EscapesNames(t *testing.T) {
	b := entity.Batch{ID: "abc", State: entity.BatchRunning, Steps: []entity.BatchStep{{TaskName: "a<b", Minutes: 5, State: entity.StepRunning}}}
	_, body := captureBatch(t, func(tg *Telegram) error {
		_, err := tg.SendBatchCard(b)
		return err
	})
	wantAll(t, body, "a&lt;b")
}
