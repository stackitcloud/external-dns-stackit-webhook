package stackitprovider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stackitcloud/stackit-sdk-go/core/oapierror"
	stackitdnsclient "github.com/stackitcloud/stackit-sdk-go/services/dns/v1api"
	"github.com/stretchr/testify/assert"
	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/plan"
)

type ChangeType int

const (
	Create ChangeType = iota
	Update
	Delete
)

func TestApplyChanges(t *testing.T) {
	t.Parallel()

	testingData := []struct {
		changeType ChangeType
	}{
		{changeType: Create},
		{changeType: Update},
		{changeType: Delete},
	}

	for _, data := range testingData {
		testApplyChanges(t, data.changeType)
	}
}

func testApplyChanges(t *testing.T, changeType ChangeType) {
	t.Helper()
	ctx := context.Background()
	validZoneResponse := getValidResponseZoneAllBytes(t)
	validRRSetResponse := getValidResponseRRSetAllBytes(t)
	invalidZoneResponse := []byte(`{"invalid: "json"`)

	// Test cases
	tests := getApplyChangesBasicTestCases(validZoneResponse, validRRSetResponse, invalidZoneResponse)

	for _, tt := range tests { //nolint: gocritic // this is a test
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			mux := http.NewServeMux()
			server := httptest.NewServer(mux)

			// Set up common endpoint for all types of changes
			setUpCommonEndpoints(mux, tt.responseZone, tt.responseZoneCode)

			// Set up change type-specific endpoints
			setUpChangeTypeEndpoints(t, mux, tt.responseRrset, tt.responseRrsetCode, changeType)

			defer server.Close()

			stackitDnsProvider, err := getDefaultTestProvider(server)
			assert.NoError(t, err)

			// Set up the changes according to the change type
			changes := getChangeTypeChanges(changeType)

			err = stackitDnsProvider.ApplyChanges(ctx, changes)
			if tt.expectErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestNoMatchingZoneFound(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	validZoneResponse := getValidResponseZoneAllBytes(t)

	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	// Set up common endpoint for all types of changes
	setUpCommonEndpoints(mux, validZoneResponse, http.StatusOK)

	stackitDnsProvider, err := getDefaultTestProvider(server)
	assert.NoError(t, err)

	changes := &plan.Changes{
		Create: []*endpoint.Endpoint{
			{DNSName: "notfound.com", Targets: endpoint.Targets{"test.notfound.com"}},
		},
		UpdateNew: []*endpoint.Endpoint{},
		Delete:    []*endpoint.Endpoint{},
	}

	err = stackitDnsProvider.ApplyChanges(ctx, changes)
	assert.Error(t, err)
}

func TestNoRRSetFound(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	validZoneResponse := getValidResponseZoneAllBytes(t)
	rrSets := getValidResponseRRSetAll()
	rrSets.RrSets[0].Name = "notfound.test.com"
	validRRSetResponse, err := json.Marshal(rrSets)
	assert.NoError(t, err)

	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	// Set up common endpoint for all types of changes
	setUpCommonEndpoints(mux, validZoneResponse, http.StatusOK)

	mux.HandleFunc(
		"/v1/projects/1234/zones/1234/rrsets",
		responseHandler(validRRSetResponse, http.StatusOK),
	)

	stackitDnsProvider, err := getDefaultTestProvider(server)
	assert.NoError(t, err)

	changes := &plan.Changes{
		UpdateNew: []*endpoint.Endpoint{
			{DNSName: "test.com", Targets: endpoint.Targets{"notfound.test.com"}},
		},
	}

	err = stackitDnsProvider.ApplyChanges(ctx, changes)
	assert.Error(t, err)
}

func TestPartialUpdate(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	validZoneResponse := getValidResponseZoneAllBytes(t)

	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	// Set up common endpoint for all types of changes
	setUpCommonEndpoints(mux, validZoneResponse, http.StatusOK)
	// Set up change type-specific endpoints
	// based on setUpChangeTypeEndpoints(t, mux, validRRSetResponse, http.StatusOK, Update)
	// but extended to check that the rrset is updated
	rrSetUpdated := false
	mux.HandleFunc(
		"/v1/projects/1234/zones/1234/rrsets/1234",
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			fmt.Println(r.Method)
			if r.Method == http.MethodPatch {
				rrSetUpdated = true
			}
		},
	)
	mux.HandleFunc(
		"/v1/projects/1234/zones/1234/rrsets",
		func(w http.ResponseWriter, r *http.Request) {
			getRrsetsResponseRecordsNonPaged(t, w, "test.com.", "1.2.3.4", "1234")
		},
	)
	mux.HandleFunc(
		"/v1/projects/1234/zones/5678/rrsets",
		func(w http.ResponseWriter, r *http.Request) {
			getRrsetsResponseRecordsNonPaged(t, w, "test2.com.", "5.6.7.8", "5678")
		},
	)

	stackitDnsProvider, err := getDefaultTestProvider(server)
	assert.NoError(t, err)

	// Create update change
	changes := getChangeTypeChanges(Update)
	// Add task to create invalid endpoint
	changes.Create = []*endpoint.Endpoint{
		{DNSName: "notfound.com", Targets: endpoint.Targets{"test.notfound.com"}},
	}

	err = stackitDnsProvider.ApplyChanges(ctx, changes)
	assert.Error(t, err)
	assert.True(t, rrSetUpdated, "rrset was not updated")
}

func TestFailFastCancellation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	validZoneResponse := getValidResponseZoneAllBytes(t)

	var requestCount atomic.Int32
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	setUpCommonEndpoints(mux, validZoneResponse, http.StatusOK)

	mux.HandleFunc("/v1/projects/1234/zones/1234/rrsets", func(w http.ResponseWriter, r *http.Request) {
		requestCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		// Force the first requests to fail with a quota-like error
		w.WriteHeader(http.StatusUnprocessableEntity)
		w.Write([]byte(`{"message": "quota exceeded"}`))
	})

	stackitDnsProvider, err := getDefaultTestProvider(server)
	assert.NoError(t, err)

	// Create a large batch of changes in zone 1234 (test.com) to ensure the queue fills up and tests zone cancellation
	endpoints := make([]*endpoint.Endpoint, 0, 50)
	for i := 0; i < 50; i++ {
		endpoints = append(endpoints, &endpoint.Endpoint{
			DNSName:    fmt.Sprintf("sub%d.test.com", i),
			Targets:    endpoint.Targets{"1.2.3.4"},
			RecordType: "A",
		})
	}

	changes := &plan.Changes{
		Create: endpoints,
	}

	err = stackitDnsProvider.ApplyChanges(ctx, changes)
	assert.Error(t, err)

	// If fail-fast is working, the request count should be significantly less than 50
	// because the zone abort stops the remaining workers from executing HTTP requests for that zone.
	assert.Less(t, int(requestCount.Load()), 50, "expected fail-fast to cancel remaining requests")
}

func TestPerZoneIsolationOnQuotaExceeded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	validZoneResponse := getValidResponseZoneAllBytes(t)
	validRRSetResponse := getValidResponseRRSetAllBytes(t)

	var zone1234Requests atomic.Int32
	var zone5678Requests atomic.Int32

	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	setUpCommonEndpoints(mux, validZoneResponse, http.StatusOK)

	// Zone 1234 fails with 422 Quota Exceeded
	mux.HandleFunc("/v1/projects/1234/zones/1234/rrsets", func(w http.ResponseWriter, r *http.Request) {
		zone1234Requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		w.Write([]byte(`{"message": "quota exceeded"}`))
	})

	// Zone 5678 succeeds
	mux.HandleFunc("/v1/projects/1234/zones/5678/rrsets", func(w http.ResponseWriter, r *http.Request) {
		zone5678Requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		w.Write(validRRSetResponse)
	})

	stackitDnsProvider, err := getDefaultTestProvider(server)
	assert.NoError(t, err)
	stackitDnsProvider.workers = 4

	endpoints := make([]*endpoint.Endpoint, 0, 100)
	for i := 0; i < 50; i++ {
		endpoints = append(endpoints, &endpoint.Endpoint{
			DNSName:    fmt.Sprintf("sub%d.test.com", i),
			Targets:    endpoint.Targets{"1.2.3.4"},
			RecordType: "A",
		})
	}
	for i := 0; i < 50; i++ {
		endpoints = append(endpoints, &endpoint.Endpoint{
			DNSName:    fmt.Sprintf("sub%d.test2.com", i),
			Targets:    endpoint.Targets{"5.6.7.8"},
			RecordType: "A",
		})
	}

	changes := &plan.Changes{
		Create: endpoints,
	}

	err = stackitDnsProvider.ApplyChanges(ctx, changes)
	assert.Error(t, err)

	// Zone 1234 should have aborted early (fewer than 50 requests with 4 workers)
	assert.Less(t, int(zone1234Requests.Load()), 50, "expected zone 1234 to abort remaining tasks after quota error")
	// Zone 5678 should have processed all 50 records despite Zone 1234 failing
	assert.Equal(t, 50, int(zone5678Requests.Load()), "expected healthy zone 5678 to process all records")
}

func TestRecordLevelErrorsDoNotStopHealthyRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	validZoneResponse := getValidResponseZoneAllBytes(t)
	validRRSetResponse := getValidResponseRRSetAllBytes(t)

	var zone1234Requests atomic.Int32

	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	setUpCommonEndpoints(mux, validZoneResponse, http.StatusOK)

	// First request in zone 1234 returns 400 Bad Request, subsequent requests succeed
	mux.HandleFunc("/v1/projects/1234/zones/1234/rrsets", func(w http.ResponseWriter, r *http.Request) {
		count := zone1234Requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if count == 1 {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"message": "invalid record"}`))

			return
		}
		w.WriteHeader(http.StatusAccepted)
		w.Write(validRRSetResponse)
	})

	stackitDnsProvider, err := getDefaultTestProvider(server)
	assert.NoError(t, err)

	changes := &plan.Changes{
		Create: []*endpoint.Endpoint{
			// 1. Unmatched zone error
			{DNSName: "unmatched.invalid.org", Targets: endpoint.Targets{"1.2.3.4"}, RecordType: "A"},
			// 2. TXT record (succeeds in createTXT batch if not first, or test within same batch)
			{DNSName: "bad.test.com", Targets: endpoint.Targets{"1.2.3.4"}, RecordType: "A"},
			// 3. Healthy record in the same zone
			{DNSName: "good1.test.com", Targets: endpoint.Targets{"1.2.3.4"}, RecordType: "A"},
			// 4. Another healthy record in the same zone
			{DNSName: "good2.test.com", Targets: endpoint.Targets{"1.2.3.4"}, RecordType: "A"},
		},
	}

	err = stackitDnsProvider.ApplyChanges(ctx, changes)
	assert.Error(t, err)
	assert.ErrorContains(t, err, "no matching zone found for unmatched.invalid.org")

	// All 3 valid-zone records should have been attempted (1 failed with 400, 2 succeeded)
	assert.Equal(t, 3, int(zone1234Requests.Load()), "expected all records in matching zone to be processed despite 400 and unmatched zone errors")
}

func TestGlobalErrorCancelsAllZonesAndBatches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	validZoneResponse := getValidResponseZoneAllBytes(t)

	var totalRequests atomic.Int32

	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	setUpCommonEndpoints(mux, validZoneResponse, http.StatusOK)

	// Return 429 Too Many Requests (global error)
	mux.HandleFunc("/v1/projects/1234/zones/1234/rrsets", func(w http.ResponseWriter, r *http.Request) {
		totalRequests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"message": "rate limit exceeded"}`))
	})
	mux.HandleFunc("/v1/projects/1234/zones/5678/rrsets", func(w http.ResponseWriter, r *http.Request) {
		totalRequests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
	})

	stackitDnsProvider, err := getDefaultTestProvider(server)
	assert.NoError(t, err)

	changes := &plan.Changes{
		Create: []*endpoint.Endpoint{
			// Phase 5 (createTXT) - hits 429 on zone 1234
			{DNSName: "txt1.test.com", Targets: endpoint.Targets{"heritage=external-dns"}, RecordType: "TXT"},
			{DNSName: "txt2.test2.com", Targets: endpoint.Targets{"heritage=external-dns"}, RecordType: "TXT"},
			// Phase 6 (createOther) - should never be reached because global abort stops subsequent batches
			{DNSName: "app1.test2.com", Targets: endpoint.Targets{"5.6.7.8"}, RecordType: "A"},
		},
	}

	err = stackitDnsProvider.ApplyChanges(ctx, changes)
	assert.Error(t, err)
	assert.Equal(t, 1, int(totalRequests.Load()), "expected global 429 error to abort remaining tasks and subsequent batches across all zones")
}

func TestClassifyError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		expected errorScope
	}{
		{"400 Bad Request is record-scoped", &oapierror.GenericOpenAPIError{StatusCode: http.StatusBadRequest}, scopeRecord},
		{"404 Not Found is record-scoped", &oapierror.GenericOpenAPIError{StatusCode: http.StatusNotFound}, scopeRecord},
		{"409 Conflict is record-scoped", &oapierror.GenericOpenAPIError{StatusCode: http.StatusConflict}, scopeRecord},
		{"422 Unprocessable Entity is zone-scoped", &oapierror.GenericOpenAPIError{StatusCode: http.StatusUnprocessableEntity}, scopeZone},
		{"401 Unauthorized is global-scoped", &oapierror.GenericOpenAPIError{StatusCode: http.StatusUnauthorized}, scopeGlobal},
		{"403 Forbidden is global-scoped", &oapierror.GenericOpenAPIError{StatusCode: http.StatusForbidden}, scopeGlobal},
		{"429 Too Many Requests is global-scoped", &oapierror.GenericOpenAPIError{StatusCode: http.StatusTooManyRequests}, scopeGlobal},
		{"500 Internal Server Error is global-scoped", &oapierror.GenericOpenAPIError{StatusCode: http.StatusInternalServerError}, scopeGlobal},
		{"503 Service Unavailable is global-scoped", &oapierror.GenericOpenAPIError{StatusCode: http.StatusServiceUnavailable}, scopeGlobal},
		{"context.DeadlineExceeded is global-scoped", context.DeadlineExceeded, scopeGlobal},
		{"url.Error is global-scoped", &url.Error{Op: "Post", URL: "https://dns.api.stackit.cloud", Err: errors.New("connection refused")}, scopeGlobal},
		{"net.Error is global-scoped", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("i/o timeout")}, scopeGlobal},
		{"Non-OpenAPI error is record-scoped", errors.New("record not found on record sets"), scopeRecord},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, classifyError(tt.err))
		})
	}
}

func setupPhaseOrderServer(t *testing.T, recordOp func(string)) *httptest.Server {
	t.Helper()

	validZoneResponse := getValidResponseZoneAllBytes(t)
	validRRSetResponse := getValidResponseRRSetAllBytes(t)

	mux := http.NewServeMux()
	server := httptest.NewServer(mux)

	setUpCommonEndpoints(mux, validZoneResponse, http.StatusOK)

	mux.HandleFunc("/v1/projects/1234/zones/1234/rrsets", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			nameLike := r.URL.Query().Get("name[like]")
			rrSets := stackitdnsclient.ListRecordSetsResponse{
				ItemsPerPage: int32(20),
				Message:      new("success"),
				RrSets: []stackitdnsclient.RecordSet{
					{Id: "id-a-" + nameLike, Name: nameLike, Type: "A", Ttl: int32(300), Records: []stackitdnsclient.Record{{Content: "1.2.3.4"}}},
					{Id: "id-txt-" + nameLike, Name: nameLike, Type: "TXT", Ttl: int32(300), Records: []stackitdnsclient.Record{{Content: "heritage=external-dns"}}},
				},
				TotalItems: int32(2),
				TotalPages: int32(1),
			}
			respBytes, err := json.Marshal(rrSets)
			assert.NoError(t, err)
			w.WriteHeader(http.StatusOK)
			w.Write(respBytes)

			return
		}

		if r.Method == http.MethodPost {
			var payload stackitdnsclient.CreateRecordSetPayload
			err := json.NewDecoder(r.Body).Decode(&payload)
			assert.NoError(t, err)
			recordOp(fmt.Sprintf("CREATE:%s:%s", payload.Type, payload.Name))
			w.WriteHeader(http.StatusAccepted)
			w.Write(validRRSetResponse)
		}
	})

	mux.HandleFunc("/v1/projects/1234/zones/1234/rrsets/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		rrSetID := r.URL.Path[len("/v1/projects/1234/zones/1234/rrsets/"):]
		switch r.Method {
		case http.MethodDelete:
			recordOp("DELETE:" + rrSetID)
			w.WriteHeader(http.StatusAccepted)
		case http.MethodPatch:
			recordOp("UPDATE:" + rrSetID)
			w.WriteHeader(http.StatusAccepted)
		}
	})

	return server
}

func TestPhaseExecutionOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	var mu sync.Mutex
	var recordedOps []string

	server := setupPhaseOrderServer(t, func(op string) {
		mu.Lock()
		defer mu.Unlock()
		recordedOps = append(recordedOps, op)
	})
	defer server.Close()

	stackitDnsProvider, err := getDefaultTestProvider(server)
	assert.NoError(t, err)

	changes := &plan.Changes{
		Delete: []*endpoint.Endpoint{
			{DNSName: "del.test.com", Targets: endpoint.Targets{"heritage=external-dns"}, RecordType: "TXT"},
			{DNSName: "del.test.com", Targets: endpoint.Targets{"1.2.3.4"}, RecordType: "A"},
		},
		UpdateNew: []*endpoint.Endpoint{
			{DNSName: "upd.test.com", Targets: endpoint.Targets{"1.2.3.5"}, RecordType: "A"},
			{DNSName: "upd.test.com", Targets: endpoint.Targets{"heritage=external-dns"}, RecordType: "TXT"},
		},
		Create: []*endpoint.Endpoint{
			{DNSName: "add.test.com", Targets: endpoint.Targets{"1.2.3.6"}, RecordType: "A"},
			{DNSName: "add.test.com", Targets: endpoint.Targets{"heritage=external-dns"}, RecordType: "TXT"},
		},
	}

	err = stackitDnsProvider.ApplyChanges(ctx, changes)
	assert.NoError(t, err)

	expectedOrder := []string{
		"DELETE:id-a-del.test.com.",
		"DELETE:id-txt-del.test.com.",
		"UPDATE:id-txt-upd.test.com.",
		"UPDATE:id-a-upd.test.com.",
		"CREATE:TXT:add.test.com.",
		"CREATE:A:add.test.com.",
	}
	assert.Equal(t, expectedOrder, recordedOps)
}

func TestEmptyChangesNoOp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	var zoneRequests atomic.Int32
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	mux.HandleFunc("/v1/projects/1234/zones", func(w http.ResponseWriter, r *http.Request) {
		zoneRequests.Add(1)
		w.WriteHeader(http.StatusOK)
	})

	stackitDnsProvider, err := getDefaultTestProvider(server)
	assert.NoError(t, err)

	err = stackitDnsProvider.ApplyChanges(ctx, &plan.Changes{})
	assert.NoError(t, err)
	assert.Equal(t, 0, int(zoneRequests.Load()), "expected no API requests when changes are empty")
}

func TestDryRunSkipsMutations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	validZoneResponse := getValidResponseZoneAllBytes(t)

	var mutationRequests atomic.Int32
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	setUpCommonEndpoints(mux, validZoneResponse, http.StatusOK)

	mux.HandleFunc("/v1/projects/1234/zones/1234/rrsets", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			getRrsetsResponseRecordsNonPaged(t, w, "test.com.", "1.2.3.4", "1234")

			return
		}
		mutationRequests.Add(1)
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("/v1/projects/1234/zones/1234/rrsets/1234", func(w http.ResponseWriter, r *http.Request) {
		mutationRequests.Add(1)
		w.WriteHeader(http.StatusAccepted)
	})

	stackitDnsProvider, err := getDefaultTestProvider(server)
	assert.NoError(t, err)
	stackitDnsProvider.dryRun = true

	changes := &plan.Changes{
		Create: []*endpoint.Endpoint{
			{DNSName: "new.test.com", Targets: endpoint.Targets{"1.2.3.4"}, RecordType: "A"},
		},
		UpdateNew: []*endpoint.Endpoint{
			{DNSName: "test.com", Targets: endpoint.Targets{"1.2.3.5"}, RecordType: "A"},
		},
		Delete: []*endpoint.Endpoint{
			{DNSName: "test.com", Targets: endpoint.Targets{"1.2.3.4"}, RecordType: "A"},
		},
	}

	err = stackitDnsProvider.ApplyChanges(ctx, changes)
	assert.NoError(t, err)
	assert.Equal(t, 0, int(mutationRequests.Load()), "expected zero POST/PATCH/DELETE requests in dry-run mode")
}

func TestDeleteAndUpdateRecordLevelIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	validZoneResponse := getValidResponseZoneAllBytes(t)

	var deleteSuccessCount atomic.Int32
	var updateSuccessCount atomic.Int32

	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	setUpCommonEndpoints(mux, validZoneResponse, http.StatusOK)

	mux.HandleFunc("/v1/projects/1234/zones/1234/rrsets", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		nameLike := r.URL.Query().Get("name[like]")

		// Simulate "missing.test.com." not existing in STACKIT DNS
		if nameLike == "missing.test.com." {
			emptyResp, err := json.Marshal(stackitdnsclient.ListRecordSetsResponse{
				ItemsPerPage: int32(20),
				Message:      new("success"),
				RrSets:       []stackitdnsclient.RecordSet{},
				TotalItems:   int32(0),
				TotalPages:   int32(1),
			})
			assert.NoError(t, err)
			w.WriteHeader(http.StatusOK)
			w.Write(emptyResp)

			return
		}

		getRrsetsResponseRecordsNonPaged(t, w, nameLike, "1.2.3.4", "id-"+nameLike)
	})

	mux.HandleFunc("/v1/projects/1234/zones/1234/rrsets/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodDelete {
			deleteSuccessCount.Add(1)
		}
		if r.Method == http.MethodPatch {
			updateSuccessCount.Add(1)
		}
		w.WriteHeader(http.StatusAccepted)
	})

	stackitDnsProvider, err := getDefaultTestProvider(server)
	assert.NoError(t, err)

	changes := &plan.Changes{
		Delete: []*endpoint.Endpoint{
			{DNSName: "missing.test.com", Targets: endpoint.Targets{"1.2.3.4"}, RecordType: "A"},
			{DNSName: "valid-del.test.com", Targets: endpoint.Targets{"1.2.3.4"}, RecordType: "A"},
		},
		UpdateNew: []*endpoint.Endpoint{
			{DNSName: "missing.test.com", Targets: endpoint.Targets{"1.2.3.5"}, RecordType: "A"},
			{DNSName: "valid-upd.test.com", Targets: endpoint.Targets{"1.2.3.5"}, RecordType: "A"},
		},
	}

	err = stackitDnsProvider.ApplyChanges(ctx, changes)
	assert.Error(t, err)
	assert.ErrorContains(t, err, "record not found on record sets")
	assert.Equal(t, 1, int(deleteSuccessCount.Load()), "expected valid delete to succeed despite missing record in same batch")
	assert.Equal(t, 1, int(updateSuccessCount.Load()), "expected valid update to succeed despite missing record in same batch")
}

func TestFailedTXTCreateSkipsDependentTargetCreate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	validZoneResponse := getValidResponseZoneAllBytes(t)
	validRRSetResponse := getValidResponseRRSetAllBytes(t)

	var mu sync.Mutex
	var createdRecords []string

	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	setUpCommonEndpoints(mux, validZoneResponse, http.StatusOK)

	mux.HandleFunc("/v1/projects/1234/zones/1234/rrsets", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var payload stackitdnsclient.CreateRecordSetPayload
		err := json.NewDecoder(r.Body).Decode(&payload)
		assert.NoError(t, err)

		// Fail TXT creation for "a-foo.test.com." with 409 Conflict
		if payload.Type == "TXT" && payload.Name == "a-foo.test.com." {
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(`{"message": "rrset already exists"}`))

			return
		}

		mu.Lock()
		createdRecords = append(createdRecords, fmt.Sprintf("%s:%s", payload.Type, payload.Name))
		mu.Unlock()

		w.WriteHeader(http.StatusAccepted)
		w.Write(validRRSetResponse)
	})

	stackitDnsProvider, err := getDefaultTestProvider(server)
	assert.NoError(t, err)

	changes := &plan.Changes{
		Create: []*endpoint.Endpoint{
			// Ownership TXT for foo.test.com (with external-dns OwnedRecordLabelKey) -> fails with 409
			{
				DNSName:    "a-foo.test.com",
				Targets:    endpoint.Targets{"heritage=external-dns,external-dns/owner=default"},
				RecordType: "TXT",
				Labels:     endpoint.Labels{endpoint.OwnedRecordLabelKey: "foo.test.com"},
			},
			// Target A record for foo.test.com -> must be skipped because its TXT failed
			{
				DNSName:    "foo.test.com",
				Targets:    endpoint.Targets{"1.2.3.4"},
				RecordType: "A",
			},
			// Ownership TXT and A record for healthy bar.test.com -> both must succeed
			{
				DNSName:    "a-bar.test.com",
				Targets:    endpoint.Targets{"heritage=external-dns,external-dns/owner=default"},
				RecordType: "TXT",
				Labels:     endpoint.Labels{endpoint.OwnedRecordLabelKey: "bar.test.com"},
			},
			{
				DNSName:    "bar.test.com",
				Targets:    endpoint.Targets{"1.2.3.5"},
				RecordType: "A",
			},
		},
	}

	err = stackitDnsProvider.ApplyChanges(ctx, changes)
	assert.Error(t, err)
	assert.Equal(t, []string{"TXT:a-bar.test.com.", "A:bar.test.com."}, createdRecords, "expected foo.test.com A record to be skipped when its ownership TXT creation failed")
}

//nolint:funlen // keeps full end-to-end test setup and assertions in one function
func TestFailedTargetDeleteSkipsDependentTXTDelete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	validZoneResponse := getValidResponseZoneAllBytes(t)

	var mu sync.Mutex
	var deletedIDs []string

	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	setUpCommonEndpoints(mux, validZoneResponse, http.StatusOK)

	mux.HandleFunc("/v1/projects/1234/zones/1234/rrsets", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		nameLike := r.URL.Query().Get("name[like]")
		rrSets := stackitdnsclient.ListRecordSetsResponse{
			ItemsPerPage: int32(20),
			Message:      new("success"),
			RrSets: []stackitdnsclient.RecordSet{
				{Id: "id-a-" + nameLike, Name: nameLike, Type: "A", Ttl: int32(300), Records: []stackitdnsclient.Record{{Content: "1.2.3.4"}}},
				{Id: "id-txt-" + nameLike, Name: nameLike, Type: "TXT", Ttl: int32(300), Records: []stackitdnsclient.Record{{Content: "heritage=external-dns"}}},
			},
			TotalItems: int32(2),
			TotalPages: int32(1),
		}
		respBytes, err := json.Marshal(rrSets)
		assert.NoError(t, err)
		w.WriteHeader(http.StatusOK)
		w.Write(respBytes)
	})

	mux.HandleFunc("/v1/projects/1234/zones/1234/rrsets/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		rrSetID := r.URL.Path[len("/v1/projects/1234/zones/1234/rrsets/"):]

		// Fail deleting the A record for foo.test.com. with 400 Bad Request
		if rrSetID == "id-a-foo.test.com." {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"message": "cannot delete record"}`))

			return
		}

		mu.Lock()
		deletedIDs = append(deletedIDs, rrSetID)
		mu.Unlock()

		w.WriteHeader(http.StatusAccepted)
	})

	stackitDnsProvider, err := getDefaultTestProvider(server)
	assert.NoError(t, err)

	changes := &plan.Changes{
		Delete: []*endpoint.Endpoint{
			// Target A record for foo.test.com -> fails with 400
			{
				DNSName:    "foo.test.com",
				Targets:    endpoint.Targets{"1.2.3.4"},
				RecordType: "A",
			},
			// Ownership TXT for foo.test.com -> must NOT be deleted because its target A record failed to delete
			{
				DNSName:    "a-foo.test.com",
				Targets:    endpoint.Targets{"heritage=external-dns"},
				RecordType: "TXT",
				Labels:     endpoint.Labels{endpoint.OwnedRecordLabelKey: "foo.test.com"},
			},
			// Healthy bar.test.com A + TXT -> both must be deleted
			{
				DNSName:    "bar.test.com",
				Targets:    endpoint.Targets{"1.2.3.5"},
				RecordType: "A",
			},
			{
				DNSName:    "a-bar.test.com",
				Targets:    endpoint.Targets{"heritage=external-dns"},
				RecordType: "TXT",
				Labels:     endpoint.Labels{endpoint.OwnedRecordLabelKey: "bar.test.com"},
			},
		},
	}

	err = stackitDnsProvider.ApplyChanges(ctx, changes)
	assert.Error(t, err)
	assert.Equal(t, []string{"id-a-bar.test.com.", "id-txt-a-bar.test.com."}, deletedIDs, "expected foo.test.com TXT record deletion to be skipped when its A record deletion failed")
}

func TestJoinCappedErrors(t *testing.T) {
	t.Parallel()

	assert.NoError(t, joinCappedErrors(nil))

	errs := make([]error, 0, 15)
	for i := 1; i <= 15; i++ {
		errs = append(errs, fmt.Errorf("err-%d", i))
	}

	joined := joinCappedErrors(errs)
	assert.Error(t, joined)
	assert.ErrorContains(t, joined, "err-1")
	assert.ErrorContains(t, joined, "err-10")
	assert.NotContains(t, joined.Error(), "err-11")
	assert.ErrorContains(t, joined, "... and 5 more errors")
}

func TestSyncStatsCountersAddUpToPlanned(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	validRRSetResponse := getValidResponseRRSetAllBytes(t)

	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	// Zone 1234 (test.com): first request succeeds, second returns 422 (zone abort),
	// Zone 5678 (test2.com): returns 429 (global abort).
	mux.HandleFunc("/v1/projects/1234/zones/1234/rrsets", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var payload stackitdnsclient.CreateRecordSetPayload
		err := json.NewDecoder(r.Body).Decode(&payload)
		assert.NoError(t, err)

		if payload.Name == "ok.test.com." {
			w.WriteHeader(http.StatusAccepted)
			w.Write(validRRSetResponse)

			return
		}

		w.WriteHeader(http.StatusUnprocessableEntity)
		w.Write([]byte(`{"message": "quota exceeded"}`))
	})

	mux.HandleFunc("/v1/projects/1234/zones/5678/rrsets", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"message": "rate limit exceeded"}`))
	})

	stackitDnsProvider, err := getDefaultTestProvider(server)
	assert.NoError(t, err)

	zones := getValidZoneResponseAll().Zones
	failedCreates := newFailedRecordTracker()

	createTXTBatch := []*endpoint.Endpoint{
		// 1. Unmatched zone -> failed (+1), marks foo.unmatched.org failed
		{DNSName: "a-foo.unmatched.org", RecordType: "TXT", Targets: endpoint.Targets{"heritage=external-dns"}, Labels: endpoint.Labels{endpoint.OwnedRecordLabelKey: "foo.unmatched.org"}},
		// 2. Succeeds -> succeeded (+1)
		{DNSName: "ok.test.com", RecordType: "TXT", Targets: endpoint.Targets{"heritage=external-dns"}},
		// 3. Fails with 422 -> failed (+1), aborts zone 1234
		{DNSName: "quota1.test.com", RecordType: "TXT", Targets: endpoint.Targets{"heritage=external-dns"}},
		// 4. Skipped due to zone 1234 abort -> skippedZoneAbort (+1)
		{DNSName: "quota2.test.com", RecordType: "TXT", Targets: endpoint.Targets{"heritage=external-dns"}},
	}

	createOtherBatch := []*endpoint.Endpoint{
		// 5. Skipped due to prerequisite TXT failure -> skippedDependency (+1)
		{DNSName: "foo.unmatched.org", RecordType: "A", Targets: endpoint.Targets{"1.2.3.4"}},
		// 6. Fails with 429 -> failed (+1), triggers global abort
		{DNSName: "rate1.test2.com", RecordType: "A", Targets: endpoint.Targets{"5.6.7.8"}},
		// 7. Canceled in-batch due to global abort -> skippedGlobalAbort (+1)
		{DNSName: "rate2.test2.com", RecordType: "A", Targets: endpoint.Targets{"5.6.7.8"}},
	}

	trailingBatch := []*endpoint.Endpoint{
		// 8 & 9. Never started because prior batch triggered global abort -> skippedGlobalAbort (+2)
		{DNSName: "never1.test.com", RecordType: "A", Targets: endpoint.Targets{"1.2.3.4"}},
		{DNSName: "never2.test.com", RecordType: "A", Targets: endpoint.Targets{"1.2.3.4"}},
	}

	batches := []changeBatch{
		{phase: "create/txt", endpoints: createTXTBatch, action: CREATE, recordFailuresTo: failedCreates},
		{phase: "create/other", endpoints: createOtherBatch, action: CREATE, skipIfFailedIn: failedCreates},
		{phase: "trailing", endpoints: trailingBatch, action: CREATE},
	}

	totalPlanned := len(createTXTBatch) + len(createOtherBatch) + len(trailingBatch)
	stats := &syncStats{planned: totalPlanned}

	err = stackitDnsProvider.executeBatches(ctx, batches, zones, stats)
	assert.Error(t, err)

	assert.Equal(t, int64(1), stats.succeeded.Load(), "succeeded count mismatch")
	assert.Equal(t, int64(3), stats.failed.Load(), "failed count mismatch")
	assert.Equal(t, int64(1), stats.skippedDependency.Load(), "skippedDependency count mismatch")
	assert.Equal(t, int64(1), stats.skippedZoneAbort.Load(), "skippedZoneAbort count mismatch")
	assert.Equal(t, int64(3), stats.skippedGlobalAbort.Load(), "skippedGlobalAbort count mismatch")

	accountedTotal := stats.succeeded.Load() +
		stats.failed.Load() +
		stats.skippedDependency.Load() +
		stats.skippedZoneAbort.Load() +
		stats.skippedGlobalAbort.Load()
	assert.Equal(t, int64(stats.planned), accountedTotal, "expected sum of all counters to equal planned")
}

func TestApplyChangesNilAndParentContextCanceled(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	setUpCommonEndpoints(mux, getValidResponseZoneAllBytes(t), http.StatusOK)

	stackitDnsProvider, err := getDefaultTestProvider(server)
	assert.NoError(t, err)

	assert.NoError(t, stackitDnsProvider.ApplyChanges(context.Background(), nil))

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	zones := getValidZoneResponseAll().Zones
	batches := []changeBatch{
		{
			phase:  "create/txt",
			action: CREATE,
			endpoints: []*endpoint.Endpoint{
				{DNSName: "txt.test.com", RecordType: endpoint.RecordTypeTXT, Targets: endpoint.Targets{"heritage=external-dns"}},
			},
		},
		{
			phase:  "create/other",
			action: CREATE,
			endpoints: []*endpoint.Endpoint{
				{DNSName: "app.test.com", RecordType: endpoint.RecordTypeA, Targets: endpoint.Targets{"1.2.3.4"}},
			},
		},
	}

	stats := &syncStats{planned: 2}
	err = stackitDnsProvider.executeBatches(canceledCtx, batches, zones, stats)
	assert.ErrorIs(t, err, context.Canceled)
	assert.True(t, stats.globalAborted)
	assert.Equal(t, int64(2), stats.skippedGlobalAbort.Load())
}

// setUpCommonEndpoints for all change types.
func setUpCommonEndpoints(mux *http.ServeMux, responseZone []byte, responseZoneCode int) {
	mux.HandleFunc("/v1/projects/1234/zones", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(responseZoneCode)
		w.Write(responseZone)
	})
}

// setUpChangeTypeEndpoints for type-specific endpoints.
func setUpChangeTypeEndpoints(
	t *testing.T,
	mux *http.ServeMux,
	responseRrset []byte,
	responseRrsetCode int,
	changeType ChangeType,
) {
	t.Helper()

	switch changeType {
	case Create:
		mux.HandleFunc(
			"/v1/projects/1234/zones/1234/rrsets",
			responseHandler(responseRrset, responseRrsetCode),
		)
	case Update, Delete:
		mux.HandleFunc(
			"/v1/projects/1234/zones/1234/rrsets/1234",
			responseHandler(nil, responseRrsetCode),
		)
		mux.HandleFunc(
			"/v1/projects/1234/zones/1234/rrsets",
			func(w http.ResponseWriter, r *http.Request) {
				getRrsetsResponseRecordsNonPaged(t, w, "test.com.", "1.2.3.4", "1234")
			},
		)
		mux.HandleFunc(
			"/v1/projects/1234/zones/5678/rrsets",
			func(w http.ResponseWriter, r *http.Request) {
				getRrsetsResponseRecordsNonPaged(t, w, "test2.com.", "5.6.7.8", "5678")
			},
		)
	}
}

// getChangeTypeChanges according to the change type.
func getChangeTypeChanges(changeType ChangeType) *plan.Changes {
	switch changeType {
	case Create:
		return &plan.Changes{
			Create: []*endpoint.Endpoint{
				{DNSName: "test.com", Targets: endpoint.Targets{"test.test.com"}},
			},
			UpdateNew: []*endpoint.Endpoint{},
			Delete:    []*endpoint.Endpoint{},
		}
	case Update:
		return &plan.Changes{
			UpdateNew: []*endpoint.Endpoint{
				{DNSName: "test.com", Targets: endpoint.Targets{"test.com"}, RecordType: "A"},
			},
		}
	case Delete:
		return &plan.Changes{
			Delete: []*endpoint.Endpoint{
				{DNSName: "test.com", Targets: endpoint.Targets{"test.com"}, RecordType: "A"},
			},
		}
	default:
		return nil
	}
}

func getApplyChangesBasicTestCases(
	validZoneResponse []byte,
	validRRSetResponse []byte,
	invalidZoneResponse []byte,
) []struct {
	name                string
	responseZone        []byte
	responseZoneCode    int
	responseRrset       []byte
	responseRrsetCode   int
	expectErr           bool
	expectedRrsetMethod string
} {
	tests := []struct {
		name                string
		responseZone        []byte
		responseZoneCode    int
		responseRrset       []byte
		responseRrsetCode   int
		expectErr           bool
		expectedRrsetMethod string
	}{
		{
			"Valid response",
			validZoneResponse,
			http.StatusOK,
			validRRSetResponse,
			http.StatusAccepted,
			false,
			http.MethodPost,
		},
		{
			"Zone response 403",
			nil,
			http.StatusForbidden,
			validRRSetResponse,
			http.StatusAccepted,
			true,
			"",
		},
		{
			"Zone response 500",
			nil,
			http.StatusInternalServerError,
			validRRSetResponse,
			http.StatusAccepted,
			true,
			"",
		},
		{
			"Zone response Invalid JSON",
			invalidZoneResponse,
			http.StatusOK,
			validRRSetResponse,
			http.StatusAccepted,
			true,
			"",
		},
		{
			"Zone response, Rrset response 403",
			validZoneResponse,
			http.StatusOK,
			nil,
			http.StatusForbidden,
			true,
			http.MethodPost,
		},
		{
			"Zone response, Rrset response 500",
			validZoneResponse,
			http.StatusOK,
			nil,
			http.StatusInternalServerError,
			true,
			http.MethodPost,
		},
	}

	return tests
}

func responseHandler(responseBody []byte, statusCode int) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(statusCode)
		if responseBody != nil {
			w.Write(responseBody)
		}
	}
}

func getValidResponseZoneAllBytes(t *testing.T) []byte {
	t.Helper()

	zones := getValidZoneResponseAll()
	validZoneResponse, err := json.Marshal(zones)
	assert.NoError(t, err)

	return validZoneResponse
}

func getValidZoneResponseAll() stackitdnsclient.ListZonesResponse {
	return stackitdnsclient.ListZonesResponse{
		ItemsPerPage: int32(10),
		Message:      new("success"),
		TotalItems:   int32(2),
		TotalPages:   int32(1),
		Zones: []stackitdnsclient.Zone{
			{Id: "1234", DnsName: "test.com"},
			{Id: "5678", DnsName: "test2.com"},
		},
	}
}

func getValidResponseRRSetAllBytes(t *testing.T) []byte {
	t.Helper()

	rrSetResponse := getValidRecordSetResponse()
	validRRSetResponse, err := json.Marshal(rrSetResponse)
	assert.NoError(t, err)

	return validRRSetResponse
}

func getValidRecordSetResponse() stackitdnsclient.RecordSetResponse {
	return stackitdnsclient.RecordSetResponse{
		Message: new("success"),
		Rrset: stackitdnsclient.RecordSet{
			Name: "test.com",
			Type: "A",
			Ttl:  int32(300),
			Records: []stackitdnsclient.Record{
				{Content: "1.2.3.4"},
			},
		},
	}
}

func getValidResponseRRSetAll() stackitdnsclient.ListRecordSetsResponse {
	return stackitdnsclient.ListRecordSetsResponse{
		ItemsPerPage: int32(20),
		Message:      new("success"),
		RrSets: []stackitdnsclient.RecordSet{
			{
				Name: "test.com",
				Type: "A",
				Ttl:  int32(300),
				Records: []stackitdnsclient.Record{
					{Content: "1.2.3.4"},
				},
			},
		},
		TotalItems: int32(2),
		TotalPages: int32(1),
	}
}
