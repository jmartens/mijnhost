package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/libdns/libdns"
	"github.com/pbergman/libdns-provider"
)

type DNSRecord struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Value string `json:"value"`
	TTL   int    `json:"ttl"`
}

func MarshallRRRecord(data *DNSRecord, zone string) *libdns.RR {
	return &libdns.RR{
		Name: libdns.RelativeName(data.Name, zone),
		Type: data.Type,
		TTL:  time.Duration(data.TTL) * time.Second,
		Data: data.Value,
	}
}

func MarshallDNSRecords(data *libdns.RR, zone string) *DNSRecord {
	var record = &DNSRecord{
		Type:  data.Type,
		Name:  libdns.AbsoluteName(data.Name, zone),
		Value: data.Data,
	}

	if record.Name[len(record.Name)-1] != '.' {
		record.Name += "."
	}

	if x := data.TTL.Seconds(); x > 0 && x <= 86400 {
		record.TTL = int(x)
	} else {
		record.TTL = 3600
	}

	return record
}

func (a *ApiClient) SetDNSList(ctx context.Context, zone string, changes provider.ChangeList) ([]libdns.Record, error) {
	for record := range changes.Iterate(provider.Delete) {
		if err := a.DeleteDNSRecord(ctx, zone, record); err != nil {
			return nil, err
		}
	}
	type rrset struct{ name, typ string }
	key := func(record *libdns.RR) rrset {
		return rrset{strings.ToLower(strings.TrimSuffix(libdns.AbsoluteName(record.Name, zone), ".")), strings.ToUpper(record.Type)}
	}
	existing := make(map[rrset]bool)
	for record := range changes.Iterate(provider.NoChange) {
		existing[key(record)] = true
	}
	for record := range changes.Iterate(provider.Create) {
		k := key(record)
		if err := a.CreateDNSRecord(ctx, zone, record, existing[k]); err != nil {
			return nil, err
		}
		existing[k] = true
	}
	return nil, nil
}

func (a *ApiClient) DeleteDNSRecord(ctx context.Context, zone string, record *libdns.RR) error {
	return a.writeDNSRecord(ctx, zone, http.MethodDelete, record, true, nil)
}

func (a *ApiClient) CreateDNSRecord(ctx context.Context, zone string, record *libdns.RR, keepTTL bool) error {
	return a.writeDNSRecord(ctx, zone, http.MethodPost, record, keepTTL, nil)
}

func (a *ApiClient) PatchDNSRecord(ctx context.Context, zone string, record *libdns.RR, oldValue string) error {
	return a.writeDNSRecord(ctx, zone, http.MethodPatch, record, false, &oldValue)
}

func (a *ApiClient) writeDNSRecord(ctx context.Context, zone, method string, record *libdns.RR, omitTTL bool, oldValue *string) error {
	if zone == "" {
		return fmt.Errorf("%s DNS record: zone is empty", method)
	}
	dnsRecord := MarshallDNSRecords(record, zone)
	value := struct {
		Type     string  `json:"type"`
		Name     string  `json:"name"`
		Value    string  `json:"value"`
		TTL      *int    `json:"ttl,omitempty"`
		OldValue *string `json:"old_value,omitempty"`
	}{
		Type: dnsRecord.Type, Name: dnsRecord.Name, Value: dnsRecord.Value, OldValue: oldValue,
	}
	if !omitTTL {
		value.TTL = &dnsRecord.TTL
	}
	payload := struct {
		Record any `json:"record"`
	}{value}
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(payload); err != nil {
		return err
	}
	var object status
	if err := a.fetch(ctx, a.toDnsPath(zone), method, &buf, &object); err != nil {
		return fmt.Errorf("%s DNS record %s %s: %w", method, dnsRecord.Type, dnsRecord.Name, err)
	}
	return nil
}
func (a *ApiClient) GetDNSList(ctx context.Context, zone string) ([]libdns.Record, error) {

	type recordData struct {
		Domain  string `json:"domain"`
		Records []*DNSRecord
	}

	var object struct {
		status
		Data *recordData `json:"data"`
	}

	if err := a.fetch(ctx, a.toDnsPath(zone), http.MethodGet, nil, &object); err != nil {
		return nil, err
	}
	if object.Data == nil {
		return nil, fmt.Errorf("DNS list response missing data")
	}

	var items = make([]libdns.Record, len(object.Data.Records))

	for i, record := range object.Data.Records {
		items[i] = MarshallRRRecord(record, zone)
	}

	return items, nil
}

var (
	_ provider.Client          = (*ApiClient)(nil)
	_ provider.ZoneAwareClient = (*ApiClient)(nil)
)
