package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/pbergman/http-client-utils"
)

func NewApiClient(x ApiClientConfig) *ApiClient {

	var transporter = http.DefaultTransport

	if v, ok := x.(clientutils.DebugConfig); ok {
		transporter = clientutils.NewDebugTransport(transporter, v)
	}

	return &ApiClient{
		client: &http.Client{
			Transport: clientutils.NewTransportHandler(
				transporter,
				clientutils.BaseURIModifier(x.GetBaseUri()),
				clientutils.UserAgentModifier[ApiClient](x.GetUserAgent()),
				clientutils.JSONHeadersModifier(),
				func(request *http.Request) error {
					request.Header.Set("api-key", x.GetApiKey())
					return nil
				},
			),
		},
	}
}

type ApiClient struct {
	client *http.Client
}

func (a *ApiClient) toDnsPath(domain string) string {
	return fmt.Sprintf("domains/%s/dns", url.PathEscape(strings.TrimSuffix(domain, ".")))
}

func (a *ApiClient) fetch(ctx context.Context, path string, method string, body io.Reader, object any) error {

	request, err := http.NewRequestWithContext(ctx, method, path, body)

	if err != nil {
		return err
	}

	response, err := a.client.Do(request)

	if err != nil {
		return err
	}

	defer response.Body.Close()

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", response.StatusCode, response.Status)
	}

	if !strings.HasPrefix(response.Header.Get("content-type"), "application/json") {
		return fmt.Errorf("unexpected response type: %s", response.Header.Get("content-type"))
	}

	if nil != object {

		if err := json.NewDecoder(response.Body).Decode(object); err != nil {
			return err
		}

		if v, ok := object.(StatusResponse); ok {
			if err := v.Error(); err != nil {
				return err
			}
		}
	}

	return nil
}
