package mijnhost

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/libdns/libdns"
	"github.com/libdns/mijnhost/client"
	"github.com/pbergman/http-client-utils"
	"github.com/pbergman/libdns-provider"
)

type Client interface {
	provider.Client
	provider.ZoneAwareClient
}

type incrementalClient interface {
	Client
	DeleteDNSRecord(context.Context, string, *libdns.RR) error
	CreateDNSRecord(context.Context, string, *libdns.RR, bool) error
	PatchDNSRecord(context.Context, string, *libdns.RR, string) error
}

type Provider struct {
	// ApiKey used for authenticating the mijn.host api see:
	// https://mijn.host/api/doc/doc-343216#obtaining-your-api-key
	ApiKey string `json:"api_key"`
	// BaseUri used for the api calls and will default to https://mijn.host/api/v2/
	BaseUri *ApiBaseUri `json:"base_uri"`

	// DebugLevel sets the verbosity for logging API requests and responses.
	DebugLevel clientutils.OutputLevel `json:"debug_level"`
	// DebugOut defines the output destination for debug logs.
	// Defaults to standard output (STDOUT).
	DebugOut io.Writer `json:"-"`

	// UserAgent identifies this client so it is easily distinguishable
	// among connected agents in the API panel.
	UserAgent string `json:"user_agent"`

	client incrementalClient
	mutex  sync.RWMutex
	once   sync.Once
}

func (p *Provider) init() {

	if nil == p.BaseUri {
		p.BaseUri = DefaultApiBaseUri()
	}

	if nil == p.DebugOut {
		p.DebugOut = os.Stdout
	}

	if "" == p.UserAgent {
		p.UserAgent = clientutils.DefaultUserAgent[Provider]()
	}
}

func (p *Provider) getClient() incrementalClient {

	p.once.Do(func() {
		p.init()
		p.client = client.NewApiClient(p)
	})

	return p.client
}

func (p *Provider) GetRecords(ctx context.Context, zone string) ([]libdns.Record, error) {
	return provider.GetRecords(ctx, &p.mutex, p.getClient(), zone)
}

func (p *Provider) AppendRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	return provider.AppendRecords(ctx, &p.mutex, p.getClient(), zone, recs)
}

func (p *Provider) SetRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	if zone == "" {
		return nil, fmt.Errorf("zone is empty")
	}
	c := p.getClient()
	p.mutex.Lock()
	defer p.mutex.Unlock()

	type rrset struct{ name, typ string }
	type recordKey struct {
		rrset
		value string
		ttl   time.Duration
	}
	nottl, _ := ctx.Value("nottl").(bool)
	key := func(rr libdns.RR) recordKey {
		k := recordKey{
			rrset: rrset{strings.ToLower(strings.TrimSuffix(libdns.AbsoluteName(rr.Name, zone), ".")), strings.ToUpper(rr.Type)},
			value: rr.Data,
		}
		if !nottl {
			k.ttl = rr.TTL
		}
		return k
	}
	desired := make(map[recordKey]libdns.RR, len(recs))
	sets := make(map[rrset]time.Duration, len(recs))
	var order []recordKey
	for _, record := range recs {
		rr := record.RR()
		wire := client.MarshallDNSRecords(&rr, zone)
		k := key(rr)
		if !nottl {
			k.ttl = time.Duration(wire.TTL) * time.Second
		}
		if ttl, ok := sets[k.rrset]; ok && ttl != k.ttl {
			return nil, fmt.Errorf("inconsistent TTLs in %s %s RRset", k.name, k.typ)
		}
		sets[k.rrset] = k.ttl
		if _, ok := desired[k]; !ok {
			order = append(order, k)
		}
		desired[k] = rr
	}
	if len(desired) == 0 {
		return []libdns.Record{}, nil
	}

	existing, err := provider.GetRecords(ctx, nil, c, zone)
	if err != nil {
		return nil, err
	}
	present := make(map[recordKey]bool, len(existing))
	var stale []libdns.RR
	for _, record := range existing {
		rr := record.RR()
		k := key(rr)
		if _, ok := sets[k.rrset]; !ok {
			continue
		}
		if _, ok := desired[k]; !ok {
			stale = append(stale, rr)
		} else {
			present[k] = true
		}
	}
	var missing []recordKey
	for _, k := range order {
		if !present[k] {
			missing = append(missing, k)
		}
	}

	pairs := make([]int, len(missing))
	for i := range pairs {
		pairs[i] = -1
	}
	used := make([]bool, len(stale))
	for _, sameValue := range []bool{true, false} {
		for i, k := range missing {
			if pairs[i] >= 0 {
				continue
			}
			for j, old := range stale {
				oldKey := key(old)
				if used[j] || oldKey.rrset != k.rrset || (sameValue && oldKey.value != k.value) {
					continue
				}
				pairs[i] = j
				used[j] = true
				break
			}
		}
	}
	for i, k := range missing {
		if pairs[i] >= 0 {
			rr := desired[k]
			if err := c.PatchDNSRecord(ctx, zone, &rr, stale[pairs[i]].Data); err != nil {
				return nil, err
			}
		}
	}
	for i, rr := range stale {
		if !used[i] {
			if err := c.DeleteDNSRecord(ctx, zone, &rr); err != nil {
				return nil, err
			}
		}
	}
	for i, k := range missing {
		if pairs[i] < 0 {
			rr := desired[k]
			if err := c.CreateDNSRecord(ctx, zone, &rr, false); err != nil {
				return nil, err
			}
		}
	}

	current, err := provider.GetRecords(ctx, nil, c, zone)
	if err != nil {
		return nil, err
	}
	result := make([]libdns.Record, 0, len(desired))
	found := make(map[recordKey]bool, len(desired))
	for _, record := range current {
		k := key(record.RR())
		if _, ok := desired[k]; ok {
			found[k] = true
			result = append(result, record)
		} else if _, ok := sets[k.rrset]; ok {
			return nil, fmt.Errorf("unexpected record remains in %s %s RRset", k.name, k.typ)
		}
	}
	if len(found) != len(desired) {
		return nil, fmt.Errorf("not all requested DNS records were set")
	}
	return result, nil
}

func (p *Provider) DeleteRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	return provider.DeleteRecords(ctx, &p.mutex, p.getClient(), zone, recs)
}

func (p *Provider) ListZones(ctx context.Context) ([]libdns.Zone, error) {
	return provider.ListZones(ctx, &p.mutex, p.getClient())
}

// Interface guards
var (
	_ client.ApiClientConfig = (*Provider)(nil)
	_ libdns.RecordGetter    = (*Provider)(nil)
	_ libdns.RecordAppender  = (*Provider)(nil)
	_ libdns.RecordSetter    = (*Provider)(nil)
	_ libdns.RecordDeleter   = (*Provider)(nil)
	_ libdns.ZoneLister      = (*Provider)(nil)
)
