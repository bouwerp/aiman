package google

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// refreshMargin is how long before its expiry an access token is renewed.
const refreshMargin = 5 * time.Minute

// FileTokens renews the access token 5 minutes before expiry under the lock,
// re-reading the file first. A refused refresh is ErrUnconfigured.
type FileTokens struct {
	Path, ClientPath string
	HTTP             *http.Client
	Now              func() time.Time
}

func (f *FileTokens) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func (f *FileTokens) due(c Credentials) bool {
	return c.AccessToken == "" || !f.now().Add(refreshMargin).Before(c.ExpiresAt)
}

// Token returns a usable access token, renewing it when it is due. Clients
// in other goroutines or processes share the file: the renewal runs under a
// lock, and a token another client renewed meanwhile is taken as it is.
func (f *FileTokens) Token(ctx context.Context) (string, error) {
	creds, err := Load(f.Path)
	if err != nil {
		return "", err
	}
	if !f.due(creds) {
		return creds.AccessToken, nil
	}
	unlock, err := lockCredentials(f.Path + ".lock")
	if err != nil {
		return "", fmt.Errorf("lock google login: %w", err)
	}
	defer unlock()
	if creds, err = Load(f.Path); err != nil {
		return "", err
	}
	if !f.due(creds) {
		return creds.AccessToken, nil
	}
	if creds.RefreshToken == "" {
		return "", fmt.Errorf("google login has no refresh token: %w", ErrUnconfigured)
	}
	client, err := LoadClient(f.ClientPath)
	if err != nil {
		return "", err
	}
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", creds.RefreshToken)
	form.Set("client_id", client.ID)
	form.Set("client_secret", client.Secret)
	ans, err := postToken(ctx, f.HTTP, form)
	if err != nil {
		return "", err
	}
	creds.AccessToken = ans.AccessToken
	creds.ExpiresAt = f.now().Add(time.Duration(ans.ExpiresIn) * time.Second).UTC()
	if ans.RefreshToken != "" {
		creds.RefreshToken = ans.RefreshToken
	}
	if s := shortScopes(ans.Scope); len(s) > 0 {
		creds.Scopes = s
	}
	if err := Store(f.Path, creds); err != nil {
		return "", err
	}
	return creds.AccessToken, nil
}

// tokenAnswer is the token endpoint's answer to a code exchange or refresh.
type tokenAnswer struct {
	AccessToken  string `json:"access_token"`  //nolint:gosec // G117: token endpoint answer
	RefreshToken string `json:"refresh_token"` //nolint:gosec // G117: token endpoint answer
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
	Error        string `json:"error"`
}

// postToken posts form to TokenURL. An invalid_grant answer (a refresh token
// revoked or expired, a code used twice) is ErrUnconfigured. No error text
// carries the form, which holds the secret and the tokens.
func postToken(ctx context.Context, hc *http.Client, form url.Values) (tokenAnswer, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return tokenAnswer{}, errors.New("google token: bad request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return tokenAnswer{}, fmt.Errorf("google token: %w", redactURLError(err))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return tokenAnswer{}, fmt.Errorf("google token: %w", err)
	}
	var ans tokenAnswer
	_ = json.Unmarshal(raw, &ans)
	if resp.StatusCode/100 != 2 {
		if ans.Error == "invalid_grant" || ans.Error == "unauthorized_client" || ans.Error == "invalid_client" {
			return tokenAnswer{}, fmt.Errorf("google refused the login (%s): %w", ans.Error, ErrUnconfigured)
		}
		if ans.Error != "" {
			return tokenAnswer{}, &APIError{Status: resp.StatusCode, Message: "token endpoint: " + ans.Error}
		}
		return tokenAnswer{}, &APIError{Status: resp.StatusCode, Message: "token endpoint"}
	}
	if ans.AccessToken == "" {
		return tokenAnswer{}, errors.New("google token: no access token in the answer")
	}
	return ans, nil
}

// redactURLError drops the URL from a transport error; the token endpoint
// URL carries nothing secret, but an API URL can carry a query.
func redactURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s: %w", ue.Op, ue.Err)
	}
	return err
}
