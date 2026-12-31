package pcloud_v2

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/go-resty/resty/v2"
)

const (
	apiServerUS = "https://api.pcloud.com/getapiserver"
	apiServerEU = "https://eapi.pcloud.com/getapiserver"

	pcloudOrigin  = "https://my.pcloud.com"
	pcloudReferer = "https://my.pcloud.com/"
)

func apiServerURL(region string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(region)) {
	case APIRegionUS, "":
		return apiServerUS, nil
	case APIRegionEU:
		return apiServerEU, nil
	default:
		return "", fmt.Errorf("invalid api_region %q: only us and eu are supported", region)
	}
}

func (d *PCloudV2) discoverAPIHost() (string, error) {
	endpoint, err := apiServerURL(d.APIRegion)
	if err != nil {
		return "", err
	}

	var resp APIServerResp
	_, err = base.RestyClient.R().
		SetHeader("Accept", "application/json").
		SetHeader("Origin", pcloudOrigin).
		SetHeader("Referer", pcloudReferer).
		SetHeader("User-Agent", d.userAgent()).
		SetResult(&resp).
		Get(endpoint)
	if err != nil {
		return "", fmt.Errorf("failed to discover pCloud API server: %w", err)
	}
	if err := resp.Err(); err != nil {
		return "", err
	}

	for _, host := range resp.API {
		host = strings.TrimSpace(host)
		if host != "" {
			return host, nil
		}
	}
	return "", fmt.Errorf("pCloud getapiserver returned no api host")
}

func (d *PCloudV2) userAgent() string {
	if strings.TrimSpace(d.UserAgent) != "" {
		return d.UserAgent
	}
	return DefaultUserAgent
}

func (d *PCloudV2) apiURL(endpoint string) string {
	return "https://" + d.apiHost + endpoint
}

func (d *PCloudV2) newRequest() *resty.Request {
	req := base.RestyClient.R().
		SetHeader("Accept", "application/json").
		SetHeader("Origin", pcloudOrigin).
		SetHeader("Referer", pcloudReferer).
		SetHeader("User-Agent", d.userAgent())
	d.applyAuth(req)
	return req
}

// applyAuth sets the credential query parameter. OAuth access tokens use the
// "access_token" parameter, while the legacy browser token uses "auth".
func (d *PCloudV2) applyAuth(req *resty.Request) {
	if strings.TrimSpace(d.AccessToken) != "" {
		req.SetQueryParam("access_token", d.AccessToken)
		return
	}
	req.SetQueryParam("auth", d.AuthCode)
}

// authQuery adds the credential to a url.Values, used by the raw upload
// requests which do not go through resty.
func (d *PCloudV2) authQuery(values url.Values) {
	if strings.TrimSpace(d.AccessToken) != "" {
		values.Set("access_token", d.AccessToken)
		return
	}
	values.Set("auth", d.AuthCode)
}

// request performs an authenticated API request. pCloud access tokens are
// long-lived and there is no refresh token, so no token renewal is needed.
func (d *PCloudV2) request(ctx context.Context, method, endpoint string, callback base.ReqCallback) (*resty.Response, error) {
	req := d.newRequest().SetContext(ctx)
	if callback != nil {
		callback(req)
	}
	res, err := req.Execute(method, endpoint)
	if err != nil {
		return nil, err
	}
	if res.IsError() {
		return res, fmt.Errorf("pcloud: unexpected status %d: %s", res.StatusCode(), strings.TrimSpace(res.String()))
	}
	return res, nil
}
