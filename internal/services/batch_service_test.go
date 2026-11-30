package services

import (
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
	"tracker-server/internal/domain/entity"
	"tracker-server/internal/notify"
)

// mockBatchStorage stores deep copies, like a database would.
type mockBatchStorage struct {
	batches map[string]entity.Batch
	presets map[string]entity.BatchPreset
	saveErr error
	loadErr error
}

func newMockBatchStorage() *mockBatchStorage {
	return &mockBatchStorage{batches: map[string]entity.Batch{}, presets: map[string]entity.BatchPreset{}}
}

func (m *mockBatchStorage) SaveBatch(b entity.Batch) error {
	if m.saveErr != nil {
		return m.saveErr
	}
	m.batches[b.ID] = snapshotBatch(b)
	return nil
}

func (m *mockBatchStorage) GetActiveBatch() (entity.Batch, bool, error) {
	if m.loadErr != nil {
		return entity.Batch{}, false, m.loadErr
	}
	for _, b := range m.batches {
		if b.Active() {
			return snapshotBatch(b), true, nil
		}
	}
	return entity.Batch{}, false, nil
}

func (m *mockBatchStorage) ListBatchPresets() ([]entity.BatchPreset, error) {
	out := []entity.BatchPreset{}
	for _, p := range m.presets {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *mockBatchStorage) GetBatchPreset(name string) (entity.BatchPreset, bool, error) {
	p, ok := m.presets[name]
	return p, ok, nil
}

func (m *mockBatchStorage) SaveBatchPreset(p entity.BatchPreset) error {
	m.presets[p.Name] = p
	return nil
}

func (m *mockBatchStorage) DeleteBatchPreset(name string) (bool, error) {
	_, ok := m.presets[name]
	delete(m.presets, name)
	return ok, nil
}

type fakeEvening struct{ names []string }

func (f fakeEvening) GetEveningFocus(string, int) (entity.EveningFocusResponse, error) {
	var resp entity.EveningFocusResponse
	for _, name := range f.names {
		resp.Candidates = append(resp.Candidates, entity.EveningFocusCandidate{TaskName: name})
	}
	return resp, nil
}

var eveningNames = []string{"video", "telegram", "games", "movies"}

type batchEnv struct {
	t     *testing.T
	tasks *MockRunningTaskStorage
	st    *mockBatchStorage
	nt    *mockRunningTaskNotify
	usage *mockDigestStore
	run   *RunningTaskService
	batch *BatchService
}

func newBatchEnv(t *testing.T) *batchEnv {
	e := &batchEnv{
		t:     t,
		tasks: NewMockRunningTaskStorage(),
		st:    newMockBatchStorage(),
		nt:    &mockRunningTaskNotify{},
		usage: newMockDigestStore(),
	}
	e.restart()
	return e
}

// restart replaces the services over the same storages, as a server restart does.
func (e *batchEnv) restart() {
	e.run = NewRunningTaskService(e.tasks, e.nt)
	e.run.SetUsageService(NewUsageService(e.usage))
	e.batch = NewBatchService(e.run, e.st, fakeEvening{names: eveningNames}, e.nt)
}

func request() BatchStartRequest {
	return BatchStartRequest{Anchor: "home_task", AnchorMinutes: 40, StepMinutes: 25, DebtShare: 80, Tasks: 3, Client: "bot"}
}

func (e *batchEnv) start() entity.Batch {
	e.t.Helper()
	b, err := e.batch.Start(request())
	if err != nil {
		e.t.Fatalf("start the batch: %v", err)
	}
	return b
}

func (e *batchEnv) tick() { NewTimerWatchdog(e.run).checkRunningTasks() }

// age moves the start of the run d into the past.
func (e *batchEnv) age(name string, d time.Duration) {
	e.t.Helper()
	task, ok := e.tasks.tasks[name]
	if !ok {
		e.t.Fatalf("%s is not among the runs %v", name, e.tasks.tasks)
	}
	task.StartTime = task.StartTime.Add(-d)
	e.tasks.tasks[name] = task
}

// status is the active batch; it fails the test when there is none.
func (e *batchEnv) status() entity.Batch {
	e.t.Helper()
	b, found, err := e.batch.Status()
	if err != nil || !found {
		e.t.Fatalf("status: found %v, err %v", found, err)
	}
	return b
}

// stored is the batch in the storage by id.
func (e *batchEnv) stored(id string) entity.Batch {
	e.t.Helper()
	b, ok := e.st.batches[id]
	if !ok {
		e.t.Fatalf("batch %s is not stored", id)
	}
	return b
}

func (e *batchEnv) wantNoActive() {
	e.t.Helper()
	if _, found, err := e.batch.Status(); found || err != nil {
		e.t.Errorf("expected no active batch, found %v, err %v", found, err)
	}
}

// wantRuns checks the names of the stored runs.
func (e *batchEnv) wantRuns(names ...string) {
	e.t.Helper()
	got := []string{}
	for name := range e.tasks.tasks {
		got = append(got, name)
	}
	sort.Strings(got)
	sort.Strings(names)
	if len(got) != len(names) || (len(got) > 0 && !reflect.DeepEqual(got, names)) {
		e.t.Errorf("runs = %v, want %v", got, names)
	}
}

// wantRecords checks the records as "task minutes", in order.
func (e *batchEnv) wantRecords(want ...entity.TaskRecord) {
	e.t.Helper()
	if len(e.tasks.records) != len(want) {
		e.t.Fatalf("records = %+v, want %d", e.tasks.records, len(want))
	}
	for i, w := range want {
		if got := e.tasks.records[i]; got.Name != w.Name || got.TimeDuration != w.TimeDuration {
			e.t.Errorf("record %d = %s %d min, want %s %d min", i, got.Name, got.TimeDuration, w.Name, w.TimeDuration)
		}
	}
}

func rec(name string, minutes int) entity.TaskRecord {
	return entity.TaskRecord{Name: name, TimeDuration: minutes}
}

func states(b entity.Batch) string {
	out := make([]string, len(b.Steps))
	for i, s := range b.Steps {
		out[i] = s.State
	}
	return strings.Join(out, ",")
}

func wantStates(t *testing.T, b entity.Batch, want string) {
	t.Helper()
	if got := states(b); got != want {
		t.Errorf("step states = %s, want %s", got, want)
	}
}

func TestBuildSteps(t *testing.T) {
	candidates := func(names ...string) (out []entity.EveningFocusCandidate) {
		for _, n := range names {
			out = append(out, entity.EveningFocusCandidate{TaskName: n})
		}
		return out
	}
	known := func(name string) bool { return name != "ghost" }
	list := func(steps []entity.BatchStep) (out []string) {
		for _, s := range steps {
			if s.State != entity.StepWaiting || s.DebtShare != 80 {
				t.Errorf("step %+v must wait with share 80", s)
			}
			out = append(out, s.TaskName)
		}
		return out
	}

	steps := BuildSteps(candidates("video", "Home_Task", "ghost", "telegram", "games"), known, "home_task", 40, 25, 80, 3)
	if got, want := list(steps), []string{"home_task", "video", "telegram"}; !reflect.DeepEqual(got, want) {
		t.Errorf("steps = %v, want %v", got, want)
	}
	if steps[0].Minutes != 40 || steps[1].Minutes != 25 || steps[2].Minutes != 25 {
		t.Errorf("minutes = %d, %d, %d, want 40, 25, 25", steps[0].Minutes, steps[1].Minutes, steps[2].Minutes)
	}

	if got := list(BuildSteps(candidates("video"), known, "home_task", 40, 25, 80, 5)); len(got) != 2 {
		t.Errorf("fewer candidates than tasks: %v, want 2 steps", got)
	}
	if got := BuildSteps(nil, known, "home_task", 0, 25, 80, 1); len(got) != 1 || got[0].Minutes != 25 {
		t.Errorf("anchor minutes 0 must be the step minutes, got %+v", got)
	}
}

func TestBatch_RunsAllStepsToTheEnd(t *testing.T) {
	e := newBatchEnv(t)
	b := e.start()
	wantStates(t, b, "running,waiting,waiting")
	e.wantRuns("home_task")

	e.age("home_task", 39*time.Minute)
	e.tick()
	e.wantRuns("home_task") // not yet

	e.age("home_task", time.Minute)
	e.tick()
	e.wantRuns("video")
	wantStates(t, e.status(), "done,running,waiting")

	e.age("video", 25*time.Minute)
	e.tick()
	e.wantRuns("telegram")

	e.age("telegram", 25*time.Minute)
	e.tick()
	e.wantRuns()
	e.wantNoActive()
	e.wantRecords(rec("home_task", 40), rec("video", 25), rec("telegram", 25))

	final := e.stored(b.ID)
	wantStates(t, final, "done,done,done")
	if final.State != entity.BatchCompleted || final.EndReason != "completed" || final.EndedAt.IsZero() {
		t.Errorf("final batch = %+v", final)
	}
	if len(e.nt.batchCards) != 1 || len(e.nt.batchSummaries) != 1 {
		t.Errorf("cards %d, summaries %d, want 1 and 1", len(e.nt.batchCards), len(e.nt.batchSummaries))
	}
	for _, edit := range e.nt.batchEdits {
		if edit.MsgID != 500 {
			t.Errorf("edited message %d, want 500", edit.MsgID)
		}
	}
	if last := e.nt.batchEdits[len(e.nt.batchEdits)-1]; last.Batch.State != entity.BatchCompleted {
		t.Errorf("last edit state = %s", last.Batch.State)
	}
	if len(e.nt.startCalls)+len(e.nt.completionCalls)+len(e.nt.reminderCalls) != 0 {
		t.Errorf("start %v, completion %v, reminder %v: want none", e.nt.startCalls, e.nt.completionCalls, e.nt.reminderCalls)
	}

	// The batch ended, so a new one can start.
	e.start()
}

func TestBatch_StepsCarryOriginShareAndClient(t *testing.T) {
	e := newBatchEnv(t)
	b := e.start()
	if got := e.usage.count(UsageStartBatch, "bot"); got != 1 {
		t.Errorf("start_batch/bot = %d, want 1", got)
	}
	task := e.tasks.tasks["home_task"]
	if task.DebtShare != 80 || task.BatchID != b.ID || task.RunClient != "bot" {
		t.Errorf("run = share %d, batch %q, client %q", task.DebtShare, task.BatchID, task.RunClient)
	}

	e.age("home_task", 40*time.Minute)
	e.tick()
	if got := e.usage.count(UsageStartBatch, "bot"); got != 2 {
		t.Errorf("start_batch/bot = %d, want 2", got)
	}
	if task := e.tasks.tasks["video"]; task.DebtShare != 80 || task.BatchID != b.ID {
		t.Errorf("second run = share %d, batch %q", task.DebtShare, task.BatchID)
	}
	if got := e.tasks.records[0].SourceDevice; got != "bot" {
		t.Errorf("record source_device = %q, want bot", got)
	}
	if len(b.ID) != 12 {
		t.Errorf("batch id %q, want 12 characters", b.ID)
	}
}

// Minutes that paid past debt and the days they closed are kept for the card and the summary.
func TestBatch_DebtMinutesAndClosedDays(t *testing.T) {
	e := newBatchEnv(t)
	e.run.SetDebtProvider(&fakeDebt{
		items:  map[string][]entity.DebtItem{"home_task": {{TaskName: "home_task", Day: "wednesday", Date: "2 December 2026", Remaining: 20}}},
		closed: map[string]bool{"wednesday": true},
	})
	b := e.start()
	e.age("home_task", 40*time.Minute)
	e.tick()

	got := e.stored(b.ID)
	if got.Steps[0].DoneMinutes != 40 || got.Steps[0].DebtMinutes != 20 {
		t.Errorf("step = %d done, %d debt, want 40 and 20", got.Steps[0].DoneMinutes, got.Steps[0].DebtMinutes)
	}
	if !reflect.DeepEqual(got.ClosedDays, []string{"Среда"}) {
		t.Errorf("closed days = %v, want [Среда]", got.ClosedDays)
	}
}

func TestBatch_EarlyStopByClientEndsBatch(t *testing.T) {
	e := newBatchEnv(t)
	b := e.start()
	e.age("home_task", 30*time.Minute)
	if _, err := e.run.Stop("home_task"); err != nil {
		t.Fatalf("stop: %v", err)
	}

	e.wantRuns()
	e.wantNoActive()
	e.wantRecords(rec("home_task", 30))
	final := e.stored(b.ID)
	wantStates(t, final, "stopped,waiting,waiting")
	if final.State != entity.BatchStopped || final.EndReason != "stopped" || final.Steps[0].DoneMinutes != 30 {
		t.Errorf("final batch = %+v", final)
	}
	e.tick()
	e.wantRuns()
}

func TestBatch_StopAtTargetByClientIsStepEnd(t *testing.T) {
	e := newBatchEnv(t)
	e.start()
	e.age("home_task", 40*time.Minute-3*time.Second)
	if _, err := e.run.Stop("home_task"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	e.wantRuns("video")
	wantStates(t, e.status(), "done,running,waiting")

	// Ten seconds early is an early stop.
	e.age("video", 25*time.Minute-10*time.Second)
	if _, err := e.run.Stop("video"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	e.wantRuns()
	e.wantNoActive()
}

func TestBatch_SeamlessSwitchEndsBatch(t *testing.T) {
	for _, paused := range []bool{false, true} {
		e := newBatchEnv(t)
		b := e.start()
		e.age("home_task", 12*time.Minute)
		if paused {
			if _, err := e.run.Pause("home_task"); err != nil {
				t.Fatalf("pause: %v", err)
			}
		}
		if _, err := e.run.Start("games", "rest", 20, ""); err != nil {
			t.Fatalf("start games: %v", err)
		}

		e.wantRuns("games")
		e.wantNoActive()
		e.wantRecords(rec("home_task", 12))
		final := e.stored(b.ID)
		wantStates(t, final, "stopped,waiting,waiting")
		if final.State != entity.BatchStopped || final.EndReason != "switched" {
			t.Errorf("paused %v: final = %s/%s, want stopped/switched", paused, final.State, final.EndReason)
		}
		e.tick()
		e.wantRuns("games")
	}
}

func TestBatch_UnknownManualStartKeepsBatch(t *testing.T) {
	e := newBatchEnv(t)
	e.tasks.unknownTasks = map[string]bool{"typo": true}
	e.start()
	if _, err := e.run.Start("typo", "", 20, ""); !errors.Is(err, ErrTaskUnknown) {
		t.Fatalf("err = %v, want ErrTaskUnknown", err)
	}
	wantStates(t, e.status(), "running,waiting,waiting")
	e.wantRuns("home_task")
}

func TestBatch_StartOfStepsOwnTaskResumesIt(t *testing.T) {
	e := newBatchEnv(t)
	b := e.start()
	e.age("home_task", 12*time.Minute)
	if _, err := e.run.Pause("home_task"); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if got := e.status(); got.State != entity.BatchPaused || got.Steps[0].DoneMinutes != 12 {
		t.Errorf("after the pause: %s, %d min done", got.State, got.Steps[0].DoneMinutes)
	}
	if _, err := e.run.Start("home_task", "", 20, ""); err != nil {
		t.Fatalf("start: %v", err)
	}
	got := e.status()
	if got.ID != b.ID || got.State != entity.BatchRunning || !got.PausedAt.IsZero() {
		t.Errorf("after the start: id %s, state %s, paused at %v", got.ID, got.State, got.PausedAt)
	}
	e.wantRuns("home_task")
}

func TestBatch_ResumeOfAnotherTaskPausesBatch(t *testing.T) {
	e := newBatchEnv(t)
	e.start()
	e.tasks.tasks["games"] = entity.RunningTask{TaskName: "games", Role: "rest", Accumulated: 5, TargetDuration: 20}
	if _, err := e.run.Resume("games", "bot"); err != nil {
		t.Fatalf("resume: %v", err)
	}
	got := e.status()
	wantStates(t, got, "running,waiting,waiting")
	if got.State != entity.BatchPaused {
		t.Errorf("state = %s, want paused", got.State)
	}
	e.wantRuns("games", "home_task")
	e.wantRecords()
}

func TestBatch_SkipRecordsAndMovesOn(t *testing.T) {
	e := newBatchEnv(t)
	b := e.start()

	// From a running step.
	e.age("home_task", 12*time.Minute)
	zero := 0
	got, err := e.batch.Skip(BatchRef{BatchID: b.ID, Step: &zero})
	if err != nil {
		t.Fatalf("skip: %v", err)
	}
	wantStates(t, got, "skipped,running,waiting")
	if got.Steps[0].DoneMinutes != 12 || got.Current != 1 {
		t.Errorf("skipped step %d min, current %d", got.Steps[0].DoneMinutes, got.Current)
	}
	e.wantRuns("video")

	// From a paused step.
	e.age("video", 7*time.Minute)
	if _, err := e.run.Pause("video"); err != nil {
		t.Fatalf("pause: %v", err)
	}
	got, err = e.batch.Skip(BatchRef{})
	if err != nil {
		t.Fatalf("skip of a paused step: %v", err)
	}
	wantStates(t, got, "skipped,skipped,running")
	if got.State != entity.BatchRunning || !got.PausedAt.IsZero() {
		t.Errorf("after the skip: state %s, paused at %v", got.State, got.PausedAt)
	}
	e.wantRuns("telegram")

	// The last step.
	e.age("telegram", 3*time.Minute)
	got, err = e.batch.Skip(BatchRef{})
	if err != nil {
		t.Fatalf("skip of the last step: %v", err)
	}
	if got.State != entity.BatchCompleted {
		t.Errorf("state = %s, want completed", got.State)
	}
	e.wantRuns()
	e.wantNoActive()
	e.wantRecords(rec("home_task", 12), rec("video", 7), rec("telegram", 3))

	if _, err := e.batch.Skip(BatchRef{}); !errors.Is(err, ErrNoBatch) {
		t.Errorf("skip without a batch: %v, want ErrNoBatch", err)
	}
}

func TestBatch_SkipStaleRefIsRefused(t *testing.T) {
	e := newBatchEnv(t)
	b := e.start()
	one := 1
	for name, ref := range map[string]BatchRef{
		"wrong id":   {BatchID: "000000000000"},
		"wrong step": {BatchID: b.ID, Step: &one},
	} {
		if _, err := e.batch.Skip(ref); !errors.Is(err, ErrBatchMoved) {
			t.Errorf("skip, %s: %v, want ErrBatchMoved", name, err)
		}
		if _, err := e.batch.Stop(ref); !errors.Is(err, ErrBatchMoved) {
			t.Errorf("stop, %s: %v, want ErrBatchMoved", name, err)
		}
	}
	wantStates(t, e.status(), "running,waiting,waiting")
	e.wantRuns("home_task")
	e.wantRecords()
}

func TestBatch_StopEndsAndRecords(t *testing.T) {
	e := newBatchEnv(t)
	b := e.start()
	e.age("home_task", 12*time.Minute)
	got, err := e.batch.Stop(BatchRef{BatchID: b.ID})
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	wantStates(t, got, "stopped,waiting,waiting")
	if got.State != entity.BatchStopped || got.EndReason != "stopped" || got.Steps[0].DoneMinutes != 12 {
		t.Errorf("batch = %+v", got)
	}
	e.wantRuns()
	e.wantNoActive()
	e.wantRecords(rec("home_task", 12))
	if len(e.nt.batchSummaries) != 1 || len(e.nt.completionCalls) != 0 {
		t.Errorf("summaries %d, completion cards %d", len(e.nt.batchSummaries), len(e.nt.completionCalls))
	}
	if _, err := e.batch.Stop(BatchRef{}); !errors.Is(err, ErrNoBatch) {
		t.Errorf("second stop: %v, want ErrNoBatch", err)
	}
}

func TestBatch_PauseResumeKeepsChain(t *testing.T) {
	e := newBatchEnv(t)
	e.start()
	e.age("home_task", 10*time.Minute)

	if _, err := e.run.Pause("home_task"); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if last := e.nt.batchEdits[len(e.nt.batchEdits)-1]; last.Batch.State != entity.BatchPaused {
		t.Errorf("card state after the pause = %s", last.Batch.State)
	}
	e.tick()
	if got := e.status(); got.State != entity.BatchPaused {
		t.Errorf("state after a tick = %s, want paused", got.State)
	}

	if _, err := e.run.Resume("home_task", "web"); err != nil {
		t.Fatalf("resume: %v", err)
	}
	last := e.nt.batchEdits[len(e.nt.batchEdits)-1]
	if last.Batch.State != entity.BatchRunning || last.Batch.Steps[0].DeadlineAt.IsZero() {
		t.Errorf("card after the resume: %s, deadline %v", last.Batch.State, last.Batch.Steps[0].DeadlineAt)
	}

	e.age("home_task", 30*time.Minute)
	e.tick()
	wantStates(t, e.status(), "done,running,waiting")
	e.wantRuns("video")
	e.wantRecords(rec("home_task", 40))
}

func TestBatch_AdjustMovesTheTarget(t *testing.T) {
	e := newBatchEnv(t)
	e.start()
	if _, err := e.run.Adjust("home_task", 15); err != nil {
		t.Fatalf("adjust: %v", err)
	}
	if got := e.status(); got.Steps[0].Minutes != 55 {
		t.Errorf("step minutes = %d, want 55", got.Steps[0].Minutes)
	}
	e.age("home_task", 45*time.Minute)
	e.tick()
	e.wantRuns("home_task")
	e.age("home_task", 10*time.Minute)
	e.tick()
	e.wantRuns("video")
}

func TestBatch_PausedFourHoursIsClosed(t *testing.T) {
	e := newBatchEnv(t)
	b := e.start()
	e.age("home_task", 12*time.Minute)
	if _, err := e.run.Pause("home_task"); err != nil {
		t.Fatalf("pause: %v", err)
	}
	now := time.Now()

	e.run.BatchTick(now.Add(3*time.Hour + 59*time.Minute))
	if got := e.status(); got.State != entity.BatchPaused {
		t.Errorf("at 3h59m: %s, want paused", got.State)
	}
	e.wantRecords()

	e.run.BatchTick(now.Add(4*time.Hour + time.Minute))
	e.wantNoActive()
	e.wantRuns()
	e.wantRecords(rec("home_task", 12))
	final := e.stored(b.ID)
	wantStates(t, final, "stopped,waiting,waiting")
	if final.State != entity.BatchExpired || final.EndReason != "pause_limit" {
		t.Errorf("final = %s/%s, want expired/pause_limit", final.State, final.EndReason)
	}
	if len(e.nt.batchSummaries) != 1 {
		t.Errorf("summaries = %d, want 1", len(e.nt.batchSummaries))
	}
}

func TestBatch_RestartContinues(t *testing.T) {
	t.Run("step running", func(t *testing.T) {
		e := newBatchEnv(t)
		e.start()
		e.restart()
		e.tick()
		wantStates(t, e.status(), "running,waiting,waiting")
		e.age("home_task", 40*time.Minute)
		e.tick()
		wantStates(t, e.status(), "done,running,waiting")
		e.wantRuns("video")
	})
	t.Run("batch paused", func(t *testing.T) {
		e := newBatchEnv(t)
		e.start()
		e.age("home_task", 10*time.Minute)
		if _, err := e.run.Pause("home_task"); err != nil {
			t.Fatalf("pause: %v", err)
		}
		e.restart()
		e.tick()
		if got := e.status(); got.State != entity.BatchPaused {
			t.Errorf("state = %s, want paused", got.State)
		}
		if _, err := e.run.Resume("home_task", "bot"); err != nil {
			t.Fatalf("resume: %v", err)
		}
		if got := e.status(); got.State != entity.BatchRunning {
			t.Errorf("state = %s, want running", got.State)
		}
		e.age("home_task", 30*time.Minute)
		e.tick()
		e.wantRuns("video")
	})
	t.Run("step ended, state not saved", func(t *testing.T) {
		e := newBatchEnv(t)
		e.start()
		delete(e.tasks.tasks, "home_task")
		e.restart()
		e.tick()
		wantStates(t, e.status(), "done,running,waiting")
		e.wantRuns("video")
	})
	t.Run("step waiting, no run", func(t *testing.T) {
		e := newBatchEnv(t)
		b := e.start()
		e.setStored(b.ID, func(b *entity.Batch) { b.Steps[0].State = entity.StepWaiting })
		delete(e.tasks.tasks, "home_task")
		e.restart()
		e.tick()
		wantStates(t, e.status(), "running,waiting,waiting")
		e.wantRuns("home_task")
		if got := e.tasks.tasks["home_task"].BatchID; got != b.ID {
			t.Errorf("batch id of the run = %q, want %q", got, b.ID)
		}
	})
	t.Run("step waiting, its run exists", func(t *testing.T) {
		e := newBatchEnv(t)
		b := e.start()
		e.age("home_task", 12*time.Minute)
		e.setStored(b.ID, func(b *entity.Batch) { b.Steps[0].State = entity.StepWaiting })
		before := e.tasks.tasks["home_task"].StartTime
		e.restart()
		e.tick()
		wantStates(t, e.status(), "running,waiting,waiting")
		if !e.tasks.tasks["home_task"].StartTime.Equal(before) {
			t.Error("the run must not be started a second time")
		}
		e.wantRecords()
	})
}

// setStored changes the batch in the storage, as a crash between two saves leaves it.
func (e *batchEnv) setStored(id string, change func(b *entity.Batch)) {
	e.t.Helper()
	b := e.stored(id)
	change(&b)
	e.st.batches[id] = b
}

func TestBatch_StartFailureOfNextStepIsRetried(t *testing.T) {
	e := newBatchEnv(t)
	e.start()
	// Video has a paused run whose minutes cannot be recorded, so its step cannot start.
	e.tasks.tasks["video"] = entity.RunningTask{TaskName: "video", Role: "rest", Accumulated: 5}
	delete(e.tasks.tasks, "home_task")
	e.tasks.addTaskRecordErr = errors.New("mongo down")
	e.tick()
	wantStates(t, e.status(), "done,waiting,waiting")
	e.tick()
	wantStates(t, e.status(), "done,waiting,waiting")

	e.tasks.addTaskRecordErr = nil
	e.tick()
	wantStates(t, e.status(), "done,running,waiting")
	e.wantRecords(rec("video", 5))
	if task := e.tasks.tasks["video"]; !task.IsRunning || task.TargetDuration != 25 {
		t.Errorf("run = %+v, want a fresh 25-minute run", task)
	}
}

func TestBatch_SaveErrorIsRetried(t *testing.T) {
	e := newBatchEnv(t)
	b := e.start()
	e.st.saveErr = errors.New("mongo down")
	e.age("home_task", 40*time.Minute)
	e.tick()
	wantStates(t, e.stored(b.ID), "running,waiting,waiting")
	e.wantRuns("video")

	e.st.saveErr = nil
	e.tick()
	wantStates(t, e.stored(b.ID), "done,running,waiting")

	// The end of the batch is saved later too: a restart must not find it still running.
	e.st.saveErr = errors.New("mongo down")
	if _, err := e.batch.Stop(BatchRef{}); err != nil {
		t.Fatalf("stop: %v", err)
	}
	e.st.saveErr = nil
	e.tick()
	if got := e.stored(b.ID); got.State != entity.BatchStopped {
		t.Errorf("stored state = %s, want stopped", got.State)
	}
}

func TestBatch_GoneCardIsSentAgain(t *testing.T) {
	e := newBatchEnv(t)
	e.start()
	e.nt.batchEditErr = notify.ErrMessageGone
	if _, err := e.run.Pause("home_task"); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if len(e.nt.batchCards) != 2 {
		t.Errorf("cards = %d, want 2: the gone one is replaced", len(e.nt.batchCards))
	}
}

func TestBatch_LeaseAndReminderDoNotApply(t *testing.T) {
	e := newBatchEnv(t)
	b := e.start()
	age := func(name, client, batchID string) {
		task := e.tasks.tasks[name]
		task.LastHeartbeatAt = time.Now().Add(-10 * time.Minute)
		task.RunClient = client
		if batchID != "" {
			task.BatchID = batchID
		}
		e.tasks.tasks[name] = task
	}

	e.age("home_task", 10*time.Minute)
	age("home_task", "cli", "")
	e.tick()
	if !e.tasks.tasks["home_task"].IsRunning {
		t.Error("a step of the active batch must not be paused by the lease")
	}
	age("home_task", "bot", "")
	e.tick()
	if len(e.nt.reminderCalls) != 0 {
		t.Errorf("reminders = %d, want none", len(e.nt.reminderCalls))
	}

	// After the batch is over its id protects nothing.
	if _, err := e.batch.Stop(BatchRef{}); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if _, err := e.run.Start("games", "rest", 60, ""); err != nil {
		t.Fatalf("start: %v", err)
	}
	age("games", "cli", b.ID)
	e.tick()
	if e.tasks.tasks["games"].IsRunning {
		t.Error("a run of a finished batch must be held to the lease")
	}
}

func TestBatch_LeftoverPauseClosedFirst(t *testing.T) {
	e := newBatchEnv(t)
	e.tasks.tasks["home_task"] = entity.RunningTask{TaskName: "home_task", Role: "work", Accumulated: 7, TargetDuration: 30, TelegramMessageID: 77}
	e.start()

	e.wantRecords(rec("home_task", 7))
	if !reflect.DeepEqual(e.nt.deletedMessages, []int{77}) {
		t.Errorf("deleted messages = %v, want the start card 77", e.nt.deletedMessages)
	}
	if len(e.nt.completionCalls) != 0 {
		t.Errorf("completion cards = %d, want none", len(e.nt.completionCalls))
	}
	task := e.tasks.tasks["home_task"]
	if task.Accumulated != 0 || task.TargetDuration != 40 || !task.IsRunning {
		t.Errorf("run = %+v, want a fresh 40-minute run", task)
	}
}

func TestBatch_SecondStartRefused(t *testing.T) {
	e := newBatchEnv(t)
	b := e.start()
	if _, err := e.batch.Start(request()); !errors.Is(err, ErrBatchActive) {
		t.Errorf("second start: %v, want ErrBatchActive", err)
	}
	if got := e.status(); got.ID != b.ID {
		t.Errorf("active batch = %s, want %s", got.ID, b.ID)
	}

	// Also after a restart, when the batch comes from the storage.
	e.restart()
	if _, err := e.batch.Start(request()); !errors.Is(err, ErrBatchActive) {
		t.Errorf("start after a restart: %v, want ErrBatchActive", err)
	}
}

func TestBatch_LoadErrorIsReturned(t *testing.T) {
	e := newBatchEnv(t)
	e.st.loadErr = errors.New("mongo down")
	if _, err := e.batch.Start(request()); err == nil {
		t.Error("start: expected the load error")
	}
	if _, _, err := e.batch.Status(); err == nil {
		t.Error("status: expected the load error")
	}
	if _, err := e.batch.Skip(BatchRef{}); err == nil || errors.Is(err, ErrNoBatch) {
		t.Errorf("skip: %v, want the load error", err)
	}
	e.st.loadErr = nil
	e.start()
}

func TestBatch_UnknownAnchorRefused_NothingStopped(t *testing.T) {
	e := newBatchEnv(t)
	e.tasks.unknownTasks = map[string]bool{"home_task": true}
	if _, err := e.run.Start("games", "rest", 20, ""); err != nil {
		t.Fatalf("start games: %v", err)
	}
	if _, err := e.batch.Start(request()); !errors.Is(err, ErrTaskUnknown) {
		t.Fatalf("start: %v, want ErrTaskUnknown", err)
	}
	e.wantRuns("games")
	e.wantNoActive()
	e.wantRecords()
}

func TestBatch_UnknownCandidateLeftOut(t *testing.T) {
	e := newBatchEnv(t)
	e.tasks.unknownTasks = map[string]bool{"video": true}
	b := e.start()
	names := []string{}
	for _, s := range b.Steps {
		names = append(names, s.TaskName)
	}
	if want := []string{"home_task", "telegram", "games"}; !reflect.DeepEqual(names, want) {
		t.Errorf("steps = %v, want %v", names, want)
	}
}

func TestBatch_StepThatBecameUnknownIsSkipped(t *testing.T) {
	e := newBatchEnv(t)
	e.start()
	e.tasks.unknownTasks = map[string]bool{"video": true}
	e.age("home_task", 40*time.Minute)
	e.tick()
	wantStates(t, e.status(), "done,skipped,running")
	e.wantRuns("telegram")
}

func TestBatch_InvalidFields(t *testing.T) {
	cases := map[string]func(*BatchStartRequest){
		"no anchor":              func(r *BatchStartRequest) { r.Anchor = "" },
		"step minutes 0":         func(r *BatchStartRequest) { r.StepMinutes = 0 },
		"step minutes 481":       func(r *BatchStartRequest) { r.StepMinutes = 481 },
		"anchor minutes -1":      func(r *BatchStartRequest) { r.AnchorMinutes = -1 },
		"anchor minutes 481":     func(r *BatchStartRequest) { r.AnchorMinutes = 481 },
		"share -1":               func(r *BatchStartRequest) { r.DebtShare = -1 },
		"share 101":              func(r *BatchStartRequest) { r.DebtShare = 101 },
		"tasks 0":                func(r *BatchStartRequest) { r.Tasks = 0 },
		"tasks 11":               func(r *BatchStartRequest) { r.Tasks = 11 },
		"anchor only whitespace": func(r *BatchStartRequest) { r.Anchor = "  " },
	}
	for name, change := range cases {
		e := newBatchEnv(t)
		req := request()
		change(&req)
		if _, err := e.batch.Start(req); !errors.Is(err, ErrBatchInvalid) {
			t.Errorf("%s: %v, want ErrBatchInvalid", name, err)
		}
		e.wantRuns()
	}

	for name, change := range map[string]func(*BatchStartRequest){
		"anchor minutes 0": func(r *BatchStartRequest) { r.AnchorMinutes = 0 },
		"limits": func(r *BatchStartRequest) {
			r.AnchorMinutes, r.StepMinutes, r.DebtShare, r.Tasks = 480, 480, 100, 10
		},
	} {
		e := newBatchEnv(t)
		req := request()
		change(&req)
		if _, err := e.batch.Start(req); err != nil {
			t.Errorf("%s: %v, want a start", name, err)
		}
	}
}

func TestBatch_StatusAfterEnd(t *testing.T) {
	e := newBatchEnv(t)
	e.wantNoActive()
	e.start()
	if got := e.status(); got.State != entity.BatchRunning || len(got.Steps) != 3 {
		t.Errorf("status = %+v", got)
	}
	if _, err := e.batch.Stop(BatchRef{}); err != nil {
		t.Fatalf("stop: %v", err)
	}
	e.wantNoActive()
	e.restart()
	e.wantNoActive()
}

func TestBatch_Presets(t *testing.T) {
	e := newBatchEnv(t)
	if list, err := e.batch.Presets(); err != nil || list == nil || len(list) != 0 {
		t.Errorf("empty list = %v, %v", list, err)
	}

	preset := entity.BatchPreset{Name: "вечер", Anchor: "home_task", AnchorMinutes: 40, StepMinutes: 25, DebtShare: 80, Tasks: 3}
	saved, err := e.batch.SavePreset(preset)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if saved.Name != "вечер" || saved.UpdatedAt.IsZero() {
		t.Errorf("saved = %+v", saved)
	}

	preset.Tasks = 2
	if _, err := e.batch.SavePreset(preset); err != nil {
		t.Fatalf("replace: %v", err)
	}
	list, err := e.batch.Presets()
	if err != nil || len(list) != 1 || list[0].Tasks != 2 {
		t.Errorf("after the replace: %+v, %v", list, err)
	}

	b, err := e.batch.Start(BatchStartRequest{Preset: "вечер", Client: "bot", Anchor: "ignored"})
	if err != nil {
		t.Fatalf("start by preset: %v", err)
	}
	if b.Preset != "вечер" || len(b.Steps) != 2 || b.Steps[0].TaskName != "home_task" || b.Steps[0].Minutes != 40 {
		t.Errorf("batch = %+v", b)
	}
	if _, err := e.batch.Start(BatchStartRequest{Preset: "нет такого"}); !errors.Is(err, ErrPresetNotFound) {
		t.Errorf("unknown preset: %v, want ErrPresetNotFound", err)
	}

	for name, bad := range map[string]string{
		"49 bytes":       strings.Repeat("a", 49),
		"empty":          "",
		"leading space":  " вечер",
		"trailing space": "вечер ",
		"newline":        "ве\nчер",
	} {
		p := preset
		p.Name = bad
		if _, err := e.batch.SavePreset(p); !errors.Is(err, ErrBatchInvalid) {
			t.Errorf("%s: %v, want ErrBatchInvalid", name, err)
		}
	}
	long := preset
	long.Name = strings.Repeat("a", 48)
	if _, err := e.batch.SavePreset(long); err != nil {
		t.Errorf("48 bytes: %v", err)
	}
	invalid := preset
	invalid.Name, invalid.DebtShare = "bad", 101
	if _, err := e.batch.SavePreset(invalid); !errors.Is(err, ErrBatchInvalid) {
		t.Errorf("share 101: %v, want ErrBatchInvalid", err)
	}
	if list, _ := e.batch.Presets(); len(list) != 2 {
		t.Errorf("presets = %+v, want the two valid ones", list)
	}

	if err := e.batch.DeletePreset("вечер"); err != nil {
		t.Errorf("delete: %v", err)
	}
	if err := e.batch.DeletePreset("вечер"); !errors.Is(err, ErrPresetNotFound) {
		t.Errorf("second delete: %v, want ErrPresetNotFound", err)
	}
}
