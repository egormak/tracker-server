# Copilot instructions: tracker-server

Go/Fiber REST API over MongoDB. This is a short extract for generated code; the full instructions are in `CLAUDE.md` at the repo root.

- Layers: handler (`internal/api/handler/`) → service (`internal/services/`) → storage interface → MongoDB adapter (`internal/storage/mongo/`). Business logic lives in services.
- Wire services, handlers and routes in `internal/api/routes/routes.go`. There is no DI framework.
- Each service declares its own narrow storage interface; add a new method there, and to `internal/storage/storage.go`, which `*mongo.Storage` implements.
- Update `openapi.yml` with every change of an endpoint. All clients follow it.
- Handlers answer errors with `{status: "error", message}`: 400 for bad input, 404 for something unknown, 500 for a failure. Don't change the code of an existing endpoint.
- Log with `log/slog`, not `fmt.Println` or `logrus`. Wrap errors: `fmt.Errorf("context: %w", err)`.
- Record dates are strings in the format `"2 January 2006"`, not RFC3339.
- Only one task can be running: starting or resuming one pauses the other. Every method that changes a running task holds the `RunningTaskService` mutex.
- `AddTaskRecord` runs before `AddRoleMinutes`; keep this order.
- The watchdog pauses a run after 3 minutes without a heartbeat, except runs started or resumed by `bot`, `mcp` or `miniapp`, and steps of the active batch.
- Telegram `callback_data` is at most 64 bytes: build it with `callbackData` in `internal/notify/telegram`. The prefixes are a contract with `tracker_bot`.
- There is no rest balance and no `/rest/*` routes; `rest` is only a task role. There is no web frontend in this repo.
- Tests use hand-written mocks of the narrow interfaces and never need MongoDB. Tests of backfill or rollover skip on Mondays.
- Go 1.25, `gofmt`; files are named `feature_action.go`.
