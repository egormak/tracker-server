package entity

import "time"

// Batch states.
const (
	BatchRunning   = "running"
	BatchPaused    = "paused"
	BatchCompleted = "completed"
	BatchStopped   = "stopped"
	BatchExpired   = "expired"
)

// Batch step states.
const (
	StepWaiting = "waiting"
	StepRunning = "running"
	StepDone    = "done"
	StepSkipped = "skipped"
	StepStopped = "stopped"
)

// BatchStep is one sprint of a batch.
type BatchStep struct {
	TaskName    string    `bson:"task_name" json:"task_name"`
	Minutes     int       `bson:"minutes" json:"minutes"`       // target minutes
	DebtShare   int       `bson:"debt_share" json:"debt_share"` // % of the step sent to the task's past debt on stop
	State       string    `bson:"state" json:"state"`
	DoneMinutes int       `bson:"done_minutes" json:"done_minutes"`
	DebtMinutes int       `bson:"debt_minutes" json:"debt_minutes"` // minutes that paid past debt
	StartedAt   time.Time `bson:"started_at,omitempty" json:"started_at,omitzero"`
	EndedAt     time.Time `bson:"ended_at,omitempty" json:"ended_at,omitzero"`
	DeadlineAt  time.Time `bson:"deadline_at,omitempty" json:"deadline_at,omitzero"`
}

// Batch is a frozen chain of steps that the server runs to the end.
type Batch struct {
	ID                string      `bson:"_id" json:"id"`
	Preset            string      `bson:"preset" json:"preset"`
	State             string      `bson:"state" json:"state"`
	Client            string      `bson:"client" json:"client"` // client that started the batch
	EndReason         string      `bson:"end_reason,omitempty" json:"end_reason,omitempty"`
	Steps             []BatchStep `bson:"steps" json:"steps"`
	Current           int         `bson:"current" json:"current"`
	StartedAt         time.Time   `bson:"started_at,omitempty" json:"started_at,omitzero"`
	EndedAt           time.Time   `bson:"ended_at,omitempty" json:"ended_at,omitzero"`
	PausedAt          time.Time   `bson:"paused_at,omitempty" json:"paused_at,omitzero"`
	TelegramMessageID int         `bson:"telegram_message_id" json:"telegram_message_id"`
	ClosedDays        []string    `bson:"closed_days,omitempty" json:"closed_days,omitempty"`
}

// Active reports whether the batch still runs or is paused.
func (b Batch) Active() bool {
	return b.State == BatchRunning || b.State == BatchPaused
}

// CurrentStep points at the current step; nil when Current is out of range.
func (b Batch) CurrentStep() *BatchStep {
	if b.Current < 0 || b.Current >= len(b.Steps) {
		return nil
	}
	return &b.Steps[b.Current]
}

// BatchPreset is a named set of batch parameters.
type BatchPreset struct {
	Name          string    `bson:"name" json:"name"`
	Anchor        string    `bson:"anchor" json:"anchor"`
	AnchorMinutes int       `bson:"anchor_minutes" json:"anchor_minutes"`
	StepMinutes   int       `bson:"step_minutes" json:"step_minutes"`
	DebtShare     int       `bson:"debt_share" json:"debt_share"`
	Tasks         int       `bson:"tasks" json:"tasks"`
	UpdatedAt     time.Time `bson:"updated_at" json:"updated_at"`
}
