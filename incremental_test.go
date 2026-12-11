package mijnhost

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/libdns/libdns"
)

type mockDNSRecord struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Value string `json:"value"`
	TTL   int    `json:"ttl"`
}

type mockDNS struct {
	mu       sync.Mutex
	records  []mockDNSRecord
	requests []string
	err      error
	fail     string
}

func (m *mockDNS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path != "/api/v2/domains/example.nl/dns" {
		m.err = fmt.Errorf("unexpected path %s", r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": 400, "status_description": m.err.Error()})
		return
	}
	m.requests = append(m.requests, r.Method)
	if r.Method == http.MethodGet {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 200, "data": map[string]any{"domain": "example.nl", "records": m.records},
		})
		return
	}
	if r.Method == m.fail {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": 400, "status_description": "injected error"})
		return
	}
	if r.Method == http.MethodPut {
		var payload struct {
			Records []mockDNSRecord `json:"records"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			m.err = err
		} else {
			for _, record := range payload.Records {
				if record.Name == "" || record.Name[len(record.Name)-1] != '.' {
					m.err = fmt.Errorf("not a trailing-dot FQDN: %q", record.Name)
					break
				}
			}
		}
		if m.err != nil {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 400, "status_description": m.err.Error()})
			return
		}
		m.records = payload.Records
		_ = json.NewEncoder(w).Encode(map[string]any{"status": 200})
		return
	}
	m.err = fmt.Errorf("unexpected method %s", r.Method)
	_ = json.NewEncoder(w).Encode(map[string]any{"status": 400, "status_description": m.err.Error()})
}

func mockProvider(t *testing.T, records []mockDNSRecord) (*Provider, *mockDNS) {
	t.Helper()
	m := &mockDNS{records: records}
	server := httptest.NewServer(m)
	t.Cleanup(server.Close)
	u, err := url.Parse(server.URL + "/api/v2/")
	if err != nil {
		t.Fatal(err)
	}
	base := ApiBaseUri(*u)
	return &Provider{ApiKey: "test", BaseUri: &base}, m
}

func aRecord(name, value string) libdns.Record {
	return libdns.RR{Name: name, Type: "A", Data: value, TTL: 300 * time.Second}
}

func TestFullZoneIdenticalRRset(t *testing.T) {
	initial := []mockDNSRecord{
		{"A", "sub.example.nl.", "192.0.2.1", 300},
		{"A", "sub.example.nl.", "192.0.2.2", 300},
		{"TXT", "other.example.nl.", `"keep"`, 300},
	}
	p, m := mockProvider(t, append([]mockDNSRecord(nil), initial...))
	_, err := p.SetRecords(context.Background(), "example.nl.", []libdns.Record{
		aRecord("sub", "192.0.2.1"), aRecord("sub", "192.0.2.2"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.records, initial) {
		t.Fatalf("records = %#v; want %#v", m.records, initial)
	}
	for _, method := range m.requests {
		if method != http.MethodGet {
			t.Fatalf("identical RRset should not trigger a write: %v", m.requests)
		}
	}
}

func TestFullZoneSetRecordsIgnoringTTL(t *testing.T) {
	initial := []mockDNSRecord{
		{"A", "sub.example.nl.", "192.0.2.1", 600},
		{"A", "sub.example.nl.", "192.0.2.2", 600},
	}
	p, m := mockProvider(t, append([]mockDNSRecord(nil), initial...))
	ctx := context.WithValue(context.Background(), "nottl", true)
	_, err := p.SetRecords(ctx, "example.nl.", []libdns.Record{
		aRecord("sub", "192.0.2.1"), aRecord("sub", "192.0.2.2"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.records, initial) {
		t.Fatalf("records = %#v; want %#v", m.records, initial)
	}
	for _, method := range m.requests {
		if method != http.MethodGet {
			t.Fatalf("unchanged RRset should not trigger a write: %v", m.requests)
		}
	}
}

func TestFullZoneSetRecords(t *testing.T) {
	p, m := mockProvider(t, []mockDNSRecord{
		{"A", "sub.example.nl.", "192.0.2.1", 300},
		{"A", "sub.example.nl.", "192.0.2.2", 300},
		{"A", "sub.example.nl.", "192.0.2.3", 300},
		{"A", "other.example.nl.", "192.0.2.9", 300},
		{"TXT", "sub.example.nl.", `"unrelated"`, 300},
	})
	recs := []libdns.Record{aRecord("sub", "192.0.2.1"), aRecord("sub", "192.0.2.2"), aRecord("sub", "192.0.2.4")}
	result, err := p.SetRecords(context.Background(), "example.nl.", recs)
	if err != nil {
		t.Fatal(err)
	}
	if len(result) != 1 {
		t.Fatalf("got %d newly set records, want 1", len(result))
	}
	want := []mockDNSRecord{
		{"A", "sub.example.nl.", "192.0.2.1", 300},
		{"A", "sub.example.nl.", "192.0.2.2", 300},
		{"A", "other.example.nl.", "192.0.2.9", 300},
		{"TXT", "sub.example.nl.", `"unrelated"`, 300},
		{"A", "sub.example.nl.", "192.0.2.4", 300},
	}
	if !reflect.DeepEqual(m.records, want) {
		t.Fatalf("records = %#v; want %#v", m.records, want)
	}
	if !reflect.DeepEqual(m.requests, []string{"GET", "PUT", "GET"}) {
		t.Fatalf("unexpected requests: %v", m.requests)
	}

	m.requests = nil
	result, err = p.SetRecords(context.Background(), "example.nl", recs)
	if err != nil || len(result) != 0 {
		t.Fatalf("idempotent set: records=%v err=%v", result, err)
	}
	if !reflect.DeepEqual(m.requests, []string{"GET", "GET"}) {
		t.Fatalf("idempotent set made mutations: %v", m.requests)
	}
}

func TestFullZoneAppendDelete(t *testing.T) {
	p, m := mockProvider(t, []mockDNSRecord{{"A", "example.nl.", "192.0.2.1", 300}})
	records := []libdns.Record{aRecord("@", "192.0.2.2")}
	if _, err := p.AppendRecords(context.Background(), "example.nl.", records); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DeleteRecords(context.Background(), "example.nl.", records); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.records, []mockDNSRecord{{"A", "example.nl.", "192.0.2.1", 300}}) {
		t.Fatalf("unexpected records: %#v", m.records)
	}
	if !reflect.DeepEqual(m.requests, []string{"GET", "PUT", "GET", "GET", "PUT", "GET"}) {
		t.Fatalf("unexpected requests: %v", m.requests)
	}
}

func TestFullZoneSetTTLAndDeleteWildcard(t *testing.T) {
	p, m := mockProvider(t, []mockDNSRecord{
		{"A", "sub.example.nl.", "192.0.2.1", 600},
		{"A", "sub.example.nl.", "192.0.2.2", 300},
		{"A", "other.example.nl.", "192.0.2.3", 300},
	})
	_, err := p.SetRecords(context.Background(), "example.nl.", []libdns.Record{
		aRecord("sub", "192.0.2.1"), aRecord("sub", "192.0.2.2"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.requests, []string{"GET", "PUT", "GET"}) {
		t.Fatalf("unexpected TTL replacement requests: %v", m.requests)
	}
	for _, record := range m.records {
		if record.Name == "sub.example.nl." && record.Value == "192.0.2.1" && record.TTL != 300 {
			t.Fatalf("TTL was not updated: %#v", record)
		}
	}
	m.requests = nil
	deleted, err := p.DeleteRecords(context.Background(), "example.nl.", []libdns.Record{libdns.RR{Name: "sub"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 2 || !reflect.DeepEqual(m.records, []mockDNSRecord{{"A", "other.example.nl.", "192.0.2.3", 300}}) {
		t.Fatalf("deleted=%v remaining=%v", deleted, m.records)
	}
	if !reflect.DeepEqual(m.requests, []string{"GET", "PUT", "GET"}) {
		t.Fatalf("unexpected wildcard deletion requests: %v", m.requests)
	}
}

func TestFullZoneConcurrentCalls(t *testing.T) {
	p, m := mockProvider(t, []mockDNSRecord{})
	const n = 12
	var wg sync.WaitGroup
	errs := make(chan error, n+1)
	for i := 1; i <= n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := p.AppendRecords(context.Background(), "example.nl.", []libdns.Record{aRecord("challenge", fmt.Sprintf("192.0.2.%d", i))})
			errs <- err
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := p.SetRecords(context.Background(), "example.nl.", []libdns.Record{aRecord("other", "192.0.2.100")})
		errs <- err
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(m.records) != n+1 {
		t.Fatalf("got %d records, want %d", len(m.records), n+1)
	}
}

func TestFullZoneMutationError(t *testing.T) {
	p, m := mockProvider(t, []mockDNSRecord{{"A", "sub.example.nl.", "192.0.2.1", 300}})
	m.fail = http.MethodPut
	_, err := p.SetRecords(context.Background(), "example.nl.", []libdns.Record{aRecord("sub", "192.0.2.2")})
	if err == nil {
		t.Fatal("expected PUT error")
	}
	if !reflect.DeepEqual(m.requests, []string{"GET", "PUT"}) {
		t.Fatalf("unexpected requests after error: %v", m.requests)
	}
}
