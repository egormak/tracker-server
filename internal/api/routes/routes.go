package routes

import (
	"tracker-server/config"
	"tracker-server/internal/api/handler"
	"tracker-server/internal/api/middleware"
	"tracker-server/internal/notify"
	"tracker-server/internal/realtime"
	"tracker-server/internal/services"
	"tracker-server/internal/storage"

	"github.com/gofiber/fiber/v2"
)

func RegisterRoutes(app *fiber.App, mongoconn storage.Storage, notify notify.Notify, cfg config.Config, hub *realtime.Hub) (*services.RunningTaskService, *services.DayRollService) {

	// Services
	taskService := services.NewTaskService(mongoconn, notify)
	rampService := services.NewRampService(mongoconn)
	taskRecordService := services.NewTaskRecordService(mongoconn, rampService)
	scheduleService := services.NewScheduleService(mongoconn)
	statsService := services.NewStatisticService(mongoconn, scheduleService)
	debtService := services.NewDebtService(scheduleService)
	manageService := services.NewManageService(mongoconn)
	runningTaskService := services.NewRunningTaskService(mongoconn, notify)
	runningTaskService.SetRampService(rampService)
	runningTaskService.SetDebtProvider(debtService)
	if hub != nil {
		runningTaskService.SetHub(hub)
	}
	eveningService := services.NewEveningService(statsService)
	eveningService.SetDebtProvider(debtService)
	runningTaskService.SetBreakOptionsProvider(eveningService)
	usageService := services.NewUsageService(mongoconn)
	runningTaskService.SetUsageService(usageService)
	batchService := services.NewBatchService(runningTaskService, mongoconn, eveningService, notify)
	statsService.SetDigestStore(mongoconn)
	taskRecordService.SetBeforeClean(statsService.SnapshotBeforeClean)
	dayRollService := services.NewDayRollService(scheduleService)

	// Domain Handlers
	taskHandler := handler.NewTaskHandler(taskService)
	taskRecordHandler := handler.NewTaskRecordHandler(taskRecordService, scheduleService)
	rampHandler := handler.NewRampHandler(rampService)
	statsHandler := handler.NewStatisticHandler(statsService, runningTaskService, eveningService)
	manageHandler := handler.NewManageHandler(manageService)
	scheduleHandler := handler.NewScheduleHandler(scheduleService)
	runningTaskHandler := handler.NewRunningTaskHandler(runningTaskService, hub)
	eveningHandler := handler.NewEveningHandler(eveningService)
	batchHandler := handler.NewBatchHandler(batchService)
	debtHandler := handler.NewDebtHandler(debtService)
	telegramHandler := handler.NewTelegramHandler(notify)

	// Routes
	tgAuth := middleware.TelegramAuth(cfg)
	api := app.Group("/api", tgAuth, middleware.ClientID())

	// Dashboard
	api.Get("/v1/dashboard/state", statsHandler.GetDashboardState)

	// Task
	api.Get("/v1/task/params", taskHandler.TaskParams)
	api.Post("/v1/task/params", taskHandler.SetTaskParams)

	// TaskRecords
	api.Post("/v1/taskrecord", taskRecordHandler.AddRecord)
	api.Get("/v1/task/plan/percent", taskRecordHandler.GetTaskPlanPercent)
	api.Get("/v1/task/plan/percent/schedule", taskRecordHandler.GetTaskPlanPercentWithSchedule)
	api.Post("/v1/task/plan/rotate", taskRecordHandler.ChangeGroupPlanPercent)

	// Debt: the previous days' unfinished schedule of this week
	api.Get("/v1/debt", debtHandler.GetDebt)

	// Ramp
	api.Get("/v1/ramp/status", rampHandler.GetStatus)
	api.Post("/v1/ramp/reset", middleware.TrackUsage(usageService, services.UsageRampReset), rampHandler.Reset)
	api.Post("/v1/ramp/advance", rampHandler.Advance)
	api.Get("/v1/ramp/config", rampHandler.GetConfig)
	api.Put("/v1/ramp/config", rampHandler.UpdateConfig)

	// Manage
	api.Post("/v1/manage/task/create", manageHandler.CreateTask)

	// Statistics
	api.Get("/v1/stats/weekly", statsHandler.GetWeeklyStats)
	api.Get("/v1/stats/weekly/digest", statsHandler.GetWeeklyDigest)

	// Plan Percents
	api.Get("/v1/manage/plan-percents", manageHandler.GetPlanPercents)                    // New route for plan percents
	api.Delete("/v1/manage/plan-percents/:group/:value", manageHandler.DeletePlanPercent) // Remove specific plan percent
	api.Post("/v1/manage/procents", manageHandler.ProcentsSet)
	api.Get("/v1/manage/procents", manageHandler.GetPlanProcentsLegacy)

	// Records
	api.Post("/v1/records/clean", taskRecordHandler.CleanRecords)

	// Telegram
	api.Post("/v1/manage/telegram/start", telegramHandler.TelegramSendStart)
	api.Post("/v1/manage/telegram/stop", telegramHandler.TelegramSendStop)
	api.Post("/v1/manage/telegram/message", telegramHandler.TelegramSendCustom)

	// Schedule
	api.Post("/v1/schedule", scheduleHandler.CreateSchedule)
	api.Get("/v1/schedule/active", scheduleHandler.GetActiveSchedule)
	api.Patch("/v1/schedule/active/task-time", scheduleHandler.UpdateTaskTime)
	api.Get("/v1/schedule/active/today", scheduleHandler.GetTodaySchedule)
	api.Get("/v1/schedule/active/rollover", scheduleHandler.GetRolloverTasks)
	api.Post("/v1/schedule/apply", scheduleHandler.ApplySchedule)
	api.Get("/v1/schedule/:id", scheduleHandler.GetSchedule)
	api.Put("/v1/schedule/:id", scheduleHandler.UpdateSchedule)
	api.Delete("/v1/schedule/:id", scheduleHandler.DeleteSchedule)
	api.Put("/v1/schedule/:id/activate", scheduleHandler.SetActiveSchedule)

	// Running Task
	api.Post("/v1/timer/run/start", runningTaskHandler.Start)
	api.Post("/v1/timer/run/stop", runningTaskHandler.Stop)
	api.Post("/v1/timer/run/pause", runningTaskHandler.Pause)
	api.Post("/v1/timer/run/resume", runningTaskHandler.Resume)
	api.Post("/v1/timer/run/adjust", middleware.TrackUsage(usageService, services.UsageTimerExtend, middleware.PositiveDelta), runningTaskHandler.Adjust)
	api.Get("/v1/timer/run/status", runningTaskHandler.Status)
	api.Get("/v1/timer/run/list", runningTaskHandler.List)
	api.Post("/v1/timer/run/heartbeat", runningTaskHandler.Heartbeat)
	api.Get("/v1/timer/ws", runningTaskHandler.WebSocketUpgradeCheck, runningTaskHandler.WebSocketHandler())

	// Evening Mode
	api.Get("/v1/mode/evening-focus", eveningHandler.GetEveningFocus)
	api.Post("/v1/mode/evening-focus/skip", middleware.TrackUsage(usageService, services.UsageEveningSkip), eveningHandler.SkipTask)
	api.Get("/v1/mode/break-options", eveningHandler.GetBreakOptions)

	// Batch
	api.Post("/v1/batch/start", batchHandler.Start)
	api.Get("/v1/batch/status", batchHandler.Status)
	api.Post("/v1/batch/skip", batchHandler.Skip)
	api.Post("/v1/batch/stop", batchHandler.Stop)
	api.Get("/v1/batch/presets", batchHandler.ListPresets)
	api.Post("/v1/batch/presets", batchHandler.SavePreset)
	api.Delete("/v1/batch/presets/:name", batchHandler.DeletePreset)

	app.Get("/", handler.Welcome)

	return runningTaskService, dayRollService
}
