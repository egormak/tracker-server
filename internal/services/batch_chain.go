package services

import (
	"errors"
	"fmt"
	"log/slog"
	"time"
	"tracker-server/internal/domain/entity"
	"tracker-server/internal/notify"
)

const reasonStartFailed = "start_failed"

// The methods in this file run with RunningTaskService.mu held and take no lock.

// ready loads the batch and reports whether one is active; a load error is logged.
func (b *BatchService) ready() bool {
	if err := b.load(); err != nil {
		slog.Error("BatchService: the batch is not available", "error", err)
		return false
	}
	return b.active != nil
}

// isActiveStep reports whether the run belongs to the active batch. While the batch cannot be
// read, a run with a BatchID counts as one, so that the lease does not pause it.
func (b *BatchService) isActiveStep(task entity.RunningTask) bool {
	if task.BatchID == "" {
		return false
	}
	if err := b.load(); err != nil {
		return true
	}
	return b.active != nil && b.active.ID == task.BatchID
}

// isCurrentStep reports whether task is the run of the active batch's current step.
func (b *BatchService) isCurrentStep(task entity.RunningTask) bool {
	if !b.ready() {
		return false
	}
	step := b.active.CurrentStep()
	return step != nil && task.BatchID == b.active.ID && task.TaskName == step.TaskName
}

// stepTask returns the run of the step, running or paused; found is false when there is none
// or the run of that name does not belong to the batch.
func (b *BatchService) stepTask(step *entity.BatchStep) (task entity.RunningTask, found bool, err error) {
	task, err = b.run.st.GetRunningTask(step.TaskName)
	if err != nil {
		return entity.RunningTask{}, false, fmt.Errorf("failed to get task: %w", err)
	}
	if task.TaskName == "" || task.BatchID != b.active.ID {
		return entity.RunningTask{}, false, nil
	}
	return task, true, nil
}

// startStep starts step i. A run of its task left from before (paused or running) is closed
// with its minutes first.
func (b *BatchService) startStep(i int) error {
	step := &b.active.Steps[i]

	leftover, err := b.run.st.GetRunningTask(step.TaskName)
	if err != nil {
		return fmt.Errorf("failed to get task: %w", err)
	}
	if leftover.TaskName != "" {
		if _, err := b.run.stopTaskLocked(step.TaskName, stopOptions{cause: stopByBatch, reason: "batch_leftover", quiet: true}); err != nil {
			return err
		}
	}

	task, err := b.run.startLocked(StartOptions{
		TaskName:       step.TaskName,
		TargetDuration: step.Minutes,
		Client:         b.active.Client,
		Origin:         OriginBatch,
		DebtShare:      step.DebtShare,
		BatchID:        b.active.ID,
	})
	if err != nil {
		return err
	}

	step.State = entity.StepRunning
	step.StartedAt = task.StartTime
	step.DeadlineAt = task.DeadlineAt
	slog.Info(fmt.Sprintf("BatchService: step %d/%d started: %s %d min", i+1, len(b.active.Steps), step.TaskName, step.Minutes))
	return nil
}

// advance goes to the next step; the current one is already marked. A step that could not be
// started stays waiting and tick tries again.
func (b *BatchService) advance() {
	for {
		b.active.Current++
		step := b.active.CurrentStep()
		if step == nil {
			b.finish(entity.BatchCompleted, "completed")
			return
		}
		b.save()
		err := b.startStep(b.active.Current)
		if errors.Is(err, ErrTaskUnknown) {
			slog.Warn("BatchService: step skipped, its task is not in the task list", "task", step.TaskName)
			step.State = entity.StepSkipped
			continue
		}
		if err != nil {
			slog.Error("BatchService: failed to start the step", "task", step.TaskName, "error", err)
		}
		break
	}
	b.save()
	b.showCard(b.active)
}

// onStepStopped is told about every stop. Only the current step's run matters: its minutes are
// taken, and the cause decides whether the chain goes on.
func (b *BatchService) onStepStopped(task entity.RunningTask, record entity.TaskRecord, elapsed time.Duration, closedDays []entity.DayClosedEvent, cause stopCause) {
	if !b.isCurrentStep(task) {
		return
	}
	step := b.active.CurrentStep()
	step.DoneMinutes = record.TimeDuration
	step.DebtMinutes = 0
	for _, part := range record.Split {
		if part.Kind == entity.SplitDebt {
			step.DebtMinutes += part.Minutes
		}
	}
	step.EndedAt = b.nowFunc()
	for _, ev := range closedDays {
		b.addClosedDay(dayFullRu(ev.Day))
	}

	switch cause {
	case stopByWatchdog:
		step.State = entity.StepDone
		b.advance()
	case stopByClient:
		target := time.Duration(task.TargetDuration) * time.Minute
		if target > 0 && elapsed+batchTargetSlack >= target {
			step.State = entity.StepDone
			b.advance()
			return
		}
		step.State = entity.StepStopped
		b.finish(entity.BatchStopped, "stopped")
	case stopBySwitch:
		step.State = entity.StepStopped
		b.finish(entity.BatchStopped, "switched")
	case stopByBatch:
		// The batch stopped the run itself and goes on from there.
	}
}

func (b *BatchService) addClosedDay(day string) {
	for _, d := range b.active.ClosedDays {
		if d == day {
			return
		}
	}
	b.active.ClosedDays = append(b.active.ClosedDays, day)
}

// beforeManualStart ends the batch when a client starts another task.
func (b *BatchService) beforeManualStart(taskName string) error {
	if !b.ready() {
		return nil
	}
	step := b.active.CurrentStep()
	if step == nil || step.TaskName == taskName {
		return nil
	}
	_, found, err := b.stepTask(step)
	if err != nil {
		return err
	}
	if found {
		_, err := b.run.stopTaskLocked(step.TaskName, stopOptions{cause: stopBySwitch, reason: "switched"})
		return err
	}
	step.State = entity.StepStopped
	step.EndedAt = b.nowFunc()
	b.finish(entity.BatchStopped, "switched")
	return nil
}

func (b *BatchService) onPaused(task entity.RunningTask) {
	if b.isCurrentStep(task) {
		b.pauseBatch(task, b.nowFunc())
	}
}

func (b *BatchService) pauseBatch(task entity.RunningTask, now time.Time) {
	b.active.State = entity.BatchPaused
	b.active.PausedAt = now
	b.active.CurrentStep().DoneMinutes = task.Accumulated
	b.save()
	b.showCard(b.active)
}

func (b *BatchService) onResumed(task entity.RunningTask) {
	if !b.isCurrentStep(task) {
		return
	}
	b.active.State = entity.BatchRunning
	b.active.PausedAt = time.Time{}
	b.active.CurrentStep().DeadlineAt = task.DeadlineAt
	b.save()
	b.showCard(b.active)
}

func (b *BatchService) onAdjusted(task entity.RunningTask) {
	if !b.isCurrentStep(task) {
		return
	}
	step := b.active.CurrentStep()
	step.Minutes = task.TargetDuration
	step.DeadlineAt = task.DeadlineAt
	b.save()
	b.showCard(b.active)
}

// finish ends the batch: the card loses its buttons and a summary is sent.
func (b *BatchService) finish(state, reason string) {
	batch := b.active
	batch.State = state
	batch.EndReason = reason
	batch.EndedAt = b.nowFunc()
	if !b.store(*batch) {
		final := copyBatch(*batch)
		b.unsaved = &final
	}
	b.active = nil
	b.dirty = false

	if reason != reasonStartFailed {
		b.showCard(batch)
		if b.nt != nil {
			if err := b.nt.SendBatchSummary(*batch); err != nil {
				slog.Error("BatchService: failed to send the batch summary", "batch", batch.ID, "error", err)
			}
		}
	}

	done := 0
	for _, step := range batch.Steps {
		if step.State == entity.StepDone {
			done++
		}
	}
	slog.Info(fmt.Sprintf("BatchService: batch %s finished: %s, %d of %d steps done", batch.ID, reason, done, len(batch.Steps)))
}

// showCard edits the batch card, or sends it when there is none yet or the old one is gone.
func (b *BatchService) showCard(batch *entity.Batch) {
	if b.nt == nil {
		return
	}
	if batch.TelegramMessageID != 0 {
		err := b.nt.EditBatchCard(batch.TelegramMessageID, *batch)
		if err == nil {
			return
		}
		if !errors.Is(err, notify.ErrMessageGone) {
			slog.Error("BatchService: failed to edit the batch card", "batch", batch.ID, "error", err)
			return
		}
	}

	msgID, err := b.nt.SendBatchCard(*batch)
	if err != nil {
		slog.Error("BatchService: failed to send the batch card", "batch", batch.ID, "error", err)
		return
	}
	batch.TelegramMessageID = msgID
	if batch == b.active {
		b.save()
	}
}

// tick is called by the watchdog after its own rules. It retries what failed, closes a batch
// that was paused for too long and brings the batch back in line with its run after a restart.
func (b *BatchService) tick(now time.Time) {
	if b.unsaved != nil && b.store(*b.unsaved) {
		b.unsaved = nil
	}
	if !b.ready() {
		return
	}
	if b.dirty {
		b.save()
	}
	step := b.active.CurrentStep()
	if step == nil {
		return
	}
	task, found, err := b.stepTask(step)
	if err != nil {
		slog.Error("BatchService: failed to read the step's run", "task", step.TaskName, "error", err)
		return
	}

	switch step.State {
	case entity.StepWaiting:
		b.tickWaiting(step, task, found, now)
	case entity.StepRunning:
		b.tickRunning(step, task, found, now)
	}
}

func (b *BatchService) tickWaiting(step *entity.BatchStep, task entity.RunningTask, found bool, now time.Time) {
	if found {
		step.State = entity.StepRunning
		step.StartedAt = task.StartTime
		step.DeadlineAt = task.DeadlineAt
		b.save()
		b.showCard(b.active)
		return
	}
	err := b.startStep(b.active.Current)
	if errors.Is(err, ErrTaskUnknown) {
		slog.Warn("BatchService: step skipped, its task is not in the task list", "task", step.TaskName)
		step.State = entity.StepSkipped
		step.EndedAt = now
		b.advance()
		return
	}
	if err != nil {
		slog.Error("BatchService: failed to start the step", "task", step.TaskName, "error", err)
	}
	b.save()
	b.showCard(b.active)
}

func (b *BatchService) tickRunning(step *entity.BatchStep, task entity.RunningTask, found bool, now time.Time) {
	if !found {
		slog.Warn("BatchService: the step's run is gone, going on with the next step", "task", step.TaskName)
		step.State = entity.StepDone
		step.EndedAt = now
		b.active.State = entity.BatchRunning
		b.active.PausedAt = time.Time{}
		b.advance()
		return
	}

	if !task.IsRunning {
		if b.active.State != entity.BatchPaused {
			b.pauseBatch(task, now)
			return
		}
		if now.Sub(b.active.PausedAt) <= BatchPauseLimit {
			return
		}
		if _, err := b.run.stopTaskLocked(step.TaskName, stopOptions{cause: stopByBatch, reason: "batch_pause_limit"}); err != nil {
			slog.Error("BatchService: failed to close the paused step", "task", step.TaskName, "error", err)
			return
		}
		step.State = entity.StepStopped
		b.finish(entity.BatchExpired, "pause_limit")
		return
	}

	if b.active.State == entity.BatchPaused {
		b.onResumed(task)
	}
}
