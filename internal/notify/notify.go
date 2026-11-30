package notify

import (
	"errors"
	"tracker-server/internal/domain/entity"
)

// ErrMessageGone means the message to edit no longer exists or can't be edited.
var ErrMessageGone = errors.New("message to edit is gone")

type Notify interface {
	SendMessageStart(taskName string) (int, error)
	SendMessageStop(taskName string, timeDone int, msgID int, timeEnd string) error
	SendMessageCompletion(taskName string, timeDone int, todayDone int, targetDuration int, remainingTasks []string, nextTask string, msgID int, breakOptions []entity.BreakOption, notes []string) error
	SendCustomMessage(message string) error
	// DeleteMessage removes a card, e.g. the start card of a run too short to record.
	DeleteMessage(msgID int) error
	// SendMessageReminder posts a "still running" card with pause/stop buttons and removes the
	// previous one (prevMsgID, 0 = none). It returns the new card's ID.
	SendMessageReminder(taskName string, elapsedMin int, targetMin int, prevMsgID int) (int, error)
	// SendBatchCard posts the batch card and returns its message ID.
	SendBatchCard(b entity.Batch) (int, error)
	// EditBatchCard rewrites the card msgID. A deleted or no longer editable card is ErrMessageGone.
	EditBatchCard(msgID int, b entity.Batch) error
	// SendBatchSummary posts the final summary of a batch.
	SendBatchSummary(b entity.Batch) error
}
