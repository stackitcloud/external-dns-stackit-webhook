package stackitprovider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/stackitcloud/stackit-sdk-go/core/oapierror"
	stackitdnsclient "github.com/stackitcloud/stackit-sdk-go/services/dns/v1api"
	"go.uber.org/zap"
	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/plan"
)

// errorScope classifies the impact radius of an error during ApplyChanges.
type errorScope int

const (
	// scopeRecord indicates a localized record error (e.g., 400, 404, 409).
	// Other records and zones continue processing.
	scopeRecord errorScope = iota
	// scopeZone indicates a zone-wide constraint error (e.g., 422 quota limit).
	// Remaining tasks for the affected zone are aborted, while other zones continue.
	scopeZone
	// scopeGlobal indicates a systemic API/auth/rate-limit error (e.g., 401, 403, 429, 5xx).
	// All active and pending tasks across all zones are aborted immediately.
	scopeGlobal
)

type taskResult struct {
	zoneID string
	err    error
}

// zoneAbortTracker tracks zones that have encountered a zone-level error (such as quota exhaustion).
type zoneAbortTracker struct {
	mu      sync.RWMutex
	aborted map[string]bool
}

func newZoneAbortTracker() *zoneAbortTracker {
	return &zoneAbortTracker{
		aborted: make(map[string]bool),
	}
}

func (t *zoneAbortTracker) abort(zoneID string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.aborted[zoneID] = true
}

func (t *zoneAbortTracker) isAborted(zoneID string) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()

	return t.aborted[zoneID]
}

// ApplyChanges applies a given set of DNS changes to the STACKIT DNS API.
// It enforces a phase-based execution order to prevent orphaned records
// and mitigate quota limit issues (e.g., max 10k records per zone).
// Deletions are processed before creations to free up zone quota.
// Record-level and zone-level failures are isolated so healthy records and zones
// continue to be managed, while global errors abort immediately to prevent self-DoS.
func (d *StackitDNSProvider) ApplyChanges(ctx context.Context, changes *plan.Changes) error {
	if len(changes.Create)+len(changes.UpdateNew)+len(changes.Delete) == 0 {
		return nil
	}

	d.logger.Info("records to delete", zap.String("records", fmt.Sprintf("%v", changes.Delete)))

	zones, err := d.zoneFetcherClient.zones(ctx)
	if err != nil {
		return err
	}

	deleteTXT, deleteOther := splitTXTAndOther(changes.Delete)
	updateTXT, updateOther := splitTXTAndOther(changes.UpdateNew)
	createTXT, createOther := splitTXTAndOther(changes.Create)

	batches := [][]*endpoint.Endpoint{
		deleteOther,
		deleteTXT,
		updateTXT,
		updateOther,
		createTXT,
		createOther,
	}
	actions := []string{
		DELETE,
		DELETE,
		UPDATE,
		UPDATE,
		CREATE,
		CREATE,
	}

	return d.executeBatches(ctx, batches, actions, zones)
}

func (d *StackitDNSProvider) executeBatches(
	ctx context.Context,
	batches [][]*endpoint.Endpoint,
	actions []string,
	zones []stackitdnsclient.Zone,
) error {
	globalCtx, globalCancel := context.WithCancel(ctx)
	defer globalCancel()

	zoneTracker := newZoneAbortTracker()
	var errs []error

	for i, endpoints := range batches {
		if len(endpoints) == 0 {
			continue
		}

		tasks, resolveErrs := d.buildRRSetTasks(endpoints, actions[i], zones)
		errs = append(errs, resolveErrs...)

		if len(tasks) == 0 {
			continue
		}

		batchErr, globalAborted := d.handleRRSetWithWorkers(globalCtx, globalCancel, tasks, zoneTracker)
		if batchErr != nil {
			errs = append(errs, batchErr)
		}

		if globalAborted {
			break
		}
	}

	return errors.Join(errs...)
}

// splitTXTAndOther separates TXT records from all other record types.
// External-DNS relies on TXT records to track ownership.
func splitTXTAndOther(endpoints []*endpoint.Endpoint) ([]*endpoint.Endpoint, []*endpoint.Endpoint) {
	var txt, other []*endpoint.Endpoint
	for _, ep := range endpoints {
		if ep.RecordType == txtRecord {
			txt = append(txt, ep)
		} else {
			other = append(other, ep)
		}
	}

	return txt, other
}

// buildRRSetTasks resolves the target zone for each endpoint and wraps valid changes into executable tasks.
// Endpoints without a matching zone are recorded as errors without blocking valid endpoints.
func (d *StackitDNSProvider) buildRRSetTasks(
	endpoints []*endpoint.Endpoint,
	action string,
	zones []stackitdnsclient.Zone,
) ([]changeTask, []error) {
	tasks := make([]changeTask, 0, len(endpoints))
	var errs []error

	for _, change := range endpoints {
		resultZone, found := findBestMatchingZone(change.DNSName, zones)
		if !found {
			err := fmt.Errorf("no matching zone found for %s", change.DNSName)
			d.logger.Error("skipping record set change without matching zone", zap.String("name", change.DNSName), zap.String("action", action))
			errs = append(errs, err)

			continue
		}

		tasks = append(tasks, changeTask{
			action: action,
			change: change,
			zone:   *resultZone,
		})
	}

	return tasks, errs
}

// handleRRSetWithWorkers processes a batch of DNS changes concurrently.
// It isolates record-level and zone-level errors while aborting globally on systemic errors.
func (d *StackitDNSProvider) handleRRSetWithWorkers(
	ctx context.Context,
	globalCancel context.CancelFunc,
	tasks []changeTask,
	zoneTracker *zoneAbortTracker,
) (error, bool) {
	workerChannel := make(chan changeTask, len(tasks))
	resultChannel := make(chan taskResult, len(tasks))

	var wg sync.WaitGroup
	for i := 0; i < d.workers; i++ {
		wg.Add(1)
		go d.changeWorker(ctx, workerChannel, resultChannel, zoneTracker, &wg)
	}

	for _, task := range tasks {
		workerChannel <- task
	}
	close(workerChannel)

	errs, globalAborted := d.collectBatchResults(len(tasks), resultChannel, zoneTracker, globalCancel)

	wg.Wait()

	return errors.Join(errs...), globalAborted
}

func (d *StackitDNSProvider) collectBatchResults(
	taskCount int,
	resultChannel <-chan taskResult,
	zoneTracker *zoneAbortTracker,
	globalCancel context.CancelFunc,
) ([]error, bool) {
	var errs []error
	globalAborted := false

	for i := 0; i < taskCount; i++ {
		res := <-resultChannel
		if res.err == nil || errors.Is(res.err, context.Canceled) {
			continue
		}

		errs = append(errs, res.err)

		switch classifyError(res.err) {
		case scopeGlobal:
			if !globalAborted {
				globalAborted = true
				d.logger.Error("global error encountered during batch processing, canceling all remaining tasks", zap.Error(res.err))
				globalCancel()
			}
		case scopeZone:
			if !zoneTracker.isAborted(res.zoneID) {
				zoneTracker.abort(res.zoneID)
				d.logger.Error(
					"zone error encountered during batch processing, skipping remaining tasks for zone",
					zap.String("zoneId", res.zoneID),
					zap.Error(res.err),
				)
			}
		case scopeRecord:
			d.logger.Warn(
				"record error encountered during batch processing, continuing with remaining tasks",
				zap.String("zoneId", res.zoneID),
				zap.Error(res.err),
			)
		}
	}

	return errs, globalAborted
}

// classifyError determines whether an error affects only a single record, an entire zone, or the entire provider.
func classifyError(err error) errorScope {
	var oapiErr *oapierror.GenericOpenAPIError
	if errors.As(err, &oapiErr) {
		switch oapiErr.StatusCode {
		case http.StatusBadRequest, http.StatusNotFound, http.StatusConflict:
			return scopeRecord
		case http.StatusUnprocessableEntity:
			return scopeZone
		default:
			return scopeGlobal
		}
	}

	return scopeRecord
}

// changeWorker listens for tasks on the workerChannel and executes the appropriate API call.
// It respects both global context cancellation and per-zone abort states.
func (d *StackitDNSProvider) changeWorker(
	ctx context.Context,
	changes <-chan changeTask,
	resultChannel chan<- taskResult,
	zoneTracker *zoneAbortTracker,
	wg *sync.WaitGroup,
) {
	defer wg.Done()

	for change := range changes {
		if err := ctx.Err(); err != nil {
			resultChannel <- taskResult{zoneID: change.zone.Id, err: err}

			continue
		}

		if change.action == CREATE && zoneTracker.isAborted(change.zone.Id) {
			resultChannel <- taskResult{zoneID: change.zone.Id, err: context.Canceled}

			continue
		}

		var err error
		switch change.action {
		case CREATE:
			err = d.createRRSet(ctx, change.change, change.zone)
		case UPDATE:
			err = d.updateRRSet(ctx, change.change, change.zone)
		case DELETE:
			err = d.deleteRRSet(ctx, change.change, change.zone)
		}
		resultChannel <- taskResult{zoneID: change.zone.Id, err: err}
	}

	d.logger.Debug("change worker finished")
}

// createRRSet creates a new record set in the stackitprovider for the given endpoint.
func (d *StackitDNSProvider) createRRSet(
	ctx context.Context,
	change *endpoint.Endpoint,
	resultZone stackitdnsclient.Zone,
) error {
	logFields := getLogFields(change, CREATE, resultZone.Id)
	d.logger.Info("create record set", logFields...)

	if d.dryRun {
		d.logger.Debug("dry run, skipping", logFields...)

		return nil
	}

	modifyChange(change)

	rrSetPayload := getStackitRecordSetPayload(change)

	_, err := d.apiClient.DefaultAPI.CreateRecordSet(ctx, d.projectId, resultZone.Id).CreateRecordSetPayload(rrSetPayload).Execute()
	if err != nil {
		d.logger.Error("error creating record set", zap.Error(err))

		return err
	}

	d.logger.Info("create record set successfully", logFields...)

	return nil
}

// updateRRSet patches (overrides) contents in the record set in the stackitprovider.
func (d *StackitDNSProvider) updateRRSet(
	ctx context.Context,
	change *endpoint.Endpoint,
	resultZone stackitdnsclient.Zone,
) error {
	modifyChange(change)

	resultRRSet, err := d.rrSetFetcherClient.getRRSetForUpdateDeletion(ctx, change, resultZone)
	if err != nil {
		return err
	}

	logFields := getLogFields(change, UPDATE, resultRRSet.Id)
	d.logger.Info("update record set", logFields...)

	if d.dryRun {
		d.logger.Debug("dry run, skipping", logFields...)

		return nil
	}

	rrSet := getStackitPartialUpdateRecordSetPayload(change)

	_, err = d.apiClient.DefaultAPI.PartialUpdateRecordSet(ctx, d.projectId, resultZone.Id, resultRRSet.Id).PartialUpdateRecordSetPayload(rrSet).Execute()
	if err != nil {
		d.logger.Error("error updating record set", zap.Error(err))

		return err
	}

	d.logger.Info("update record set successfully", logFields...)

	return nil
}

// deleteRRSet deletes a record set in the stackitprovider for the given endpoint.
func (d *StackitDNSProvider) deleteRRSet(
	ctx context.Context,
	change *endpoint.Endpoint,
	resultZone stackitdnsclient.Zone,
) error {
	modifyChange(change)

	resultRRSet, err := d.rrSetFetcherClient.getRRSetForUpdateDeletion(ctx, change, resultZone)
	if err != nil {
		return err
	}

	logFields := getLogFields(change, DELETE, resultRRSet.Id)
	d.logger.Info("delete record set", logFields...)

	if d.dryRun {
		d.logger.Debug("dry run, skipping", logFields...)

		return nil
	}

	_, err = d.apiClient.DefaultAPI.DeleteRecordSet(ctx, d.projectId, resultZone.Id, resultRRSet.Id).Execute()
	if err != nil {
		d.logger.Error("error deleting record set", zap.Error(err))

		return err
	}

	d.logger.Info("delete record set successfully", logFields...)

	return nil
}
