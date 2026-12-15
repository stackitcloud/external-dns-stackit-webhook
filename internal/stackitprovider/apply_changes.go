package stackitprovider

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/stackitcloud/stackit-sdk-go/core/oapierror"
	stackitdnsclient "github.com/stackitcloud/stackit-sdk-go/services/dns/v1api"
	"go.uber.org/zap"
	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/plan"
)

const maxJoinedErrors = 10

var errZoneAborted = errors.New("zone aborted")

// errorScope classifies the impact radius of an error during ApplyChanges.
type errorScope int

const (
	// scopeRecord indicates a localized record error (e.g., 400, 404, 409).
	// Other records and zones continue processing.
	scopeRecord errorScope = iota
	// scopeZone indicates a zone-wide constraint error (e.g., 422 quota limit).
	// Remaining CREATE tasks for the affected zone are aborted, while other zones
	// and DELETE/UPDATE operations (which free or maintain quota) continue.
	scopeZone
	// scopeGlobal indicates a systemic API/auth/rate-limit/network error (e.g., 401, 403, 429, 5xx, timeout).
	// All active and pending tasks across all zones are aborted immediately.
	scopeGlobal
)

type changeBatch struct {
	endpoints        []*endpoint.Endpoint
	action           string
	recordFailuresTo *failedRecordTracker
	skipIfFailedIn   *failedRecordTracker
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

func (t *zoneAbortTracker) abort(zoneID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.aborted[zoneID] {
		return false
	}

	t.aborted[zoneID] = true

	return true
}

func (t *zoneAbortTracker) isAborted(zoneID string) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()

	return t.aborted[zoneID]
}

// failedRecordTracker tracks record names whose prerequisite phase failed
// so dependent operations in a subsequent phase can be skipped to prevent orphaned records.
type failedRecordTracker struct {
	mu     sync.RWMutex
	failed map[string]bool
}

func newFailedRecordTracker() *failedRecordTracker {
	return &failedRecordTracker{
		failed: make(map[string]bool),
	}
}

func (t *failedRecordTracker) markFailed(ep *endpoint.Endpoint) {
	if t == nil || ep == nil {
		return
	}

	name := resolveOwnedRecordName(ep)

	t.mu.Lock()
	defer t.mu.Unlock()

	t.failed[name] = true
}

func (t *failedRecordTracker) isFailed(ep *endpoint.Endpoint) bool {
	if t == nil || ep == nil {
		return false
	}

	name := resolveOwnedRecordName(ep)

	t.mu.RLock()
	defer t.mu.RUnlock()

	return t.failed[name]
}

// resolveOwnedRecordName returns the normalized (lowercase, no trailing dot) DNS name
// of the target record owned by ep. For TXT registry records, external-dns populates
// the "ownedRecord" label; if absent, it falls back to ep.DNSName (which matches
// directly when TXT and target records share a name, or acts as a standalone key).
func resolveOwnedRecordName(ep *endpoint.Endpoint) string {
	if ep.Labels != nil {
		if owned, ok := ep.Labels[endpoint.OwnedRecordLabelKey]; ok && owned != "" {
			return strings.ToLower(strings.TrimSuffix(owned, "."))
		}
	}

	return strings.ToLower(strings.TrimSuffix(ep.DNSName, "."))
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

	failedDeletes := newFailedRecordTracker()
	failedCreates := newFailedRecordTracker()

	// Updates do not track cross-phase dependencies because both the TXT ownership
	// record and the target record already exist in DNS; a failed update leaves the
	// existing ownership pairing intact for the next sync loop.
	batches := []changeBatch{
		{endpoints: deleteOther, action: DELETE, recordFailuresTo: failedDeletes},
		{endpoints: deleteTXT, action: DELETE, skipIfFailedIn: failedDeletes},
		{endpoints: updateTXT, action: UPDATE},
		{endpoints: updateOther, action: UPDATE},
		{endpoints: createTXT, action: CREATE, recordFailuresTo: failedCreates},
		{endpoints: createOther, action: CREATE, skipIfFailedIn: failedCreates},
	}

	return d.executeBatches(ctx, batches, zones)
}

func (d *StackitDNSProvider) executeBatches(
	ctx context.Context,
	batches []changeBatch,
	zones []stackitdnsclient.Zone,
) error {
	globalCtx, globalCancel := context.WithCancel(ctx)
	defer globalCancel()

	zoneTracker := newZoneAbortTracker()
	var errs []error

	for i := range batches {
		batch := &batches[i]
		if len(batch.endpoints) == 0 {
			continue
		}

		tasks, resolveErrs := d.buildRRSetTasks(batch, zones)
		errs = append(errs, resolveErrs...)

		if len(tasks) == 0 {
			continue
		}

		globalAborted, batchErrs := d.handleRRSetWithWorkers(globalCtx, globalCancel, tasks, zoneTracker, batch.recordFailuresTo)
		errs = append(errs, batchErrs...)

		if globalAborted {
			break
		}
	}

	return joinCappedErrors(errs)
}

func joinCappedErrors(errs []error) error {
	if len(errs) == 0 {
		return nil
	}

	if len(errs) <= maxJoinedErrors {
		return errors.Join(errs...)
	}

	capped := make([]error, 0, maxJoinedErrors+1)
	capped = append(capped, errs[:maxJoinedErrors]...)
	capped = append(capped, fmt.Errorf("... and %d more errors", len(errs)-maxJoinedErrors))

	return errors.Join(capped...)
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
// Endpoints without a matching zone or whose prerequisite phase failed are skipped without blocking valid endpoints.
func (d *StackitDNSProvider) buildRRSetTasks(
	batch *changeBatch,
	zones []stackitdnsclient.Zone,
) ([]changeTask, []error) {
	tasks := make([]changeTask, 0, len(batch.endpoints))
	var errs []error

	for _, change := range batch.endpoints {
		if batch.skipIfFailedIn.isFailed(change) {
			d.logger.Warn(
				"skipping dependent record set change due to failure in prerequisite phase",
				zap.String("name", change.DNSName),
				zap.String("type", change.RecordType),
				zap.String("action", batch.action),
			)

			continue
		}

		resultZone, found := findBestMatchingZone(change.DNSName, zones)
		if !found {
			err := fmt.Errorf("no matching zone found for %s", change.DNSName)
			d.logger.Error("skipping record set change without matching zone", zap.String("name", change.DNSName), zap.String("action", batch.action))
			batch.recordFailuresTo.markFailed(change)
			errs = append(errs, err)

			continue
		}

		tasks = append(tasks, changeTask{
			action: batch.action,
			change: change,
			zone:   resultZone,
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
	failureTracker *failedRecordTracker,
) (bool, []error) {
	workerChannel := make(chan changeTask, len(tasks))
	resultChannel := make(chan error, len(tasks))

	workerCount := max(1, min(d.workers, len(tasks)))
	var wg sync.WaitGroup
	for i := 0; i < workerCount; i++ {
		wg.Add(1)
		go d.changeWorker(ctx, workerChannel, resultChannel, zoneTracker, failureTracker, &wg)
	}

	for i := range tasks {
		workerChannel <- tasks[i]
	}
	close(workerChannel)

	globalAborted, errs := d.collectBatchResults(len(tasks), resultChannel, globalCancel)

	wg.Wait()

	return globalAborted, errs
}

func (d *StackitDNSProvider) collectBatchResults(
	taskCount int,
	resultChannel <-chan error,
	globalCancel context.CancelFunc,
) (bool, []error) {
	var errs []error
	globalAborted := false
	skippedZoneTasks := 0

	for i := 0; i < taskCount; i++ {
		err := <-resultChannel
		if err == nil || errors.Is(err, context.Canceled) {
			continue
		}

		if errors.Is(err, errZoneAborted) {
			skippedZoneTasks++

			continue
		}

		errs = append(errs, err)
		if !globalAborted && classifyError(err) == scopeGlobal {
			globalAborted = true
			d.logger.Error("global error encountered during batch processing, canceling all remaining tasks", zap.Error(err))
			globalCancel()
		}
	}

	if skippedZoneTasks > 0 {
		d.logger.Warn("skipped record creations due to zone abort", zap.Int("skippedCount", skippedZoneTasks))
	}

	return globalAborted, errs
}

// classifyError determines whether an error affects only a single record, an entire zone, or the entire provider.
func classifyError(err error) errorScope {
	if errors.Is(err, context.DeadlineExceeded) {
		return scopeGlobal
	}

	// net.Error covers *url.Error as well as dial, DNS, and TLS transport errors.
	var netErr net.Error
	if errors.As(err, &netErr) {
		return scopeGlobal
	}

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
	resultChannel chan<- error,
	zoneTracker *zoneAbortTracker,
	failureTracker *failedRecordTracker,
	wg *sync.WaitGroup,
) {
	defer wg.Done()

	for change := range changes {
		if err := ctx.Err(); err != nil {
			failureTracker.markFailed(change.change)
			resultChannel <- err

			continue
		}

		if change.action == CREATE && zoneTracker.isAborted(change.zone.Id) {
			failureTracker.markFailed(change.change)
			resultChannel <- errZoneAborted

			continue
		}

		err := d.executeChangeTask(ctx, change)
		if err != nil {
			failureTracker.markFailed(change.change)
			d.recordWorkerError(change, err, zoneTracker)
		}

		resultChannel <- err
	}

	d.logger.Debug("change worker finished")
}

func (d *StackitDNSProvider) executeChangeTask(ctx context.Context, change changeTask) error {
	switch change.action {
	case CREATE:
		return d.createRRSet(ctx, change.change, change.zone)
	case UPDATE:
		return d.updateRRSet(ctx, change.change, change.zone)
	case DELETE:
		return d.deleteRRSet(ctx, change.change, change.zone)
	default:
		return fmt.Errorf("unknown action %s", change.action)
	}
}

func (d *StackitDNSProvider) recordWorkerError(
	change changeTask,
	err error,
	zoneTracker *zoneAbortTracker,
) {
	if errors.Is(err, context.Canceled) {
		return
	}

	logFields := append(getLogFields(change.change, change.action, change.zone.Id), zap.Error(err))

	switch classifyError(err) {
	case scopeZone:
		if zoneTracker.abort(change.zone.Id) {
			d.logger.Error(
				"zone error encountered during batch processing, skipping remaining creations for zone",
				logFields...,
			)
		}
	case scopeRecord:
		d.logger.Warn(
			"record error encountered during batch processing, continuing with remaining tasks",
			logFields...,
		)
	case scopeGlobal:
		// Handled by collectBatchResults via globalCancel.
	}
}

// createRRSet creates a new record set in the stackitprovider for the given endpoint.
func (d *StackitDNSProvider) createRRSet(
	ctx context.Context,
	change *endpoint.Endpoint,
	resultZone *stackitdnsclient.Zone,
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
		return err
	}

	d.logger.Info("create record set successfully", logFields...)

	return nil
}

// updateRRSet patches (overrides) contents in the record set in the stackitprovider.
func (d *StackitDNSProvider) updateRRSet(
	ctx context.Context,
	change *endpoint.Endpoint,
	resultZone *stackitdnsclient.Zone,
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
		return err
	}

	d.logger.Info("update record set successfully", logFields...)

	return nil
}

// deleteRRSet deletes a record set in the stackitprovider for the given endpoint.
func (d *StackitDNSProvider) deleteRRSet(
	ctx context.Context,
	change *endpoint.Endpoint,
	resultZone *stackitdnsclient.Zone,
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
		return err
	}

	d.logger.Info("delete record set successfully", logFields...)

	return nil
}
