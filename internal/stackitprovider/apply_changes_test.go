package stackitprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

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

	endpoints := make([]*endpoint.Endpoint, 0, 20)
	for i := 0; i < 10; i++ {
		endpoints = append(endpoints, &endpoint.Endpoint{
			DNSName:    fmt.Sprintf("sub%d.test.com", i),
			Targets:    endpoint.Targets{"1.2.3.4"},
			RecordType: "A",
		})
	}
	for i := 0; i < 10; i++ {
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

	// Zone 1234 should have aborted after the first 422 error (with 1 worker in getDefaultTestProvider)
	assert.Equal(t, 1, int(zone1234Requests.Load()), "expected zone 1234 to abort after first quota error")
	// Zone 5678 should have processed all 10 records despite Zone 1234 failing
	assert.Equal(t, 10, int(zone5678Requests.Load()), "expected healthy zone 5678 to process all records")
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
