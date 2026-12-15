package api

import (
	"github.com/goccy/go-json"
	"github.com/gofiber/fiber/v2"
	"go.uber.org/zap"
	"sigs.k8s.io/external-dns/endpoint"
)

func (w webhook) AdjustEndpoints(ctx *fiber.Ctx) error {
	var pve []*endpoint.Endpoint
	err := ctx.BodyParser(&pve)
	if err != nil {
		w.logger.Error("error parsing adjust endpoints request body", zap.Error(err))
		ctx.Set(contentTypeHeader, contentTypePlaintext)

		return ctx.Status(fiber.StatusBadRequest).SendString(errInvalidRequestPayload)
	}

	pve, err = w.provider.AdjustEndpoints(pve)
	if err != nil {
		w.logger.Error("error adjusting endpoints", zap.Error(err))
		ctx.Set(contentTypeHeader, contentTypePlaintext)

		return ctx.Status(fiber.StatusInternalServerError).SendString(errFailedAdjustEndpoints)
	}

	if pve == nil {
		pve = []*endpoint.Endpoint{}
	}

	data, err := json.Marshal(pve)
	if err != nil {
		w.logger.Error("error encoding adjusted endpoints response", zap.Error(err))
		ctx.Set(contentTypeHeader, contentTypePlaintext)

		return ctx.Status(fiber.StatusInternalServerError).SendString(errFailedAdjustEndpoints)
	}

	w.logger.Debug("adjusted endpoints", zap.Int("count", len(pve)))

	ctx.Set(varyHeader, contentTypeHeader)
	ctx.Set(contentTypeHeader, mediaTypeFormat)

	return ctx.Send(data)
}
