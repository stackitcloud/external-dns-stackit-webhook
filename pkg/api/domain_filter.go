package api

import (
	"github.com/goccy/go-json"
	"github.com/gofiber/fiber/v2"
	"go.uber.org/zap"
)

func (w webhook) GetDomainFilter(ctx *fiber.Ctx) error {
	data, err := json.Marshal(w.provider.GetDomainFilter())
	if err != nil {
		w.logger.Error("error encoding domain filter response", zap.Error(err))
		ctx.Set(contentTypeHeader, contentTypePlaintext)

		return ctx.Status(fiber.StatusInternalServerError).SendString(errFailedDomainFilter)
	}

	ctx.Set(varyHeader, contentTypeHeader)
	ctx.Set(contentTypeHeader, mediaTypeFormat)

	return ctx.Send(data)
}
