package handler

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"tracker-server/internal/domain/entity"
	"tracker-server/internal/services"
	"tracker-server/internal/storage"

	"github.com/gofiber/fiber/v2"
)

// TestRunningTaskHandler_StopNotRunningReturns404: a stop of a task that is not running
// (e.g. already stopped by the watchdog) answers 404 with the service's message; a stop of
// a running task still answers 200.
func TestRunningTaskHandler_StopNotRunningReturns404(t *testing.T) {
	st := newWSTestStorage()
	service := services.NewRunningTaskService(st, nil)
	h := NewRunningTaskHandler(service, nil)

	app := fiber.New()
	app.Post("/api/v1/timer/run/stop", h.Stop)

	type stopBody struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	post := func(taskName string) (int, stopBody) {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/v1/timer/run/stop", strings.NewReader(`{"task_name":"`+taskName+`"}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		var body stopBody
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, body
	}

	code, body := post("home_task")
	if code != fiber.StatusNotFound {
		t.Fatalf("expected 404, got %d", code)
	}
	if body.Status != "error" {
		t.Errorf("status = %q, want %q", body.Status, "error")
	}
	if want := `task "home_task" not found or not running`; body.Message != want {
		t.Errorf("message = %q, want %q", body.Message, want)
	}

	_ = st.UpsertRunningTask(entity.RunningTask{TaskName: "focus", Role: "work", IsRunning: true, StartTime: time.Now()})
	code, body = post("focus")
	if code != fiber.StatusOK {
		t.Fatalf("expected 200 for a running task, got %d (%+v)", code, body)
	}
	if body.Status != "success" {
		t.Errorf("status = %q, want %q", body.Status, "success")
	}
}

// knownTasksStorage knows only the listed task names, like the task list in Mongo.
type knownTasksStorage struct {
	*wsTestStorage
	known map[string]string
}

func (s knownTasksStorage) GetRole(taskName string) (string, error) {
	if role, ok := s.known[taskName]; ok {
		return role, nil
	}
	return "", storage.ErrTaskNotFound
}

// TestRunningTaskHandler_StartUnknownTaskReturns404: a start of a name that is not in the task
// list answers 404 with the service's message and starts nothing; a known task answers 200.
func TestRunningTaskHandler_StartUnknownTaskReturns404(t *testing.T) {
	st := knownTasksStorage{wsTestStorage: newWSTestStorage(), known: map[string]string{"english": "learn"}}
	service := services.NewRunningTaskService(st, nil)
	h := NewRunningTaskHandler(service, nil)

	app := fiber.New()
	app.Post("/api/v1/timer/run/start", h.Start)

	type startBody struct {
		Status  string             `json:"status"`
		Message string             `json:"message"`
		Data    entity.RunningTask `json:"data"`
	}
	post := func(taskName string) (int, startBody) {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/v1/timer/run/start", strings.NewReader(`{"task_name":"`+taskName+`","target_duration":25}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		var body startBody
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, body
	}

	code, body := post("утпдшыр")
	if code != fiber.StatusNotFound {
		t.Fatalf("expected 404, got %d", code)
	}
	if want := `task "утпдшыр" is not in the task list`; body.Message != want {
		t.Errorf("message = %q, want %q", body.Message, want)
	}
	if got, _ := st.GetRunningTask("утпдшыр"); got.TaskName != "" {
		t.Errorf("unknown task must not be stored, got %+v", got)
	}

	code, body = post("english")
	if code != fiber.StatusOK {
		t.Fatalf("expected 200 for a known task, got %d (%+v)", code, body)
	}
	if body.Data.Role != "learn" {
		t.Errorf("role = %q, want %q", body.Data.Role, "learn")
	}
}
