package mijnhost

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/libdns/libdns"
)

// TestLiveRRset uses full-zone PUTs. It must only run with explicit consent.
func TestLiveRRset(t *testing.T) {
	if os.Getenv("MIJNHOST_LIVE_TEST") != "1" {
		t.Skip("set MIJNHOST_LIVE_TEST=1 to run the live DNS test")
	}
	if os.Getenv("MIJNHOST_CONFIRM_FULL_ZONE_PUT") != "1" {
		t.Fatal("set MIJNHOST_CONFIRM_FULL_ZONE_PUT=1 to acknowledge full-zone replacement")
	}
	zone := strings.TrimSuffix(os.Getenv("ZONE"), ".")
	label := os.Getenv("TEST_LABEL")
	token := os.Getenv("API_KEY")
	backup := os.Getenv("DNS_BACKUP_PATH")
	if token == "" || zone == "" || backup == "" {
		t.Fatal("set API_KEY, ZONE and DNS_BACKUP_PATH")
	}
	if !regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,48}[a-z0-9])?$`).MatchString(label) {
		t.Fatal("TEST_LABEL must be a lowercase DNS label of 1-50 characters")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	base := (*url.URL)(DefaultApiBaseUri())
	t.Logf("Zone: %s; test names: %s.%s and guard-%s.%s", zone, label, zone, label, zone)
	if err := runLiveRRset(ctx, base, token, zone, label, backup); err != nil {
		t.Fatalf("%v; inspect the printed test names and clean up manually if necessary; do not blindly restore the backup", err)
	}
	t.Logf("PASS: desired values and unrelated records preserved; test records removed. API backup: %s", backup)
}

func liveSnapshot(ctx context.Context, base *url.URL, token, zone string) ([]byte, []map[string]any, error) {
	u := base.ResolveReference(&url.URL{Path: "domains/" + url.PathEscape(zone) + "/dns"})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("API-Key", token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "libdns-mijnhost-live-rrset-test/1.0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("zone backup GET: HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, err
	}
	var response struct {
		Status int `json:"status"`
		Data   *struct {
			Records []map[string]any `json:"records"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, nil, err
	}
	if response.Status != 200 || response.Data == nil || response.Data.Records == nil {
		return nil, nil, fmt.Errorf("zone backup response has no valid records")
	}
	return raw, response.Data.Records, nil
}

func liveCanonical(records []map[string]any, zone string, excluded map[string]bool) ([]string, error) {
	result := make([]string, 0, len(records))
	for _, record := range records {
		name, ok := record["name"].(string)
		if !ok || name == "" {
			return nil, fmt.Errorf("zone record has no name")
		}
		name = strings.ToLower(strings.TrimSuffix(name, "."))
		if excluded[name] || excluded[name+"."+strings.ToLower(zone)] {
			continue
		}
		raw, err := json.Marshal(record)
		if err != nil {
			return nil, err
		}
		result = append(result, string(raw))
	}
	sort.Strings(result)
	return result, nil
}

func runLiveRRset(ctx context.Context, base *url.URL, token, zone, label, backup string) error {
	guard := "guard-" + label
	excluded := map[string]bool{
		strings.ToLower(label + "." + zone): true,
		strings.ToLower(guard + "." + zone): true,
	}
	raw, initial, err := liveSnapshot(ctx, base, token, zone)
	if err != nil {
		return fmt.Errorf("read backup: %w", err)
	}
	f, err := os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("create backup: %w", err)
	}
	_, writeErr := f.Write(raw)
	closeErr := f.Close()
	if writeErr != nil {
		return fmt.Errorf("write backup: %w", writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close backup: %w", closeErr)
	}
	baseline, err := liveCanonical(initial, zone, nil)
	if err != nil {
		return err
	}
	withoutTests, err := liveCanonical(initial, zone, excluded)
	if err != nil {
		return err
	}
	if len(withoutTests) != len(baseline) {
		return fmt.Errorf("test name already exists; choose a different TEST_LABEL")
	}
	p := &Provider{ApiKey: token, BaseUri: (*ApiBaseUri)(base)}
	rr := func(name, value string) libdns.Record {
		return libdns.RR{Name: name, Type: "A", Data: value, TTL: 300 * time.Second}
	}
	check := func(want []string) error {
		_, current, err := liveSnapshot(ctx, base, token, zone)
		if err != nil {
			return err
		}
		other, err := liveCanonical(current, zone, excluded)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(baseline, other) {
			return fmt.Errorf("other zone records changed; stop and inspect the backup")
		}
		records, err := p.GetRecords(ctx, zone)
		if err != nil {
			return err
		}
		var values []string
		guardFound := false
		for _, record := range records {
			r := record.RR()
			if strings.EqualFold(r.Name, label) && r.Type == "A" {
				values = append(values, r.Data)
			}
			if strings.EqualFold(r.Name, guard) && r.Type == "A" && r.Data == "192.0.2.9" {
				guardFound = true
			}
		}
		sort.Strings(values)
		sort.Strings(want)
		if !guardFound || !reflect.DeepEqual(values, want) {
			return fmt.Errorf("unexpected test records: got %v, want %v; guard present: %t", values, want, guardFound)
		}
		return nil
	}

	_, err = p.AppendRecords(ctx, zone, []libdns.Record{
		rr(label, "192.0.2.1"), rr(label, "192.0.2.2"), rr(label, "192.0.2.3"), rr(guard, "192.0.2.9"),
	})
	if err != nil {
		return fmt.Errorf("create test records: %w", err)
	}
	if err := check([]string{"192.0.2.1", "192.0.2.2", "192.0.2.3"}); err != nil {
		return err
	}
	_, err = p.SetRecords(ctx, zone, []libdns.Record{
		rr(label, "192.0.2.1"), rr(label, "192.0.2.2"), rr(label, "192.0.2.4"),
	})
	if err != nil {
		return fmt.Errorf("set desired RRset: %w", err)
	}
	if err := check([]string{"192.0.2.1", "192.0.2.2", "192.0.2.4"}); err != nil {
		return err
	}
	_, err = p.DeleteRecords(ctx, zone, []libdns.Record{
		rr(label, "192.0.2.1"), rr(label, "192.0.2.2"), rr(label, "192.0.2.4"), rr(guard, "192.0.2.9"),
	})
	if err != nil {
		return fmt.Errorf("remove test records: %w", err)
	}
	_, final, err := liveSnapshot(ctx, base, token, zone)
	if err != nil {
		return err
	}
	after, err := liveCanonical(final, zone, nil)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(baseline, after) {
		return fmt.Errorf("final zone differs from backup")
	}
	return nil
}

func TestLiveRRsetScenarioWithMock(t *testing.T) {
	initial := []mockDNSRecord{{"A", "other.example.nl.", "192.0.2.9", 300}}
	p, m := mockProvider(t, append([]mockDNSRecord(nil), initial...))
	backup := filepath.Join(t.TempDir(), "backup.json")
	err := runLiveRRset(context.Background(), (*url.URL)(p.BaseUri), "test", "example.nl", "rrset-test", backup)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.records, initial) {
		t.Fatalf("remaining records = %#v; want %#v", m.records, initial)
	}
	raw, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		Data struct {
			Records []mockDNSRecord `json:"records"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(response.Data.Records, initial) {
		t.Fatalf("backup records = %#v; want %#v", response.Data.Records, initial)
	}
	var puts int
	for _, method := range m.requests {
		if method == http.MethodPut {
			puts++
		}
	}
	if puts != 3 {
		t.Fatalf("got %d PUTs; want 3", puts)
	}
}

func TestLiveRRsetRefusesExistingTestName(t *testing.T) {
	initial := []mockDNSRecord{{"A", "rrset-test.example.nl.", "192.0.2.1", 300}}
	p, m := mockProvider(t, initial)
	backup := filepath.Join(t.TempDir(), "backup.json")
	err := runLiveRRset(context.Background(), (*url.URL)(p.BaseUri), "test", "example.nl", "rrset-test", backup)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected collision error, got %v", err)
	}
	if !reflect.DeepEqual(m.requests, []string{http.MethodGet}) {
		t.Fatalf("unexpected requests: %v", m.requests)
	}
}

func TestLiveRRsetRefusesExistingBackup(t *testing.T) {
	p, m := mockProvider(t, []mockDNSRecord{})
	backup := filepath.Join(t.TempDir(), "backup.json")
	if err := os.WriteFile(backup, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	err := runLiveRRset(context.Background(), (*url.URL)(p.BaseUri), "test", "example.nl", "rrset-test", backup)
	if err == nil {
		t.Fatal("expected an error for an existing backup")
	}
	raw, err := os.ReadFile(backup)
	if err != nil || string(raw) != "keep" {
		t.Fatalf("backup changed: %q, err=%v", raw, err)
	}
	if !reflect.DeepEqual(m.requests, []string{http.MethodGet}) {
		t.Fatalf("unexpected requests: %v", m.requests)
	}
}
