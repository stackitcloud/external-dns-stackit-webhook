package api

import (
	"github.com/goccy/go-json"
	"github.com/gofiber/fiber/v2"
	"go.uber.org/zap"
	"sigs.k8s.io/external-dns/endpoint"
)

func (w webhook) Records(ctx *fiber.Ctx) error {
	records, err := w.provider.Records(ctx.UserContext())
	if err != nil {
		w.logger.Error("error getting records", zap.Error(err))
		ctx.Set(contentTypeHeader, contentTypePlaintext)

		return ctx.Status(fiber.StatusInternalServerError).SendString(errFailedGetRecords)
	}

	if records == nil {
		records = []*endpoint.Endpoint{}
	}

	data, err := json.Marshal(records)
	if err != nil {
		w.logger.Error("error encoding records response", zap.Error(err))
		ctx.Set(contentTypeHeader, contentTypePlaintext)

		return ctx.Status(fiber.StatusInternalServerError).SendString(errFailedGetRecords)
	}

	w.logger.Debug("returning records", zap.Int("count", len(records)))

	ctx.Set(varyHeader, contentTypeHeader)
	ctx.Set(contentTypeHeader, mediaTypeFormat)

	return ctx.Send(data)
}
