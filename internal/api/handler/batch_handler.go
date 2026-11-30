package handler

import (
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"time"
	"tracker-server/internal/api/middleware"
	"tracker-server/internal/domain/entity"
	"tracker-server/internal/services"

	"github.com/gofiber/fiber/v2"
)

type BatchHandler struct {
	service *services.BatchService
}

func NewBatchHandler(service *services.BatchService) *BatchHandler {
	return &BatchHandler{service: service}
}

func batchError(c *fiber.Ctx, err error) error {
	code := fiber.StatusInternalServerError
	switch {
	case errors.Is(err, services.ErrBatchInvalid):
		code = fiber.StatusBadRequest
	case errors.Is(err, services.ErrTaskUnknown), errors.Is(err, services.ErrPresetNotFound), errors.Is(err, services.ErrNoBatch):
		code = fiber.StatusNotFound
	case errors.Is(err, services.ErrBatchActive), errors.Is(err, services.ErrBatchMoved):
		code = fiber.StatusConflict
	}
	return c.Status(code).JSON(fiber.Map{"status": "error", "message": err.Error()})
}

func badRequest(c *fiber.Ctx, err error) error {
	return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"status": "error", "message": err.Error()})
}

func batchOK(c *fiber.Ctx, data any) error {
	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"status":      "success",
		"server_time": time.Now().UnixMilli(),
		"data":        data,
	})
}

func (h *BatchHandler) Start(c *fiber.Ctx) error {
	var body struct {
		Preset        string `json:"preset"`
		Anchor        string `json:"anchor"`
		AnchorMinutes int    `json:"anchor_minutes"`
		StepMinutes   int    `json:"step_minutes"`
		DebtShare     int    `json:"debt_share"`
		Tasks         int    `json:"tasks"`
	}
	if err := c.BodyParser(&body); err != nil {
		return badRequest(c, err)
	}

	slog.Info("BatchHandler.Start", "preset", body.Preset, "anchor", body.Anchor, "tasks", body.Tasks)

	batch, err := h.service.Start(services.BatchStartRequest{
		Preset:        body.Preset,
		Anchor:        body.Anchor,
		AnchorMinutes: body.AnchorMinutes,
		StepMinutes:   body.StepMinutes,
		DebtShare:     body.DebtShare,
		Tasks:         body.Tasks,
		// The batch outlives the request, and the header value lives in its reused buffer.
		Client: strings.Clone(middleware.Client(c)),
	})
	if err != nil {
		return batchError(c, err)
	}
	return batchOK(c, batch)
}

func (h *BatchHandler) Status(c *fiber.Ctx) error {
	batch, found, err := h.service.Status()
	if err != nil {
		return batchError(c, err)
	}
	if !found {
		return batchOK(c, nil)
	}
	return batchOK(c, batch)
}

func (h *BatchHandler) Skip(c *fiber.Ctx) error {
	slog.Info("BatchHandler.Skip")
	return h.onRef(c, h.service.Skip)
}

func (h *BatchHandler) Stop(c *fiber.Ctx) error {
	slog.Info("BatchHandler.Stop")
	return h.onRef(c, h.service.Stop)
}

// onRef reads the optional batch reference and answers with the batch after the action.
func (h *BatchHandler) onRef(c *fiber.Ctx, action func(services.BatchRef) (entity.Batch, error)) error {
	var body struct {
		BatchID string `json:"batch_id"`
		Step    *int   `json:"step"`
	}
	if len(c.Body()) > 0 {
		if err := c.BodyParser(&body); err != nil {
			return badRequest(c, err)
		}
	}

	batch, err := action(services.BatchRef{BatchID: body.BatchID, Step: body.Step})
	if err != nil {
		return batchError(c, err)
	}
	return batchOK(c, batch)
}

func (h *BatchHandler) ListPresets(c *fiber.Ctx) error {
	presets, err := h.service.Presets()
	if err != nil {
		return batchError(c, err)
	}
	return c.Status(fiber.StatusOK).JSON(fiber.Map{"status": "success", "data": presets})
}

func (h *BatchHandler) SavePreset(c *fiber.Ctx) error {
	var preset entity.BatchPreset
	if err := c.BodyParser(&preset); err != nil {
		return badRequest(c, err)
	}

	slog.Info("BatchHandler.SavePreset", "name", preset.Name)

	saved, err := h.service.SavePreset(preset)
	if err != nil {
		return batchError(c, err)
	}
	return c.Status(fiber.StatusOK).JSON(fiber.Map{"status": "success", "data": saved})
}

func (h *BatchHandler) DeletePreset(c *fiber.Ctx) error {
	name, err := url.PathUnescape(c.Params("name"))
	if err != nil {
		return badRequest(c, err)
	}

	slog.Info("BatchHandler.DeletePreset", "name", name)

	if err := h.service.DeletePreset(name); err != nil {
		return batchError(c, err)
	}
	return c.Status(fiber.StatusOK).JSON(fiber.Map{"status": "success", "message": "deleted"})
}
