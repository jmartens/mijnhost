# Live DNS update scenario

This scenario uses the actual provider and the mijn.host API. It creates and
deletes records in the chosen zone; **it is not risk-free**, even though updates
are incremental. Use a separate test zone if possible. Before running against a
production zone, pause other DNS writers and export and verify a restorable
backup using the control panel.

The program also saves the raw API zone response before making changes. That
snapshot is useful for comparison but may not contain provider-specific settings
or everything needed to restore the zone. Do not automatically restore it with
a full-zone PUT.

## 1. Prepare

Run these commands from the repository root in Bash on a trusted machine with
Docker. Set `ZONE` to your own managed zone, without a trailing dot.

```sh
umask 077
WORK=$(mktemp -d)
export ZONE=example.nl
export TEST_LABEL="libdns-check-$(date +%Y%m%d%H%M%S)-$$"
read -r -s -p 'API key: ' API_KEY; echo
export API_KEY
printf 'Backup directory: %s\nTest names: %s.%s and guard-%s.%s\n' \
  "$WORK" "$TEST_LABEL" "$ZONE" "$TEST_LABEL" "$ZONE"
```

Use a scoped API key. Docker administrators can inspect container environment
variables, so don't run this on a Docker host you don't trust.

## 2. Create the live-test program

The program is written into the private temporary directory, not the
repository. It uses the checked-out provider when run from the repository root.

```sh
cat > "$WORK/live.go" <<'EOF'
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/libdns/libdns"
	"github.com/libdns/mijnhost"
)

var ctx = context.Background()

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func record(name, value string) libdns.Record {
	return libdns.RR{Name: name, Type: "A", Data: value, TTL: 300 * time.Second}
}

func snapshot(zone, key string) ([]byte, []map[string]any) {
	u := "https://mijn.host/api/v2/domains/" + url.PathEscape(zone) + "/dns"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	must(err)
	req.Header.Set("API-Key", key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "libdns-mijnhost-live-test/1.0")
	resp, err := http.DefaultClient.Do(req)
	must(err)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		panic(fmt.Sprintf("GET zone: HTTP %d", resp.StatusCode))
	}
	raw, err := io.ReadAll(resp.Body)
	must(err)
	var result struct {
		Status int `json:"status"`
		Data   *struct {
			Records []map[string]any `json:"records"`
		} `json:"data"`
	}
	must(json.Unmarshal(raw, &result))
	if result.Status != 200 || result.Data == nil || result.Data.Records == nil {
		panic("invalid zone response")
	}
	return raw, result.Data.Records
}

func name(r map[string]any) string {
	s, ok := r["name"].(string)
	if !ok || s == "" {
		panic("record has no name")
	}
	return strings.ToLower(strings.TrimSuffix(s, "."))
}

func canonical(records []map[string]any, excluded map[string]bool) []string {
	out := make([]string, 0)
	for _, r := range records {
		if !excluded[name(r)] {
			b, err := json.Marshal(r)
			must(err)
			out = append(out, string(b))
		}
	}
	sort.Strings(out)
	return out
}

func check(p *mijnhost.Provider, zone, label, guard string, want ...string) {
	records, err := p.GetRecords(ctx, zone)
	must(err)
	var got []string
	guardFound := false
	for _, r := range records {
		x := r.RR()
		if x.Type == "A" && strings.EqualFold(x.Name, label) {
			got = append(got, x.Data)
		}
		if x.Type == "A" && strings.EqualFold(x.Name, guard) && x.Data == "192.0.2.9" {
			guardFound = true
		}
	}
	sort.Strings(got)
	sort.Strings(want)
	if !guardFound || !reflect.DeepEqual(got, want) {
		panic(fmt.Sprintf("unexpected records: got %v, want %v; guard=%v", got, want, guardFound))
	}
}

func main() {
	key := os.Getenv("API_KEY")
	zone := strings.TrimSuffix(os.Getenv("ZONE"), ".")
	label := os.Getenv("TEST_LABEL")
	if key == "" || zone == "" || label == "" || strings.Contains(label, ".") {
		panic("set API_KEY, ZONE and a single-label TEST_LABEL")
	}
	guard := "guard-" + label
	excluded := map[string]bool{
		strings.ToLower(label + "." + zone): true,
		strings.ToLower(guard + "." + zone): true,
	}
	fmt.Printf("Test names: %s.%s and %s.%s\n", label, zone, guard, zone)
	raw, before := snapshot(zone, key)
	f, err := os.OpenFile("/backup/zone-before.json", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	must(err)
	_, err = f.Write(raw)
	must(err)
	must(f.Close())
	fmt.Println("Saved /backup/zone-before.json")
	for _, r := range before {
		if excluded[name(r)] {
			panic("test name already exists; choose a different TEST_LABEL")
		}
	}
	baseline := canonical(before, nil)
	p := &mijnhost.Provider{ApiKey: key}

	fmt.Println("POST: create test records and guard")
	_, err = p.AppendRecords(ctx, zone, []libdns.Record{
		record(label, "192.0.2.1"), record(label, "192.0.2.2"), record(guard, "192.0.2.9"),
	})
	must(err)
	check(p, zone, label, guard, "192.0.2.1", "192.0.2.2")

	fmt.Println("PATCH: replace .1 with .3")
	_, err = p.SetRecords(ctx, zone, []libdns.Record{record(label, "192.0.2.2"), record(label, "192.0.2.3")})
	must(err)
	check(p, zone, label, guard, "192.0.2.2", "192.0.2.3")

	fmt.Println("POST: add .4")
	_, err = p.SetRecords(ctx, zone, []libdns.Record{record(label, "192.0.2.2"), record(label, "192.0.2.3"), record(label, "192.0.2.4")})
	must(err)
	check(p, zone, label, guard, "192.0.2.2", "192.0.2.3", "192.0.2.4")

	fmt.Println("DELETE: remove .2")
	_, err = p.SetRecords(ctx, zone, []libdns.Record{record(label, "192.0.2.3"), record(label, "192.0.2.4")})
	must(err)
	check(p, zone, label, guard, "192.0.2.3", "192.0.2.4")

	_, current := snapshot(zone, key)
	if !reflect.DeepEqual(baseline, canonical(current, excluded)) {
		panic("other zone records changed; inspect backup and zone")
	}
	fmt.Println("Cleaning up exact test records")
	_, err = p.DeleteRecords(ctx, zone, []libdns.Record{
		record(label, "192.0.2.3"), record(label, "192.0.2.4"), record(guard, "192.0.2.9"),
	})
	must(err)
	_, final := snapshot(zone, key)
	if !reflect.DeepEqual(baseline, canonical(final, nil)) {
		panic("final zone differs from backup; inspect it manually")
	}
	fmt.Println("PASS: records matched, unrelated records unchanged, cleanup verified")
}
EOF
```

## 3. Run the scenario

```sh
docker run --rm --user "$(id -u):$(id -g)" \
  -v "$PWD:/src:ro" -v "$WORK:/backup" -w /src \
  -e GOCACHE=/tmp/go-build -e GOPATH=/tmp/go \
  -e API_KEY -e ZONE -e TEST_LABEL golang:1.25.6-alpine \
  go run /backup/live.go
unset API_KEY
```

The container runs as your user so the private backup is readable by you. The
program saves the API response to `$WORK/zone-before.json` before any
mutations. It refuses to overwrite a backup or use an already existing test
name. It then:

1. Uses POST to create two A values and an unrelated guard record.
2. Uses PATCH to replace one value while preserving the other.
3. Uses POST to add another value, then DELETE to remove a value.
4. Checks the values after each step and compares other API-visible records
   with the backup.
5. Deletes the exact test records and compares the final API-visible zone with
   the backup.

The documentation-only addresses are not reachable production endpoints. The
scenario uses the API, not public DNS resolution, to check its results.

## 4. Inspect the result

`PASS` means each assertion succeeded and the final API-visible records matched
the initial snapshot. The backup remains at `$WORK/zone-before.json`; keep it
private.

If the program fails or is interrupted, cleanup may be incomplete. Inspect the
two printed test names and delete their test records manually. Compare any
other differences carefully before restoring anything, and verify your
production DNS using your normal checks.
