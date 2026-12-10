package client

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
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

	if false == changes.Has(provider.Delete|provider.Create) {
		return nil, nil
	}

	type setPayload struct {
		Records []*DNSRecord `json:"records"`
	}

	var payload = &setPayload{
		Records: make([]*DNSRecord, 0),
	}

	for record := range changes.Iterate(provider.NoChange | provider.Create) {
		payload.Records = append(payload.Records, MarshallDNSRecords(record, zone))
	}

	var buf = new(bytes.Buffer)

	if err := json.NewEncoder(buf).Encode(payload); err != nil {
		return nil, err
	}

	var object status

	if err := a.fetch(ctx, a.toDnsPath(zone), http.MethodPut, buf, &object); err != nil {
		return nil, err
	}

	if err := object.Error(); err != nil {
		return nil, err
	}

	return nil, nil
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
