package stackitprovider

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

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

func (s errorScope) String() string {
	switch s {
	case scopeRecord:
		return "record"
	case scopeZone:
		return "zone"
	case scopeGlobal:
		return "global"
	default:
		return "unknown"
	}
}

type changeBatch struct {
	phase            string
	endpoints        []*endpoint.Endpoint
	action           string
	recordFailuresTo *failedRecordTracker
	skipIfFailedIn   *failedRecordTracker
}

// syncStats tracks atomic counters across all phases of an ApplyChanges execution.
type syncStats struct {
	planned            int
	succeeded          atomic.Int64
	failed             atomic.Int64
	skippedDependency  atomic.Int64
	skippedZoneAbort   atomic.Int64
	skippedGlobalAbort atomic.Int64
	globalAborted      bool
}

// zoneAbortTracker tracks zones that have encountered a zone-level error (such as quota exhaustion).
type zoneAbortTracker struct {
	mu      sync.RWMutex
	aborted map[string]string
}

func newZoneAbortTracker() *zoneAbortTracker {
	return &zoneAbortTracker{
		aborted: make(map[string]string),
	}
}

func (t *zoneAbortTracker) abort(zone *stackitdnsclient.Zone) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	if _, exists := t.aborted[zone.Id]; exists {
		return false
	}

	t.aborted[zone.Id] = zone.DnsName

	return true
}

func (t *zoneAbortTracker) isAborted(zoneID string) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()

	_, exists := t.aborted[zoneID]

	return exists
}

func (t *zoneAbortTracker) list() []string {
	t.mu.RLock()
	defer t.mu.RUnlock()

	zones := make([]string, 0, len(t.aborted))
	for id, dnsName := range t.aborted {
		zones = append(zones, fmt.Sprintf("%s (%s)", dnsName, id))
	}
	slices.Sort(zones)

	return zones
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
	if changes == nil {
		return nil
	}

	totalPlanned := len(changes.Create) + len(changes.UpdateNew) + len(changes.Delete)
	if totalPlanned == 0 {
		return nil
	}

	d.logger.Info(
		"applying changes",
		zap.Int("create", len(changes.Create)),
		zap.Int("update", len(changes.UpdateNew)),
		zap.Int("delete", len(changes.Delete)),
	)
	d.logger.Debug(
		"applying changes details",
		zap.String("create", fmt.Sprintf("%v", changes.Create)),
		zap.String("update", fmt.Sprintf("%v", changes.UpdateNew)),
		zap.String("delete", fmt.Sprintf("%v", changes.Delete)),
	)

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
		{phase: "delete/other", endpoints: deleteOther, action: DELETE, recordFailuresTo: failedDeletes},
		{phase: "delete/txt", endpoints: deleteTXT, action: DELETE, skipIfFailedIn: failedDeletes},
		{phase: "update/txt", endpoints: updateTXT, action: UPDATE},
		{phase: "update/other", endpoints: updateOther, action: UPDATE},
		{phase: "create/txt", endpoints: createTXT, action: CREATE, recordFailuresTo: failedCreates},
		{phase: "create/other", endpoints: createOther, action: CREATE, skipIfFailedIn: failedCreates},
	}

	return d.executeBatches(ctx, batches, zones, &syncStats{planned: totalPlanned})
}

func (d *StackitDNSProvider) executeBatches(
	ctx context.Context,
	batches []changeBatch,
	zones []stackitdnsclient.Zone,
	stats *syncStats,
) error {
	start := time.Now()
	globalCtx, globalCancel := context.WithCancel(ctx)
	defer globalCancel()

	zoneTracker := newZoneAbortTracker()
	defer d.logApplyChangesSummary(start, stats, zoneTracker)

	var errs []error

	for i := range batches {
		batch := &batches[i]
		if len(batch.endpoints) == 0 {
			continue
		}

		tasks, resolveErrs := d.buildRRSetTasks(batch, zones, stats)
		errs = append(errs, resolveErrs...)

		if len(tasks) == 0 {
			continue
		}

		phaseStart := time.Now()
		d.logger.Debug("starting phase", zap.String("phase", batch.phase), zap.Int("tasks", len(tasks)))

		globalAborted, batchErrs := d.handleRRSetWithWorkers(globalCtx, globalCancel, tasks, zoneTracker, batch.recordFailuresTo, stats)
		errs = append(errs, batchErrs...)

		d.logger.Debug(
			"finished phase",
			zap.String("phase", batch.phase),
			zap.Int("tasks", len(tasks)),
			zap.Int("errors", len(batchErrs)),
			zap.Duration("duration", time.Since(phaseStart)),
		)

		if globalAborted || ctx.Err() != nil {
			stats.recordRemainingAsGlobalAbort(batches[i+1:])

			break
		}
	}

	if ctxErr := ctx.Err(); ctxErr != nil && len(errs) == 0 {
		errs = append(errs, ctxErr)
	}

	return joinCappedErrors(errs)
}

func (s *syncStats) recordRemainingAsGlobalAbort(remaining []changeBatch) {
	s.globalAborted = true
	for i := range remaining {
		s.skippedGlobalAbort.Add(int64(len(remaining[i].endpoints)))
	}
}

func (d *StackitDNSProvider) logApplyChangesSummary(
	start time.Time,
	stats *syncStats,
	zoneTracker *zoneAbortTracker,
) {
	fields := []zap.Field{
		zap.Duration("duration", time.Since(start)),
		zap.Bool("dryRun", d.dryRun),
		zap.Int("planned", stats.planned),
		zap.Int64("succeeded", stats.succeeded.Load()),
		zap.Int64("failed", stats.failed.Load()),
		zap.Int64("skippedDependency", stats.skippedDependency.Load()),
		zap.Int64("skippedZoneAbort", stats.skippedZoneAbort.Load()),
		zap.Int64("skippedGlobalAbort", stats.skippedGlobalAbort.Load()),
		zap.Strings("abortedZones", zoneTracker.list()),
		zap.Bool("globalAbort", stats.globalAborted),
	}

	if stats.failed.Load() > 0 || stats.globalAborted {
		d.logger.Warn("apply changes finished with errors", fields...)

		return
	}

	d.logger.Info("apply changes finished", fields...)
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
		if ep.RecordType == endpoint.RecordTypeTXT {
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
	stats *syncStats,
) ([]changeTask, []error) {
	tasks := make([]changeTask, 0, len(batch.endpoints))
	var errs []error

	for _, change := range batch.endpoints {
		if batch.skipIfFailedIn.isFailed(change) {
			stats.skippedDependency.Add(1)
			d.logger.Warn(
				"skipping dependent record set change due to failure in prerequisite phase",
				zap.String("record", change.DNSName),
				zap.String("type", change.RecordType),
				zap.String("action", batch.action),
			)

			continue
		}

		resultZone, found := findBestMatchingZone(change.DNSName, zones)
		if !found {
			err := fmt.Errorf("no matching zone found for %s", change.DNSName)
			d.logger.Error(
				"skipping record set change without matching zone",
				zap.String("record", change.DNSName),
				zap.String("type", change.RecordType),
				zap.String("action", batch.action),
			)
			batch.recordFailuresTo.markFailed(change)
			stats.failed.Add(1)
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
	stats *syncStats,
) (bool, []error) {
	workerChannel := make(chan changeTask, len(tasks))
	resultChannel := make(chan error, len(tasks))

	workerCount := max(1, min(d.workers, len(tasks)))
	var wg sync.WaitGroup
	for i := 0; i < workerCount; i++ {
		wg.Add(1)
		go d.changeWorker(ctx, globalCancel, workerChannel, resultChannel, zoneTracker, failureTracker, &wg)
	}

	for i := range tasks {
		workerChannel <- tasks[i]
	}
	close(workerChannel)

	globalAborted, errs := d.collectBatchResults(len(tasks), resultChannel, stats)

	wg.Wait()

	return globalAborted, errs
}

func (d *StackitDNSProvider) collectBatchResults(
	taskCount int,
	resultChannel <-chan error,
	stats *syncStats,
) (bool, []error) {
	var errs []error
	globalAborted := false
	skippedZoneTasks := 0

	for i := 0; i < taskCount; i++ {
		err := <-resultChannel
		if err == nil {
			stats.succeeded.Add(1)

			continue
		}

		if d.isSkippedTaskError(err, &skippedZoneTasks, stats) {
			continue
		}

		stats.failed.Add(1)
		errs = append(errs, err)
		if !globalAborted && classifyError(err) == scopeGlobal {
			globalAborted = true
			d.logger.Error(
				"global error encountered during batch processing, canceling all remaining tasks",
				errorFields(err)...,
			)
		}
	}

	if skippedZoneTasks > 0 {
		d.logger.Warn("skipped record creations due to zone abort", zap.Int("skippedCount", skippedZoneTasks))
	}

	return globalAborted, errs
}

func (d *StackitDNSProvider) isSkippedTaskError(err error, skippedZoneTasks *int, stats *syncStats) bool {
	if errors.Is(err, context.Canceled) {
		stats.skippedGlobalAbort.Add(1)

		return true
	}

	if errors.Is(err, errZoneAborted) {
		*skippedZoneTasks++
		stats.skippedZoneAbort.Add(1)

		return true
	}

	return false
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

func errorFields(err error) []zap.Field {
	scope := classifyError(err)
	fields := []zap.Field{
		zap.String("scope", scope.String()),
		zap.Error(err),
	}

	var oapiErr *oapierror.GenericOpenAPIError
	if errors.As(err, &oapiErr) {
		fields = append(fields, zap.Int("statusCode", oapiErr.StatusCode))
	}

	return fields
}

func getTaskLogFields(change changeTask) []zap.Field {
	return getLogFields(change.change, change.action, change.zone)
}

// changeWorker listens for tasks on the workerChannel and executes the appropriate API call.
// It respects both global context cancellation and per-zone abort states.
func (d *StackitDNSProvider) changeWorker(
	ctx context.Context,
	globalCancel context.CancelFunc,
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
			d.recordWorkerError(change, err, zoneTracker, globalCancel)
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
	globalCancel context.CancelFunc,
) {
	if errors.Is(err, context.Canceled) {
		return
	}

	logFields := append(getTaskLogFields(change), errorFields(err)...)

	switch classifyError(err) {
	case scopeZone:
		if zoneTracker.abort(change.zone) {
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
		globalCancel()
	}
}

// createRRSet creates a new record set in the stackitprovider for the given endpoint.
func (d *StackitDNSProvider) createRRSet(
	ctx context.Context,
	change *endpoint.Endpoint,
	resultZone *stackitdnsclient.Zone,
) error {
	logFields := getTaskLogFields(changeTask{change: change, action: CREATE, zone: resultZone})
	d.logger.Debug("create record set", logFields...)

	if d.dryRun {
		d.logger.Info("dry run, skipping", logFields...)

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

	logFields := append(
		getTaskLogFields(changeTask{change: change, action: UPDATE, zone: resultZone}),
		zap.String("recordSetId", resultRRSet.Id),
	)
	d.logger.Debug("update record set", logFields...)

	if d.dryRun {
		d.logger.Info("dry run, skipping", logFields...)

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

	logFields := append(
		getTaskLogFields(changeTask{change: change, action: DELETE, zone: resultZone}),
		zap.String("recordSetId", resultRRSet.Id),
	)
	d.logger.Debug("delete record set", logFields...)

	if d.dryRun {
		d.logger.Info("dry run, skipping", logFields...)

		return nil
	}

	_, err = d.apiClient.DefaultAPI.DeleteRecordSet(ctx, d.projectId, resultZone.Id, resultRRSet.Id).Execute()
	if err != nil {
		return err
	}

	d.logger.Info("delete record set successfully", logFields...)

	return nil
}
