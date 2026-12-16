package api

import (
	"github.com/gofiber/fiber/v2"
	"go.uber.org/zap"
	"sigs.k8s.io/external-dns/plan"
)

func (w webhook) ApplyChanges(ctx *fiber.Ctx) error {
	var changes plan.Changes
	err := ctx.BodyParser(&changes)
	if err != nil {
		w.logger.Error("error parsing apply changes request body", zap.Error(err))
		ctx.Set(contentTypeHeader, contentTypePlaintext)

		return ctx.Status(fiber.StatusBadRequest).SendString(errInvalidRequestPayload)
	}

	w.logger.Debug(
		"requesting apply changes",
		zap.Int("create", len(changes.Create)),
		zap.Int("delete", len(changes.Delete)),
		zap.Int("updateOld", len(changes.UpdateOld)),
		zap.Int("updateNew", len(changes.UpdateNew)),
	)

	err = w.provider.ApplyChanges(ctx.UserContext(), &changes)
	if err != nil {
		w.logger.Error("error applying changes", zap.Error(err))
		ctx.Set(contentTypeHeader, contentTypePlaintext)

		return ctx.Status(fiber.StatusInternalServerError).SendString(errFailedApplyChanges)
	}

	ctx.Status(fiber.StatusNoContent)

	return nil
}
