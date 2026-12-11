package mijnhost

import (
	"context"
	"iter"

	"github.com/libdns/libdns"
	"github.com/pbergman/libdns-provider"
)

type setClient struct {
	Client
	desired []libdns.Record
}

func (c setClient) SetDNSList(ctx context.Context, zone string, changes provider.ChangeList) ([]libdns.Record, error) {
	nottl, _ := ctx.Value("nottl").(bool)
	states := make(map[*libdns.RR]provider.ChangeState)
	for _, state := range []provider.ChangeState{provider.NoChange, provider.Delete, provider.Create} {
		for record := range changes.Iterate(state) {
			if state == provider.Delete && provider.IsInList(record, &c.desired, !nottl) {
				states[record] = provider.NoChange
			} else {
				states[record] = state
			}
		}
	}

	fixed := setChanges{ChangeList: changes}
	for record := range changes.Iterate(provider.NoChange | provider.Delete | provider.Create) {
		fixed.records = append(fixed.records, setChange{record, states[record]})
	}
	return c.Client.SetDNSList(ctx, zone, fixed)
}

type setChange struct {
	record *libdns.RR
	state  provider.ChangeState
}

// Embedding preserves the sealed ChangeList interface while correcting its view.
type setChanges struct {
	provider.ChangeList
	records []setChange
}

func (c setChanges) Iterate(states provider.ChangeState) iter.Seq[*libdns.RR] {
	return func(yield func(*libdns.RR) bool) {
		for _, change := range c.records {
			if change.state&states != 0 && !yield(change.record) {
				return
			}
		}
	}
}

func (c setChanges) Has(states provider.ChangeState) bool {
	for range c.Iterate(states) {
		return true
	}
	return false
}

func (c setChanges) list(states provider.ChangeState) []*libdns.RR {
	var records []*libdns.RR
	for record := range c.Iterate(states) {
		records = append(records, record)
	}
	return records
}

func (c setChanges) Creates() []*libdns.RR { return c.list(provider.Create) }
func (c setChanges) Deletes() []*libdns.RR { return c.list(provider.Delete) }
func (c setChanges) GetList() []*libdns.RR { return c.list(provider.NoChange | provider.Create) }
