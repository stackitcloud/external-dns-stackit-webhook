package api

const (
	mediaTypeFormat          = "application/external.dns.webhook+json;version=1"
	contentTypeHeader        = "Content-Type"
	contentTypePlaintext     = "text/plain"
	varyHeader               = "Vary"
	errInvalidRequestPayload = "invalid request payload"
	errFailedGetRecords      = "failed to get records"
	errFailedApplyChanges    = "failed to apply changes"
	errFailedAdjustEndpoints = "failed to adjust endpoints"
	errFailedDomainFilter    = "failed to encode domain filter"
)

// Message represents a simple JSON status payload.
type Message struct {
	Message string `json:"message"`
}
