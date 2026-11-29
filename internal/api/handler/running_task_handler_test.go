package handler

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"tracker-server/internal/domain/entity"
	"tracker-server/internal/services"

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
