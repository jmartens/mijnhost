# Mijn Host for `libdns`

This package implements the libdns interfaces for the [Mijn Host API](https://mijn.host/api/doc/)

## Authenticating

To authenticate, you need to create an api key [here](https://mijn.host/cp/account/api/).

## Example

Here's a minimal example of how to get all your DNS records using this `libdns` provider

```go
package main

import (
	"context"
	"fmt"
	"os"
	"text/tabwriter"
	
	"github.com/pbergman/libdns-provider"
	"github.com/libdns/mijnhost"
)

func main() { 
	var p = &mijnhost.Provider{
		ApiKey: "***************************",
    }

	zones, err := p.ListZones(context.Background())

	if err != nil {
		panic(err)
	}

	var writer = tabwriter.NewWriter(os.Stdout, 0, 0, 1, ' ', tabwriter.Debug)

	for _, zone := range zones {
		records, err := p.GetRecords(context.Background(), zone.Name)

		if err != nil {
			panic(err)
		}

		for _, record := range provider.RecordIterator(&records) {
			_, _ = fmt.Fprintf(writer, "%s\t%v\t%s\t%s\n", record.Name, record.TTL.Seconds(), record.Type, record.Data)
		}

	}

	_ = writer.Flush()
}
```

## Debugging

This library provides the ability to debug the request/response communication with the API server.

To enable debugging, simply set the `debugging` property to `true`:
```go
	var provider = &mijnhost.Provider{
		ApiKey: "***************************",
		DebugLevel: provider.OutputDebug,
    }

	zones, err := provider.ListZones(context.Background())

	if err != nil {
		panic(err)
	}

	records, err := provider.GetRecords(context.Background(), "example.nl")
```

```shell
........................
[c] GET /api/v2/domains/example.nl/dns HTTP/1.1
[c] Host: mijn.host
[c] Accept: application/json
[c] Api-Key: ***************************
[c] Content-Type: application/json
[c] User-Agent: libdns-client/1.0
[c] 
[s] HTTP/2.0 200 OK
[s] Connection: close
[s] Content-Security-Policy: frame-ancestors 'self';
[s] Content-Type: application/json
[s] Date: Wed, 24 Sep 2025 08:46:46 GMT
[s] Feature-Policy: autoplay 'none'; camera 'none'; encrypted-media 'self'; fullscreen 'self'; geolocation 'none'; microphone 'none'; midi 'none'; payment 'none'; vr 'none'
[s] Permissions-Policy: accelerometer=(), ambient-light-sensor=(), autoplay=(self), battery=(), camera=(), cross-origin-isolated=(self), display-capture=(self), document-domain=(self), encrypted-media=(self), execution-while-not-rendered=(self), execution-while-out-of-viewport=(self), fullscreen=(self), geolocation=(self), gyroscope=(), keyboard-map=(self), magnetometer=(), microphone=(), midi=(), navigation-override=(), payment=(self), picture-in-picture=(self), publickey-credentials-get=(self), screen-wake-lock=(), sync-xhr=(self), usb=(), web-share=(self), xr-spatial-tracking=(self), clipboard-read=(), clipboard-write=(self), gamepad=(), speaker-selection=(), conversion-measurement=(), focus-without-user-activation=(), hid=(), idle-detection=(), interest-cohort=(), serial=(), sync-script=(), trust-token-redemption=(), unload=(), window-placement=(), vertical-scroll=()
[s] Referrer-Policy: strict-origin-when-cross-origin
[s] Server: Apache/2
[s] Strict-Transport-Security: max-age=31536000
[s] Vary: User-Agent
[s] X-Content-Type-Options: nosniff
[s] X-Frame-Options: SAMEORIGIN
[s] X-Xss-Protection: 1; mode=block
[s] 
[s] {"status":200,"status_description":"Request successful","data":{"domain":"example.nl","records":.....
```

This will by default write to stdout but can set to any `io.Writer` by also setting the `DebugOut` property. 

```go
    var provider = &mijnhost.Provider{
        ApiKey: "***************************",
        DebugLevel: provider.OutputDebug,
        DebugOut: log.Writer(),
    }
```



## Testing

### Live RRset regression test

The opt-in test creates, updates and removes A records in the chosen zone. This
branch uses **full-zone PUT** for every mutation, so running it can overwrite
unmanaged records or concurrent changes. Prefer a separate test zone. Before
using a production zone, pause other DNS writers and export and verify a
restorable backup in the control panel.

From the repository root in Bash, using Docker:

```bash
git branch --show-current  # should be fix/rrset-preserve-values
umask 077
WORK=$(mktemp -d)
export ZONE=example.nl  # replace with your zone, without a trailing dot
export TEST_LABEL="libdns-check-$(date +%Y%m%d%H%M%S)-$$"
read -r -s -p 'API token: ' API_KEY; echo
export API_KEY
printf 'Backup directory: %s\nTest names: %s.%s and guard-%s.%s\n' \
  "$WORK" "$TEST_LABEL" "$ZONE" "$TEST_LABEL" "$ZONE"

docker run --rm --user "$(id -u):$(id -g)" \
  -v "$PWD:/src:ro" -v "$WORK:/backup" -w /src \
  -e GOCACHE=/tmp/go-build -e GOPATH=/tmp/go \
  -e API_KEY -e ZONE -e TEST_LABEL \
  -e MIJNHOST_LIVE_TEST=1 -e MIJNHOST_CONFIRM_FULL_ZONE_PUT=1 \
  -e DNS_BACKUP_PATH=/backup/zone-before.json \
  golang:1.25.6-alpine go test -v -count=1 -run '^TestLiveRRset$' .
unset API_KEY
```

The test saves the raw API zone response in `$WORK/zone-before.json`, refuses
existing test names, and verifies that setting multiple desired values removes a
stale value while preserving the other values and unrelated API-visible
records. It deletes its exact test records on success, then checks the final
API-visible zone against the snapshot.

The API snapshot may omit provider-specific settings and is not a substitute
for a restorable control-panel backup. The test stops without automatic cleanup
on failure; inspect the printed test names and clean them up manually. Do not
blindly restore a snapshot with PUT. Docker administrators can inspect the token
passed to the container; use a trusted host and keep the backup private.

### Provider integration tests

This library comes with a test suite that verifies the interface by creating a few test records, validating them, and then removing those records. To run the tests, you can use:

```shell
API_KEY=<MIJN_HOST_KEY> go test
```

Or run more verbose test to dump all api requests and responses: 

```shell
API_KEY=<MIJN_HOST_KEY> DEBUG=1 go test -v 
```

