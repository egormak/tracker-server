package services

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"tracker-server/internal/domain/entity"
	"tracker-server/internal/notify"
	"tracker-server/internal/storage"
)

type BatchStorage interface {
	SaveBatch(batch entity.Batch) error
	GetActiveBatch() (entity.Batch, bool, error)
	ListBatchPresets() ([]entity.BatchPreset, error)
	GetBatchPreset(name string) (entity.BatchPreset, bool, error)
	SaveBatchPreset(preset entity.BatchPreset) error
	DeleteBatchPreset(name string) (bool, error)
}

// EveningCandidates ranks the tasks a batch takes after its anchor.
type EveningCandidates interface {
	GetEveningFocus(category string, timeOverride int) (entity.EveningFocusResponse, error)
}

// BatchPauseLimit is how long a batch may stay paused before it is closed.
const BatchPauseLimit = 4 * time.Hour

const (
	// batchTargetSlack: a client's stop this close to the step's target is the step's end.
	batchTargetSlack   = 5 * time.Second
	batchMaxTasks      = 10
	batchMaxMinutes    = 480
	presetNameMaxBytes = 48 // a preset name goes into a Telegram button's callback_data
)

var (
	ErrBatchActive    = errors.New("a batch is already running")
	ErrNoBatch        = errors.New("no batch is running")
	ErrBatchMoved     = errors.New("the batch has moved on")
	ErrPresetNotFound = errors.New("preset not found")
	ErrBatchInvalid   = errors.New("invalid batch")
)

// BatchStartRequest starts a batch by preset name or by the fields themselves.
type BatchStartRequest struct {
	Preset        string
	Anchor        string
	AnchorMinutes int // 0 = StepMinutes
	StepMinutes   int
	DebtShare     int // 0–100
	Tasks         int // steps in all, the anchor included
	Client        string
}

// BatchRef is what the caller saw; an action on a batch or step that moved on is refused.
type BatchRef struct {
	BatchID string
	Step    *int
}

// BatchService runs a chain of steps on the server. It shares the lock of RunningTaskService:
// Start, Status, Skip and Stop take it, the hooks in batch_chain.go are called with it held.
type BatchService struct {
	run     *RunningTaskService
	st      BatchStorage
	evening EveningCandidates
	nt      notify.Notify
	nowFunc func() time.Time

	active *entity.Batch // nil when no batch is active
	loaded bool          // active was read from storage
	dirty  bool          // active has changes the storage did not accept
	// unsaved is a finished batch the storage did not accept; tick saves it again, so that a
	// restart does not find it still running.
	unsaved *entity.Batch
}

func NewBatchService(run *RunningTaskService, st BatchStorage, evening EveningCandidates, nt notify.Notify) *BatchService {
	b := &BatchService{run: run, st: st, evening: evening, nt: nt, nowFunc: time.Now}
	run.SetBatch(b)
	return b
}

// Start picks the steps, freezes them and starts the first one.
func (b *BatchService) Start(req BatchStartRequest) (entity.Batch, error) {
	if req.Preset != "" {
		preset, found, err := b.st.GetBatchPreset(req.Preset)
		if err != nil {
			return entity.Batch{}, fmt.Errorf("get batch preset: %w", err)
		}
		if !found {
			return entity.Batch{}, ErrPresetNotFound
		}
		req.Anchor, req.AnchorMinutes = preset.Anchor, preset.AnchorMinutes
		req.StepMinutes, req.DebtShare, req.Tasks = preset.StepMinutes, preset.DebtShare, preset.Tasks
	}
	if err := validateBatch(req.Anchor, req.AnchorMinutes, req.StepMinutes, req.DebtShare, req.Tasks); err != nil {
		return entity.Batch{}, err
	}

	focus, err := b.evening.GetEveningFocus("", req.StepMinutes)
	if err != nil {
		return entity.Batch{}, fmt.Errorf("get evening candidates: %w", err)
	}

	b.run.mu.Lock()
	defer b.run.mu.Unlock()

	if err := b.load(); err != nil {
		return entity.Batch{}, err
	}
	if b.active != nil {
		return entity.Batch{}, ErrBatchActive
	}
	if !b.isKnown(req.Anchor) {
		return entity.Batch{}, fmt.Errorf("task %q %w", req.Anchor, ErrTaskUnknown)
	}

	id, err := newBatchID()
	if err != nil {
		return entity.Batch{}, fmt.Errorf("make a batch id: %w", err)
	}
	batch := &entity.Batch{
		ID:        id,
		Preset:    req.Preset,
		State:     entity.BatchRunning,
		Client:    req.Client,
		Steps:     BuildSteps(focus.Candidates, b.isKnown, req.Anchor, req.AnchorMinutes, req.StepMinutes, req.DebtShare, req.Tasks),
		StartedAt: b.nowFunc(),
	}
	b.active = batch
	b.save()

	if err := b.startStep(0); err != nil {
		b.finish(entity.BatchStopped, reasonStartFailed)
		return entity.Batch{}, err
	}
	b.save()
	b.showCard(batch)
	return copyBatch(*batch), nil
}

// Status returns the active batch; found is false when there is none.
func (b *BatchService) Status() (entity.Batch, bool, error) {
	b.run.mu.Lock()
	defer b.run.mu.Unlock()

	if err := b.load(); err != nil {
		return entity.Batch{}, false, err
	}
	if b.active == nil {
		return entity.Batch{}, false, nil
	}
	return copyBatch(*b.active), true, nil
}

// Skip records the current step's minutes and starts the next step.
func (b *BatchService) Skip(ref BatchRef) (entity.Batch, error) {
	return b.endStep(ref, "batch_skip", func(step *entity.BatchStep) {
		step.State = entity.StepSkipped
		b.active.State = entity.BatchRunning
		b.active.PausedAt = time.Time{}
		b.advance()
	})
}

// Stop records the current step's minutes and ends the batch.
func (b *BatchService) Stop(ref BatchRef) (entity.Batch, error) {
	return b.endStep(ref, "batch_stop", func(step *entity.BatchStep) {
		step.State = entity.StepStopped
		b.finish(entity.BatchStopped, "stopped")
	})
}

// endStep checks ref, stops the current step's run and hands the step to then. It returns the
// batch after that.
func (b *BatchService) endStep(ref BatchRef, reason string, then func(step *entity.BatchStep)) (entity.Batch, error) {
	b.run.mu.Lock()
	defer b.run.mu.Unlock()

	if err := b.load(); err != nil {
		return entity.Batch{}, err
	}
	batch := b.active
	if batch == nil {
		return entity.Batch{}, ErrNoBatch
	}
	if ref.BatchID != "" && ref.BatchID != batch.ID {
		return entity.Batch{}, ErrBatchMoved
	}
	if ref.Step != nil && *ref.Step != batch.Current {
		return entity.Batch{}, ErrBatchMoved
	}
	step := batch.CurrentStep()
	if step == nil {
		return entity.Batch{}, ErrBatchMoved
	}

	_, running, err := b.stepTask(step)
	if err != nil {
		return entity.Batch{}, err
	}
	if running {
		if _, err := b.run.stopTaskLocked(step.TaskName, stopOptions{cause: stopByBatch, reason: reason}); err != nil {
			return entity.Batch{}, err
		}
	}
	step.EndedAt = b.nowFunc()
	then(step)
	return copyBatch(*batch), nil
}

// Presets lists the saved presets by name.
func (b *BatchService) Presets() ([]entity.BatchPreset, error) {
	return b.st.ListBatchPresets()
}

// SavePreset stores the preset, replacing the one with the same name.
func (b *BatchService) SavePreset(preset entity.BatchPreset) (entity.BatchPreset, error) {
	if err := validatePresetName(preset.Name); err != nil {
		return entity.BatchPreset{}, err
	}
	if err := validateBatch(preset.Anchor, preset.AnchorMinutes, preset.StepMinutes, preset.DebtShare, preset.Tasks); err != nil {
		return entity.BatchPreset{}, err
	}
	preset.UpdatedAt = b.nowFunc().UTC()
	if err := b.st.SaveBatchPreset(preset); err != nil {
		return entity.BatchPreset{}, fmt.Errorf("save batch preset: %w", err)
	}
	return preset, nil
}

// DeletePreset deletes the preset; an unknown name is ErrPresetNotFound.
func (b *BatchService) DeletePreset(name string) error {
	deleted, err := b.st.DeleteBatchPreset(name)
	if err != nil {
		return fmt.Errorf("delete batch preset: %w", err)
	}
	if !deleted {
		return ErrPresetNotFound
	}
	return nil
}

// BuildSteps returns the batch's steps: the anchor first, then the candidates in their order
// without the anchor and without the unknown ones, tasks steps at most.
func BuildSteps(candidates []entity.EveningFocusCandidate, known func(string) bool, anchor string, anchorMinutes, stepMinutes, debtShare, tasks int) []entity.BatchStep {
	if anchorMinutes == 0 {
		anchorMinutes = stepMinutes
	}
	steps := []entity.BatchStep{{TaskName: anchor, Minutes: anchorMinutes, DebtShare: debtShare, State: entity.StepWaiting}}
	for _, c := range candidates {
		if len(steps) >= tasks {
			break
		}
		if strings.EqualFold(c.TaskName, anchor) || !known(c.TaskName) {
			continue
		}
		steps = append(steps, entity.BatchStep{TaskName: c.TaskName, Minutes: stepMinutes, DebtShare: debtShare, State: entity.StepWaiting})
	}
	return steps
}

func validateBatch(anchor string, anchorMinutes, stepMinutes, debtShare, tasks int) error {
	switch {
	case strings.TrimSpace(anchor) == "":
		return fmt.Errorf("%w: anchor is required", ErrBatchInvalid)
	case stepMinutes < 1 || stepMinutes > batchMaxMinutes:
		return fmt.Errorf("%w: step_minutes must be 1–%d", ErrBatchInvalid, batchMaxMinutes)
	case anchorMinutes < 0 || anchorMinutes > batchMaxMinutes:
		return fmt.Errorf("%w: anchor_minutes must be 0–%d", ErrBatchInvalid, batchMaxMinutes)
	case debtShare < 0 || debtShare > 100:
		return fmt.Errorf("%w: debt_share must be 0–100", ErrBatchInvalid)
	case tasks < 1 || tasks > batchMaxTasks:
		return fmt.Errorf("%w: tasks must be 1–%d", ErrBatchInvalid, batchMaxTasks)
	}
	return nil
}

func validatePresetName(name string) error {
	switch {
	case strings.TrimSpace(name) != name:
		return fmt.Errorf("%w: the name has a leading or trailing space", ErrBatchInvalid)
	case strings.ContainsAny(name, "\r\n"):
		return fmt.Errorf("%w: the name has a newline", ErrBatchInvalid)
	case len(name) < 1 || len(name) > presetNameMaxBytes:
		return fmt.Errorf("%w: the name must be 1–%d bytes", ErrBatchInvalid, presetNameMaxBytes)
	}
	return nil
}

// isKnown reports whether the task is in the task list. As on a timer start, only a definite
// "not found" counts; another storage error does not.
func (b *BatchService) isKnown(taskName string) bool {
	_, err := b.run.st.GetRole(taskName)
	return !errors.Is(err, storage.ErrTaskNotFound)
}

func newBatchID() (string, error) {
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func copyBatch(b entity.Batch) entity.Batch {
	b.Steps = append([]entity.BatchStep(nil), b.Steps...)
	b.ClosedDays = append([]string(nil), b.ClosedDays...)
	return b
}

// load reads the active batch on the first use and again after an error.
func (b *BatchService) load() error {
	if b.loaded {
		return nil
	}
	batch, found, err := b.st.GetActiveBatch()
	if err != nil {
		return fmt.Errorf("load the active batch: %w", err)
	}
	if found {
		b.active = &batch
	}
	b.loaded = true
	return nil
}

// save stores the active batch; on an error tick saves it again.
func (b *BatchService) save() {
	b.dirty = !b.store(*b.active)
}

func (b *BatchService) store(batch entity.Batch) bool {
	if err := b.st.SaveBatch(batch); err != nil {
		slog.Error("BatchService: failed to save the batch", "batch", batch.ID, "error", err)
		return false
	}
	return true
}
