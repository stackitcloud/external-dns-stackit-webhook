package stackitprovider

import (
	"math"
	"strings"

	stackitdnsclient "github.com/stackitcloud/stackit-sdk-go/services/dns/v1api"
	"go.uber.org/zap"
	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/provider"
)

// findBestMatchingZone finds the best matching zone for a given record set name.
// Matching is performed case-insensitively on DNS label boundaries (exact match or
// subdomain suffix) and selects the longest matching zone name.
func findBestMatchingZone(
	rrSetName string,
	zones []stackitdnsclient.Zone,
) (*stackitdnsclient.Zone, bool) {
	normalizedName := strings.TrimSuffix(strings.ToLower(rrSetName), ".")
	if normalizedName == "" {
		return nil, false
	}

	bestLen := 0
	var domainZone *stackitdnsclient.Zone

	for i := range zones {
		zone := &zones[i]
		normalizedZone := strings.TrimSuffix(strings.ToLower(zone.DnsName), ".")
		if normalizedZone == "" || !zoneMatches(normalizedName, normalizedZone) {
			continue
		}
		if len(normalizedZone) > bestLen {
			bestLen = len(normalizedZone)
			domainZone = zone
		}
	}

	if domainZone == nil {
		return nil, false
	}

	return domainZone, true
}

func zoneMatches(normalizedName, normalizedZone string) bool {
	return normalizedName == normalizedZone || strings.HasSuffix(normalizedName, "."+normalizedZone)
}

// findRRSet finds a record set by name and type (case-insensitively) in a list of record sets.
func findRRSet(
	rrSetName, recordType string,
	rrSets []stackitdnsclient.RecordSet,
) (*stackitdnsclient.RecordSet, bool) {
	for i := range rrSets {
		rrSet := &rrSets[i]
		if strings.EqualFold(rrSet.Name, rrSetName) && strings.EqualFold(string(rrSet.Type), recordType) {
			return rrSet, true
		}
	}

	return nil, false
}

// modifyChange modifies a change to ensure it is valid for this stackitprovider.
func modifyChange(change *endpoint.Endpoint) {
	change.DNSName = provider.EnsureTrailingDot(change.DNSName)

	switch change.RecordType {
	case endpoint.RecordTypeCNAME, endpoint.RecordTypeMX, endpoint.RecordTypeSRV, endpoint.RecordTypeNS:
		for i := range change.Targets {
			change.Targets[i] = provider.EnsureTrailingDot(change.Targets[i])
		}
	}

	if change.RecordTTL == 0 {
		change.RecordTTL = 300
	}
}

// getStackitRecordSetPayload returns a stackitdnsclient.CreateRecordSetPayload from a change for the api client.
func getStackitRecordSetPayload(change *endpoint.Endpoint) stackitdnsclient.CreateRecordSetPayload {
	records := make([]stackitdnsclient.RecordPayload, len(change.Targets))
	for i := range change.Targets {
		content := change.Targets[i]

		if change.RecordType == endpoint.RecordTypeTXT {
			content = formatTXTContent(content)
		}

		records[i] = stackitdnsclient.RecordPayload{
			Content: content,
		}
	}

	return stackitdnsclient.CreateRecordSetPayload{
		Name:    change.DNSName,
		Records: records,
		Ttl:     safeTTLToInt32(change.RecordTTL),
		Type:    stackitdnsclient.CreateRecordSetPayloadType(change.RecordType),
	}
}

// getStackitPartialUpdateRecordSetPayload returns a stackitdnsclient.PartialUpdateRecordSetPayload from a change for the api client.
func getStackitPartialUpdateRecordSetPayload(change *endpoint.Endpoint) stackitdnsclient.PartialUpdateRecordSetPayload {
	records := make([]stackitdnsclient.RecordPayload, len(change.Targets))
	for i := range change.Targets {
		content := change.Targets[i]

		if change.RecordType == endpoint.RecordTypeTXT {
			content = formatTXTContent(content)
		}

		records[i] = stackitdnsclient.RecordPayload{
			Content: content,
		}
	}

	return stackitdnsclient.PartialUpdateRecordSetPayload{
		Name:    &change.DNSName,
		Records: records,
		Ttl:     safeTTLToInt32(change.RecordTTL),
	}
}

// getLogFields returns a slice of structured zap fields for a change.
func getLogFields(change *endpoint.Endpoint, action string, zone *stackitdnsclient.Zone) []zap.Field {
	return []zap.Field{
		zap.String("record", change.DNSName),
		zap.String("content", strings.Join(change.Targets, ",")),
		zap.String("type", change.RecordType),
		zap.String("action", action),
		zap.String("zone", zone.DnsName),
		zap.String("zoneId", zone.Id),
	}
}

// safeTTLToInt32 safely converts an endpoint.TTL (int64) to *int32, clamping to valid bounds.
func safeTTLToInt32(ttl endpoint.TTL) *int32 {
	var v int32

	switch {
	case int64(ttl) > math.MaxInt32:
		v = math.MaxInt32
	case int64(ttl) < 0:
		v = 0
	default:
		v = int32(ttl) // #nosec G115 -- bounds checked above
	}

	return &v
}

// formatTXTContent splits long TXT records into 255-character chunks separated by spaces.
func formatTXTContent(content string) string {
	cleanContent := strings.Trim(content, `"`)

	if len(cleanContent) <= 255 {
		return content
	}

	var chunks []string
	for i := 0; i < len(cleanContent); i += 255 {
		end := i + 255
		if end > len(cleanContent) {
			end = len(cleanContent)
		}
		chunks = append(chunks, `"`+cleanContent[i:end]+`"`)
	}

	return strings.Join(chunks, " ")
}

// unformatTXTContent reverses the DNS chunking and quoting process.
func unformatTXTContent(content string) string {
	if strings.Contains(content, `" "`) {
		return strings.ReplaceAll(content, `" "`, ``)
	}

	return content
}
