package stackitprovider

import (
	"context"
	"sync"

	stackitdnsclient "github.com/stackitcloud/stackit-sdk-go/services/dns/v1api"
	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/provider"
)

// Records returns resource records.
func (d *StackitDNSProvider) Records(ctx context.Context) ([]*endpoint.Endpoint, error) {
	zones, err := d.zoneFetcherClient.zones(ctx)
	if err != nil {
		return nil, err
	}

	if len(zones) == 0 {
		return []*endpoint.Endpoint{}, nil
	}

	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	endpointsErrorChannel := make(chan endpointError, len(zones))
	zoneIdsChannel := make(chan string, len(zones))

	workerCount := min(d.workers, len(zones))
	if workerCount < 1 {
		workerCount = 1
	}

	var wg sync.WaitGroup
	for range workerCount {
		wg.Add(1)
		go d.fetchRecordsWorker(cancelCtx, zoneIdsChannel, endpointsErrorChannel, &wg)
	}

	for i := range zones {
		zoneIdsChannel <- zones[i].Id
	}
	close(zoneIdsChannel)

	endpoints, firstErr := collectZoneResults(len(zones), endpointsErrorChannel, cancel)
	wg.Wait()

	if firstErr != nil {
		return nil, firstErr
	}

	return endpoints, nil
}

func collectZoneResults(
	zoneCount int,
	endpointsErrorChannel <-chan endpointError,
	cancel context.CancelFunc,
) ([]*endpoint.Endpoint, error) {
	var (
		endpoints []*endpoint.Endpoint
		firstErr  error
	)

	for range zoneCount {
		result := <-endpointsErrorChannel
		if result.err != nil {
			if firstErr == nil {
				firstErr = result.err
				cancel()
			}

			continue
		}
		if firstErr == nil {
			endpoints = append(endpoints, result.endpoints...)
		}
	}

	return endpoints, firstErr
}

// fetchRecordsWorker fetches all records from a given zone.
func (d *StackitDNSProvider) fetchRecordsWorker(
	ctx context.Context,
	zoneIdChannel <-chan string,
	endpointsErrorChannel chan<- endpointError,
	wg *sync.WaitGroup,
) {
	defer wg.Done()

	for zoneId := range zoneIdChannel {
		if err := ctx.Err(); err != nil {
			endpointsErrorChannel <- endpointError{err: err}

			continue
		}
		d.processZoneRRSets(ctx, zoneId, endpointsErrorChannel)
	}

	d.logger.Debug("fetch record set worker finished")
}

// processZoneRRSets fetches and processes DNS records for a given zone.
func (d *StackitDNSProvider) processZoneRRSets(
	ctx context.Context,
	zoneId string,
	endpointsErrorChannel chan<- endpointError,
) {
	rrSets, err := d.rrSetFetcherClient.fetchRecords(ctx, zoneId, nil)
	if err != nil {
		endpointsErrorChannel <- endpointError{
			endpoints: nil,
			err:       err,
		}

		return
	}

	endpoints := d.collectEndPoints(rrSets)
	endpointsErrorChannel <- endpointError{
		endpoints: endpoints,
		err:       nil,
	}
}

// collectEndPoints creates a list of Endpoints from the provided rrSets.
func (d *StackitDNSProvider) collectEndPoints(
	rrSets []stackitdnsclient.RecordSet,
) []*endpoint.Endpoint {
	var endpoints []*endpoint.Endpoint

	for i := range rrSets {
		r := &rrSets[i]

		name, recordType, ttl, records, ok := recordSetCoreFields(r)
		if !ok || !provider.SupportedRecordType(recordType) {
			continue
		}

		endpoints = append(endpoints, endpointsFromRecords(name, recordType, ttl, records)...)
	}

	return endpoints
}

func recordSetCoreFields(r *stackitdnsclient.RecordSet) (name string, recordType string, ttl endpoint.TTL, records []stackitdnsclient.Record, ok bool) {
	if r == nil || len(r.Records) == 0 {
		return "", "", 0, nil, false
	}

	return r.Name, string(r.Type), endpoint.TTL(r.Ttl), r.Records, true
}

func endpointsFromRecords(name, recordType string, ttl endpoint.TTL, records []stackitdnsclient.Record) []*endpoint.Endpoint {
	endpoints := make([]*endpoint.Endpoint, 0, len(records))

	for i := range records {
		rec := &records[i]

		content := rec.Content
		if recordType == endpoint.RecordTypeTXT {
			content = unformatTXTContent(content)
		}

		endpoints = append(endpoints, endpoint.NewEndpointWithTTL(name, recordType, ttl, content))
	}

	return endpoints
}
