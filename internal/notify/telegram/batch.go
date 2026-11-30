package telegram

import (
	"fmt"
	"html"
	"log/slog"
	"strings"

	"tracker-server/internal/domain/entity"
	"tracker-server/internal/notify"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// The batch card. tracker_bot's keyboards/batch.py builds the same buttons and answers them;
// keep the b_* prefixes and the layout in sync with it.

func (t *Telegram) SendBatchCard(b entity.Batch) (int, error) {
	if t.Bot == nil {
		return 0, fmt.Errorf("telegram bot is not initialized")
	}

	msg := tgbotapi.NewMessage(t.RoomID, batchCardText(b))
	msg.ParseMode = "HTML"
	if keyboard := batchKeyboard(b); keyboard != nil {
		msg.ReplyMarkup = *keyboard
	}

	ack, err := t.Bot.Send(msg)
	if err != nil {
		slog.Error("SendBatchCard: failed to send message", "error", err)
		return 0, err
	}
	return ack.MessageID, nil
}

func (t *Telegram) EditBatchCard(msgID int, b entity.Batch) error {
	if t.Bot == nil {
		return fmt.Errorf("telegram bot is not initialized")
	}

	edit := tgbotapi.NewEditMessageText(t.RoomID, msgID, batchCardText(b))
	edit.ParseMode = "HTML"
	edit.ReplyMarkup = batchKeyboard(b)

	_, err := t.Bot.Request(edit)
	if err == nil {
		return nil
	}
	switch text := err.Error(); {
	case strings.Contains(text, "message is not modified"):
		return nil
	case strings.Contains(text, "message to edit not found"), strings.Contains(text, "can't be edited"):
		return fmt.Errorf("%w: %v", notify.ErrMessageGone, err)
	}
	return err
}

func (t *Telegram) SendBatchSummary(b entity.Batch) error {
	if t.Bot == nil {
		return fmt.Errorf("telegram bot is not initialized")
	}

	msg := tgbotapi.NewMessage(t.RoomID, batchSummaryText(b))
	msg.ParseMode = "HTML"
	if _, err := t.Bot.Send(msg); err != nil {
		slog.Error("SendBatchSummary: failed to send message", "error", err)
		return err
	}
	return nil
}

func batchCardText(b entity.Batch) string {
	var head string
	switch b.State {
	case entity.BatchCompleted:
		head = "🧩 <b>Батч завершён</b> ✅"
	case entity.BatchStopped:
		head = "🧩 <b>Батч остановлен</b> ⏹"
	case entity.BatchExpired:
		head = "🧩 <b>Батч закрыт</b>: пауза дольше 4 ч"
	default:
		head = "🧩 <b>Батч</b>"
		if b.Preset != "" {
			head += " · " + html.EscapeString(b.Preset)
		}
		head += fmt.Sprintf(" · %d/%d", b.Current+1, len(b.Steps))
		if b.State == entity.BatchPaused {
			head += " · ⏸ на паузе"
		}
	}

	lines := append([]string{head}, batchStepLines(b)...)
	for _, step := range b.Steps {
		if step.DebtShare > 0 {
			lines = append(lines, fmt.Sprintf("💳 %d%% в долг", b.Steps[0].DebtShare))
			break
		}
	}
	return strings.Join(lines, "\n")
}

func batchStepLines(b entity.Batch) []string {
	lines := make([]string, 0, len(b.Steps))
	for i, step := range b.Steps {
		name := html.EscapeString(step.TaskName)
		current := i == b.Current
		switch {
		case step.State == entity.StepDone:
			lines = append(lines, "✅ "+endedStep(name, step))
		case step.State == entity.StepSkipped:
			lines = append(lines, "⏭ "+endedStep(name, step))
		case step.State == entity.StepStopped:
			lines = append(lines, "⏹ "+endedStep(name, step))
		case current && b.State == entity.BatchRunning:
			line := fmt.Sprintf("▶️ %s — %d мин", name, step.Minutes)
			if !step.DeadlineAt.IsZero() {
				line += " · до " + step.DeadlineAt.Local().Format("15:04")
			}
			lines = append(lines, line)
		case current && b.State == entity.BatchPaused:
			lines = append(lines, fmt.Sprintf("⏸ %s — %d из %d мин", name, step.DoneMinutes, step.Minutes))
		default:
			lines = append(lines, fmt.Sprintf("⏳ %s — %d мин", name, step.Minutes))
		}
	}
	return lines
}

func endedStep(name string, step entity.BatchStep) string {
	line := fmt.Sprintf("%s — %d мин", name, step.DoneMinutes)
	if step.DebtMinutes > 0 {
		line += fmt.Sprintf(" · 💳 %d", step.DebtMinutes)
	}
	return line
}

// batchKeyboard is nil for a finished batch: an edit without reply_markup removes the buttons.
func batchKeyboard(b entity.Batch) *tgbotapi.InlineKeyboardMarkup {
	var first tgbotapi.InlineKeyboardButton
	switch b.State {
	case entity.BatchRunning:
		first = tgbotapi.NewInlineKeyboardButtonData("⏸ Пауза", "b_pause:"+b.ID)
	case entity.BatchPaused:
		first = tgbotapi.NewInlineKeyboardButtonData("▶️ Продолжить", "b_resume:"+b.ID)
	default:
		return nil
	}
	keyboard := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			first,
			tgbotapi.NewInlineKeyboardButtonData("⏭ Пропустить шаг", fmt.Sprintf("b_skip:%s:%d", b.ID, b.Current)),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("⏹ Стоп батч", "b_stop:"+b.ID),
		),
	)
	return &keyboard
}

func batchSummaryText(b entity.Batch) string {
	done, minutes := 0, 0
	for _, step := range b.Steps {
		if step.State == entity.StepDone {
			done++
		}
		minutes += step.DoneMinutes
	}

	var head string
	switch b.State {
	case entity.BatchCompleted:
		head = "🎉 Батч завершён"
	case entity.BatchExpired:
		head = "⏹ Батч закрыт, пауза дольше 4 ч"
	default:
		head = "⏹ Батч остановлен"
	}
	head += fmt.Sprintf(": %d/%d шагов, %d мин", done, len(b.Steps), minutes)

	lines := append([]string{head}, batchStepLines(b)...)
	if len(b.ClosedDays) > 0 {
		days := make([]string, len(b.ClosedDays))
		for i, day := range b.ClosedDays {
			days[i] = html.EscapeString(day)
		}
		lines = append(lines, "🎉 День закрыт — "+strings.Join(days, ", "))
	}
	return strings.Join(lines, "\n")
}
