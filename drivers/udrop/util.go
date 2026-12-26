package udrop

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

// login requests a fresh access_token + account_id via POST /authorize.
func (d *Udrop) login(ctx context.Context) error {
	var resp authorizeResp
	if err := d.postForm(ctx, "/authorize", map[string]string{
		"key1": d.Key1,
		"key2": d.Key2,
	}, &resp); err != nil {
		return fmt.Errorf("Udrop: failed to authorize: %w", err)
	}
	token := strings.TrimSpace(resp.Data.AccessToken)
	account := strings.TrimSpace(resp.Data.AccountID.String())
	if token == "" || account == "" {
		return fmt.Errorf("Udrop: authorize returned no token")
	}
	d.loginMu.Lock()
	d.accessToken, d.accountID = token, account
	d.loginMu.Unlock()
	return nil
}

// ensureLogin guarantees an access token is available.
func (d *Udrop) ensureLogin(ctx context.Context) error {
	d.loginMu.Lock()
	token := d.accessToken
	d.loginMu.Unlock()
	if token != "" {
		return nil
	}
	return d.login(ctx)
}

// request performs an authenticated POST against the API. It authorizes on
// demand when no token is present and retries once when the token is rejected.
func (d *Udrop) request(ctx context.Context, endpoint string, params map[string]string, result any) error {
	for attempt := 0; attempt < 2; attempt++ {
		d.loginMu.Lock()
		token, account := d.accessToken, d.accountID
		d.loginMu.Unlock()
		if token == "" || account == "" {
			if err := d.login(ctx); err != nil {
				return err
			}
			d.loginMu.Lock()
			token, account = d.accessToken, d.accountID
			d.loginMu.Unlock()
		}

		full := map[string]string{"access_token": token, "account_id": account}
		for k, v := range params {
			full[k] = v
		}
		body, code, err := d.doPost(ctx, endpoint, full)
		if err != nil {
			return fmt.Errorf("Udrop: request %s failed: %w", endpoint, err)
		}

		var env baseResp
		_ = utils.Json.Unmarshal(body, &env)

		if attempt == 0 && (code == 401 || (env.Err() != nil && looksLikeAuthError(env.Response))) {
			d.loginMu.Lock()
			d.accessToken, d.accountID = "", ""
			d.loginMu.Unlock()
			continue
		}
		if code < 200 || code >= 300 {
			return fmt.Errorf("Udrop: request %s failed (HTTP %d): %s", endpoint, code, strings.TrimSpace(string(body)))
		}
		if err := env.Err(); err != nil {
			return err
		}
		if result != nil {
			if err := utils.Json.Unmarshal(body, result); err != nil {
				return fmt.Errorf("Udrop: failed to decode response of %s: %w", endpoint, err)
			}
		}
		return nil
	}
	return fmt.Errorf("Udrop: request %s failed: authentication error", endpoint)
}

// postForm performs an unauthenticated POST (used by /authorize).
func (d *Udrop) postForm(ctx context.Context, endpoint string, params map[string]string, result any) error {
	body, code, err := d.doPost(ctx, endpoint, params)
	if err != nil {
		return err
	}
	if code < 200 || code >= 300 {
		return fmt.Errorf("HTTP %d: %s", code, strings.TrimSpace(string(body)))
	}
	var env baseResp
	_ = utils.Json.Unmarshal(body, &env)
	if err := env.Err(); err != nil {
		return err
	}
	if result != nil {
		if err := utils.Json.Unmarshal(body, result); err != nil {
			return fmt.Errorf("failed to decode response: %w", err)
		}
	}
	return nil
}

// doPost sends a form-urlencoded POST and returns the raw body and status code.
func (d *Udrop) doPost(ctx context.Context, endpoint string, params map[string]string) ([]byte, int, error) {
	form := url.Values{}
	for k, v := range params {
		form.Set(k, v)
	}
	res, err := base.RestyClient.R().
		SetContext(ctx).
		SetHeader("Accept", "application/json").
		SetHeader("Content-Type", "application/x-www-form-urlencoded").
		SetBody(form.Encode()).
		Post(DefaultAPIBase + endpoint)
	if err != nil {
		return nil, 0, err
	}
	return res.Body(), res.StatusCode(), nil
}

// looksLikeAuthError reports whether an API error message indicates an invalid
// or expired token.
func looksLikeAuthError(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "access_token") || strings.Contains(m, "account_id") || strings.Contains(m, "reauthenticate")
}

// joinObjectPath appends a child name to a parent path.
func joinObjectPath(parent, name string) string {
	if parent == "" || parent == "/" {
		return "/" + name
	}
	return strings.TrimSuffix(parent, "/") + "/" + name
}

// parentPathOf returns the parent directory path of a path (or "/").
func parentPathOf(p string) string {
	p = strings.TrimRight(strings.TrimSpace(p), "/")
	if p == "" {
		return "/"
	}
	if idx := strings.LastIndex(p, "/"); idx > 0 {
		return p[:idx]
	}
	return "/"
}

// isVisible reports whether a listing entry should be shown. UDrop keeps
// soft-deleted items in the listing with status "trash", so only the default
// (empty) and "active" states are visible.
func isVisible(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	return s == "" || s == "active"
}

// parseSize parses the byte sizes returned by the API (as a JSON number or a
// numeric string).
func parseSize(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// parseUdropTime parses the "Y-m-d H:i:s" timestamps used by the API.
func parseUdropTime(s *string) time.Time {
	if s == nil {
		return time.Time{}
	}
	v := strings.TrimSpace(*s)
	if v == "" {
		return time.Time{}
	}
	t, err := time.Parse("2006-01-02 15:04:05", v)
	if err != nil {
		return time.Time{}
	}
	return t
}
