package handler

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"tracker-server/internal/api/middleware"
	"tracker-server/internal/domain/entity"
	"tracker-server/internal/services"

	"github.com/gofiber/fiber/v2"
)

// memBatchStorage keeps batches and presets in memory, with deep copies like a database.
type memBatchStorage struct {
	batch   entity.Batch
	presets map[string]entity.BatchPreset
}

func (s *memBatchStorage) SaveBatch(b entity.Batch) error {
	b.Steps = append([]entity.BatchStep(nil), b.Steps...)
	s.batch = b
	return nil
}

func (s *memBatchStorage) GetActiveBatch() (entity.Batch, bool, error) {
	if !s.batch.Active() {
		return entity.Batch{}, false, nil
	}
	return s.batch, true, nil
}

func (s *memBatchStorage) ListBatchPresets() ([]entity.BatchPreset, error) {
	out := []entity.BatchPreset{}
	for _, p := range s.presets {
		out = append(out, p)
	}
	return out, nil
}

func (s *memBatchStorage) GetBatchPreset(name string) (entity.BatchPreset, bool, error) {
	p, ok := s.presets[name]
	return p, ok, nil
}

func (s *memBatchStorage) SaveBatchPreset(p entity.BatchPreset) error {
	s.presets[p.Name] = p
	return nil
}

func (s *memBatchStorage) DeleteBatchPreset(name string) (bool, error) {
	_, ok := s.presets[name]
	delete(s.presets, name)
	return ok, nil
}

type fixedEvening []string

func (f fixedEvening) GetEveningFocus(string, int) (entity.EveningFocusResponse, error) {
	var resp entity.EveningFocusResponse
	for _, name := range f {
		resp.Candidates = append(resp.Candidates, entity.EveningFocusCandidate{TaskName: name})
	}
	return resp, nil
}

// batchCall sends one request and returns the status code and the decoded body.
type batchCall func(method, path, body string) (int, batchBody)

type batchBody struct {
	Status  string          `json:"status"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func (b batchBody) batch(t *testing.T) entity.Batch {
	t.Helper()
	var out entity.Batch
	if err := json.Unmarshal(b.Data, &out); err != nil {
		t.Fatalf("batch in %s: %v", b.Data, err)
	}
	return out
}

func newBatchApp(t *testing.T) batchCall {
	t.Helper()
	tasks := knownTasksStorage{
		wsTestStorage: newWSTestStorage(),
		known:         map[string]string{"home_task": "work", "video": "rest", "telegram": "rest"},
	}
	run := services.NewRunningTaskService(tasks, nil)
	batch := services.NewBatchService(run, &memBatchStorage{presets: map[string]entity.BatchPreset{}}, fixedEvening{"video", "telegram"}, nil)
	h := NewBatchHandler(batch)

	app := fiber.New()
	app.Use(middleware.ClientID())
	app.Post("/api/v1/batch/start", h.Start)
	app.Get("/api/v1/batch/status", h.Status)
	app.Post("/api/v1/batch/skip", h.Skip)
	app.Post("/api/v1/batch/stop", h.Stop)
	app.Get("/api/v1/batch/presets", h.ListPresets)
	app.Post("/api/v1/batch/presets", h.SavePreset)
	app.Delete("/api/v1/batch/presets/:name", h.DeletePreset)

	return func(method, path, body string) (int, batchBody) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Tracker-Client", "bot")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out batchBody
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, out
	}
}

const startBatchBody = `{"anchor":"home_task","anchor_minutes":40,"step_minutes":25,"debt_share":80,"tasks":3}`

func TestBatchHandler_StartStatusSkipStop(t *testing.T) {
	call := newBatchApp(t)

	code, body := call("POST", "/api/v1/batch/start", startBatchBody)
	if code != fiber.StatusOK {
		t.Fatalf("start: %d %s", code, body.Message)
	}
	started := body.batch(t)
	if started.State != entity.BatchRunning || len(started.Steps) != 3 || started.Client != "bot" {
		t.Errorf("started batch = %+v", started)
	}

	if code, _ := call("POST", "/api/v1/batch/start", startBatchBody); code != fiber.StatusConflict {
		t.Errorf("second start: %d, want 409", code)
	}

	code, body = call("GET", "/api/v1/batch/status", "")
	if code != fiber.StatusOK || body.batch(t).ID != started.ID {
		t.Errorf("status: %d %s, want the batch %s", code, body.Data, started.ID)
	}

	if code, _ := call("POST", "/api/v1/batch/skip", `{"batch_id":"`+started.ID+`","step":1}`); code != fiber.StatusConflict {
		t.Errorf("skip of a wrong step: %d, want 409", code)
	}
	if code, _ := call("POST", "/api/v1/batch/skip", `{`); code != fiber.StatusBadRequest {
		t.Errorf("skip with a broken body: %d, want 400", code)
	}
	code, body = call("POST", "/api/v1/batch/skip", `{"batch_id":"`+started.ID+`","step":0}`)
	if code != fiber.StatusOK || body.batch(t).Current != 1 {
		t.Errorf("skip: %d %s, want 200 and current 1", code, body.Data)
	}

	code, body = call("POST", "/api/v1/batch/stop", "")
	if code != fiber.StatusOK || body.batch(t).State != entity.BatchStopped {
		t.Errorf("stop with an empty body: %d %s, want 200 and stopped", code, body.Data)
	}
	code, body = call("GET", "/api/v1/batch/status", "")
	if code != fiber.StatusOK || string(body.Data) != "null" {
		t.Errorf("status after the stop: %d %s, want data null", code, body.Data)
	}
	code, body = call("POST", "/api/v1/batch/stop", "")
	if code != fiber.StatusNotFound || body.Message != "no batch is running" {
		t.Errorf("second stop: %d %q, want 404", code, body.Message)
	}
}

func TestBatchHandler_Errors(t *testing.T) {
	cases := []struct {
		name, body, message string
		code                int
	}{
		{"unknown preset", `{"preset":"нет"}`, "preset not found", fiber.StatusNotFound},
		{"empty anchor", `{"anchor":"","step_minutes":25,"debt_share":80,"tasks":3}`, "invalid batch: anchor is required", fiber.StatusBadRequest},
		{"unknown anchor", `{"anchor":"утпдшыр","step_minutes":25,"debt_share":80,"tasks":3}`, `task "утпдшыр" is not in the task list`, fiber.StatusNotFound},
		{"share 101", `{"anchor":"home_task","step_minutes":25,"debt_share":101,"tasks":3}`, "invalid batch: debt_share must be 0–100", fiber.StatusBadRequest},
		{"broken JSON", `{"anchor":`, "", fiber.StatusBadRequest},
	}
	for _, tc := range cases {
		call := newBatchApp(t)
		code, body := call("POST", "/api/v1/batch/start", tc.body)
		if code != tc.code || body.Status != "error" {
			t.Errorf("%s: %d %q, want %d error", tc.name, code, body.Status, tc.code)
		}
		if tc.message != "" && body.Message != tc.message {
			t.Errorf("%s: message %q, want %q", tc.name, body.Message, tc.message)
		}
		if code, body := call("GET", "/api/v1/batch/status", ""); code != fiber.StatusOK || string(body.Data) != "null" {
			t.Errorf("%s: a refused start must leave no batch, got %d %s", tc.name, code, body.Data)
		}
	}
}

func TestBatchHandler_Presets(t *testing.T) {
	call := newBatchApp(t)
	preset := func(name string) string {
		return `{"name":"` + name + `","anchor":"home_task","anchor_minutes":40,"step_minutes":25,"debt_share":80,"tasks":3}`
	}

	if code, body := call("GET", "/api/v1/batch/presets", ""); code != fiber.StatusOK || string(body.Data) != "[]" {
		t.Errorf("empty list: %d %s, want []", code, body.Data)
	}

	code, body := call("POST", "/api/v1/batch/presets", preset("вечер"))
	if code != fiber.StatusOK {
		t.Fatalf("save: %d %s", code, body.Message)
	}
	var saved entity.BatchPreset
	if err := json.Unmarshal(body.Data, &saved); err != nil || saved.Name != "вечер" || saved.UpdatedAt.IsZero() {
		t.Errorf("saved preset = %+v, %v", saved, err)
	}
	if code, _ := call("POST", "/api/v1/batch/presets", preset(strings.Repeat("a", 49))); code != fiber.StatusBadRequest {
		t.Errorf("a 49-byte name: %d, want 400", code)
	}

	code, body = call("GET", "/api/v1/batch/presets", "")
	var list []entity.BatchPreset
	if err := json.Unmarshal(body.Data, &list); code != fiber.StatusOK || err != nil || len(list) != 1 || list[0].Name != "вечер" {
		t.Errorf("list: %d %s, %v", code, body.Data, err)
	}

	path := "/api/v1/batch/presets/" + url.PathEscape("вечер")
	code, body = call("DELETE", path, "")
	if code != fiber.StatusOK || body.Message != "deleted" {
		t.Errorf("delete: %d %q, want 200 deleted", code, body.Message)
	}
	code, body = call("DELETE", path, "")
	if code != fiber.StatusNotFound || body.Message != "preset not found" {
		t.Errorf("second delete: %d %q, want 404", code, body.Message)
	}
}
