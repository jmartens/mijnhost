package mijnhost

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/libdns/libdns"
)

type testRecord struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Value string `json:"value"`
	TTL   int    `json:"ttl"`
}

type dnsServer struct {
	mu       sync.Mutex
	records  []testRecord
	methods  []string
	failure  string
	onGet    func(*dnsServer)
	protocol error
}

func (s *dnsServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	s.methods = append(s.methods, r.Method)
	fail := func(err error) {
		s.protocol = err
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": 400, "status_description": err.Error()})
	}
	if r.URL.Path != "/api/v2/domains/example.nl/dns" {
		fail(fmt.Errorf("unexpected path %s", r.URL.Path))
		return
	}
	if r.Method == s.failure {
		fail(fmt.Errorf("injected %s failure", r.Method))
		return
	}
	if r.Method == http.MethodGet {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": map[string]any{"records": s.records}})
		if s.onGet != nil {
			s.onGet(s)
			s.onGet = nil
		}
		return
	}
	var body struct {
		Record map[string]json.RawMessage `json:"record"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		fail(err)
		return
	}
	data, err := json.Marshal(body.Record)
	if err != nil {
		fail(err)
		return
	}
	var record testRecord
	if err := json.Unmarshal(data, &record); err != nil {
		fail(err)
		return
	}
	if !strings.HasSuffix(record.Name, ".") || record.Type == "" || record.Value == "" {
		fail(fmt.Errorf("invalid record %#v", record))
		return
	}
	switch r.Method {
	case http.MethodDelete:
		if _, ok := body.Record["ttl"]; ok {
			fail(fmt.Errorf("DELETE contains ttl"))
			return
		}
		found := false
		for i, old := range s.records {
			if old.Type == record.Type && old.Name == record.Name && old.Value == record.Value {
				s.records = append(s.records[:i], s.records[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 404, "status_description": "Record not found"})
			return
		}
	case http.MethodPost:
		for _, old := range s.records {
			if old.Type == record.Type && old.Name == record.Name {
				if old.Value == record.Value {
					_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "status_description": "DNS record already exists"})
					return
				}
				if _, ok := body.Record["ttl"]; !ok {
					record.TTL = old.TTL
				}
			}
		}
		if record.TTL == 0 {
			record.TTL = 3600
		}
		s.records = append(s.records, record)
	case http.MethodPatch:
		var oldValue string
		if value, ok := body.Record["old_value"]; !ok || json.Unmarshal(value, &oldValue) != nil {
			fail(fmt.Errorf("PATCH missing old_value"))
			return
		}
		index := -1
		for i, old := range s.records {
			if old.Type == record.Type && old.Name == record.Name && old.Value == oldValue {
				index = i
				break
			}
		}
		if index < 0 {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 404, "status_description": "Record not found"})
			return
		}
		if record.TTL == 0 {
			record.TTL = s.records[index].TTL
		}
		for i := range s.records {
			if s.records[i].Type == record.Type && s.records[i].Name == record.Name {
				s.records[i].TTL = record.TTL
			}
		}
		s.records[index] = record
	default:
		fail(fmt.Errorf("unexpected method %s", r.Method))
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"status": 200})
}

func testProvider(t *testing.T, records []testRecord) (*Provider, *dnsServer) {
	t.Helper()
	s := &dnsServer{records: records}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	u, err := url.Parse(server.URL + "/api/v2/")
	if err != nil {
		t.Fatal(err)
	}
	base := ApiBaseUri(*u)
	return &Provider{ApiKey: "test", BaseUri: &base}, s
}

func testA(name, value string, ttl time.Duration) libdns.Record {
	return libdns.RR{Name: name, Type: "A", Data: value, TTL: ttl}
}

func TestIncrementalSetRecords(t *testing.T) {
	p, s := testProvider(t, []testRecord{
		{"A", "sub.example.nl.", "192.0.2.1", 300},
		{"A", "sub.example.nl.", "192.0.2.2", 300},
		{"A", "sub.example.nl.", "192.0.2.3", 300},
		{"A", "other.example.nl.", "192.0.2.9", 300},
		{"TXT", "sub.example.nl.", `"keep"`, 300},
	})
	s.onGet = func(s *dnsServer) {
		s.records = append(s.records, testRecord{"A", "external.example.nl.", "192.0.2.10", 300})
	}
	input := []libdns.Record{
		testA("sub", "192.0.2.1", 300*time.Second),
		testA("sub", "192.0.2.2", 300*time.Second),
		testA("sub", "192.0.2.4", 300*time.Second),
	}
	got, err := p.SetRecords(context.Background(), "example.nl.", input)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d set records, want 3", len(got))
	}
	want := []testRecord{
		{"A", "sub.example.nl.", "192.0.2.1", 300},
		{"A", "sub.example.nl.", "192.0.2.2", 300},
		{"A", "sub.example.nl.", "192.0.2.4", 300},
		{"A", "other.example.nl.", "192.0.2.9", 300},
		{"TXT", "sub.example.nl.", `"keep"`, 300},
		{"A", "external.example.nl.", "192.0.2.10", 300},
	}
	if !reflect.DeepEqual(s.records, want) {
		t.Fatalf("records = %#v; want %#v", s.records, want)
	}
	if !reflect.DeepEqual(s.methods, []string{"GET", "PATCH", "GET"}) {
		t.Fatalf("methods = %v", s.methods)
	}
	s.methods = nil
	got, err = p.SetRecords(context.Background(), "example.nl", input)
	if err != nil || len(got) != 3 {
		t.Fatalf("idempotent set: got %v, error %v", got, err)
	}
	if !reflect.DeepEqual(s.methods, []string{"GET", "GET"}) {
		t.Fatalf("idempotent methods = %v", s.methods)
	}
}

func TestIncrementalAppendDelete(t *testing.T) {
	p, s := testProvider(t, []testRecord{{"A", "example.nl.", "192.0.2.1", 300}})
	input := []libdns.Record{testA("@", "192.0.2.2", 300*time.Second)}
	if _, err := p.AppendRecords(context.Background(), "example.nl.", input); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DeleteRecords(context.Background(), "example.nl.", input); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.methods, []string{"GET", "POST", "GET", "GET", "DELETE", "GET"}) {
		t.Fatalf("methods = %v", s.methods)
	}
	if !reflect.DeepEqual(s.records, []testRecord{{"A", "example.nl.", "192.0.2.1", 300}}) {
		t.Fatalf("remaining records = %#v", s.records)
	}
}

func TestIncrementalAppendPreservesExistingTTLAndDuplicate(t *testing.T) {
	p, s := testProvider(t, []testRecord{{"A", "sub.example.nl.", "192.0.2.1", 600}})
	ctx := context.Background()
	created, err := p.AppendRecords(ctx, "example.nl.", []libdns.Record{
		testA("sub", "192.0.2.2", 300*time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 1 || created[0].RR().TTL != 600*time.Second || s.records[0].TTL != 600 {
		t.Fatalf("unexpected append result: created=%v records=%v", created, s.records)
	}
	created, err = p.AppendRecords(ctx, "example.nl.", []libdns.Record{
		testA("sub", "192.0.2.1", 300*time.Second),
	})
	if err != nil || len(created) != 0 || len(s.records) != 2 {
		t.Fatalf("duplicate append: created=%v records=%v err=%v", created, s.records, err)
	}
}

func TestIncrementalSetAddsMultipleValues(t *testing.T) {
	tests := []struct {
		name    string
		initial []testRecord
	}{
		{"new RRset", []testRecord{}},
		{"existing RRset", []testRecord{{"A", "sub.example.nl.", "192.0.2.1", 300}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, s := testProvider(t, tt.initial)
			input := []libdns.Record{
				testA("sub", "192.0.2.1", 300*time.Second),
				testA("sub", "192.0.2.2", 300*time.Second),
				testA("sub", "192.0.2.3", 300*time.Second),
			}
			got, err := p.SetRecords(context.Background(), "example.nl.", input)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 3 || len(s.records) != 3 {
				t.Fatalf("got %d results and %d records, want 3 of each", len(got), len(s.records))
			}
			for _, method := range s.methods {
				if method != http.MethodGet && method != http.MethodPost {
					t.Fatalf("unexpected method %s: %v", method, s.methods)
				}
			}
		})
	}
}

func TestIncrementalSetReplacesDeletesAndAdds(t *testing.T) {
	p, s := testProvider(t, []testRecord{
		{"A", "sub.example.nl.", "192.0.2.1", 300},
		{"A", "sub.example.nl.", "192.0.2.2", 300},
		{"A", "sub.example.nl.", "192.0.2.3", 300},
		{"TXT", "sub.example.nl.", `"keep"`, 300},
	})
	input := []libdns.Record{
		testA("sub", "192.0.2.2", 300*time.Second),
		testA("sub", "192.0.2.4", 300*time.Second),
		testA("new", "192.0.2.5", 300*time.Second),
	}
	if _, err := p.SetRecords(context.Background(), "example.nl.", input); err != nil {
		t.Fatal(err)
	}
	want := []testRecord{
		{"A", "sub.example.nl.", "192.0.2.4", 300},
		{"A", "sub.example.nl.", "192.0.2.2", 300},
		{"TXT", "sub.example.nl.", `"keep"`, 300},
		{"A", "new.example.nl.", "192.0.2.5", 300},
	}
	if !reflect.DeepEqual(s.records, want) {
		t.Fatalf("records = %#v; want %#v", s.records, want)
	}
	if !reflect.DeepEqual(s.methods, []string{"GET", "PATCH", "DELETE", "POST", "GET"}) {
		t.Fatalf("methods = %v", s.methods)
	}
}

func TestIncrementalSetChangesMultiValueTTL(t *testing.T) {
	p, s := testProvider(t, []testRecord{
		{"A", "sub.example.nl.", "192.0.2.1", 600},
		{"A", "sub.example.nl.", "192.0.2.2", 600},
	})
	input := []libdns.Record{
		testA("sub", "192.0.2.2", 300*time.Second),
		testA("sub", "192.0.2.1", 300*time.Second),
	}
	if _, err := p.SetRecords(context.Background(), "example.nl.", input); err != nil {
		t.Fatal(err)
	}
	want := []testRecord{
		{"A", "sub.example.nl.", "192.0.2.1", 300},
		{"A", "sub.example.nl.", "192.0.2.2", 300},
	}
	if !reflect.DeepEqual(s.records, want) {
		t.Fatalf("records = %#v; want %#v", s.records, want)
	}
}

func TestIncrementalSetTTLAndFailure(t *testing.T) {
	p, s := testProvider(t, []testRecord{{"A", "sub.example.nl.", "192.0.2.1", 600}})
	input := []libdns.Record{testA("sub", "192.0.2.1", 300*time.Second)}
	if _, err := p.SetRecords(context.Background(), "example.nl.", input); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.methods, []string{"GET", "PATCH", "GET"}) || s.records[0].TTL != 300 {
		t.Fatalf("TTL replacement: methods=%v records=%v", s.methods, s.records)
	}
	s.methods = nil
	s.failure = "PATCH"
	if _, err := p.SetRecords(context.Background(), "example.nl.", []libdns.Record{testA("sub", "192.0.2.2", 300*time.Second)}); err == nil {
		t.Fatal("expected PATCH failure")
	}
	if !reflect.DeepEqual(s.methods, []string{"GET", "PATCH"}) {
		t.Fatalf("continued after failure: %v", s.methods)
	}
}

func TestIncrementalConcurrentDeletionReturnsError(t *testing.T) {
	p, s := testProvider(t, []testRecord{
		{"A", "sub.example.nl.", "192.0.2.1", 300},
		{"A", "sub.example.nl.", "192.0.2.2", 300},
	})
	s.onGet = func(s *dnsServer) { s.records = s.records[1:] }
	_, err := p.SetRecords(context.Background(), "example.nl.", []libdns.Record{
		testA("sub", "192.0.2.2", 300*time.Second),
	})
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("expected 404 error, got %v", err)
	}
	if !reflect.DeepEqual(s.methods, []string{"GET", "DELETE"}) {
		t.Fatalf("continued after failed deletion: %v", s.methods)
	}
}

func TestIncrementalConcurrentCalls(t *testing.T) {
	p, s := testProvider(t, []testRecord{})
	const n = 12
	var wg sync.WaitGroup
	errs := make(chan error, n+1)
	for i := 1; i <= n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := p.AppendRecords(context.Background(), "example.nl.", []libdns.Record{testA("challenge", fmt.Sprintf("192.0.2.%d", i), 300*time.Second)})
			errs <- err
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := p.SetRecords(context.Background(), "example.nl.", []libdns.Record{testA("other", "192.0.2.100", 300*time.Second)})
		errs <- err
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(s.records) != n+1 {
		t.Fatalf("got %d records, want %d", len(s.records), n+1)
	}
}

func TestIncrementalRejectsInconsistentTTL(t *testing.T) {
	p, s := testProvider(t, []testRecord{})
	_, err := p.SetRecords(context.Background(), "example.nl.", []libdns.Record{
		testA("sub", "192.0.2.1", 300*time.Second),
		testA("sub", "192.0.2.2", 600*time.Second),
	})
	if err == nil || len(s.methods) != 0 {
		t.Fatalf("expected error before any request: err=%v methods=%v", err, s.methods)
	}
}

func TestIncrementalSetIgnoringTTL(t *testing.T) {
	p, s := testProvider(t, []testRecord{{"A", "sub.example.nl.", "192.0.2.1", 600}})
	ctx := context.WithValue(context.Background(), "nottl", true)
	records, err := p.SetRecords(ctx, "example.nl.", []libdns.Record{testA("sub", "192.0.2.1", 300*time.Second)})
	if err != nil || len(records) != 1 {
		t.Fatalf("got %v, error %v", records, err)
	}
	if !reflect.DeepEqual(s.methods, []string{"GET", "GET"}) || s.records[0].TTL != 600 {
		t.Fatalf("unexpected mutation: methods=%v records=%v", s.methods, s.records)
	}
}
