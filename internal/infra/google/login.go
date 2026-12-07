package google

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ErrLoginExpired is a login whose consent did not come back in time.
var ErrLoginExpired = errors.New("google login expired before the consent came back")

type httpClientKey struct{}

// WithHTTPClient makes StartLogin exchange the code and read the user info
// through hc instead of http.DefaultClient.
func WithHTTPClient(ctx context.Context, hc *http.Client) context.Context {
	return context.WithValue(ctx, httpClientKey{}, hc)
}

// Login is one consent in progress. The listener runs until the code is
// exchanged, the consent is refused, the login expires or ctx ends.
type Login struct {
	url     string
	expires time.Time

	done  chan struct{}
	once  sync.Once
	creds Credentials
	err   error
}

// URL is the consent page.
func (l *Login) URL() string { return l.url }

// ExpiresAt is when the listener stops.
func (l *Login) ExpiresAt() time.Time { return l.expires }

// Done is closed once the login ended.
func (l *Login) Done() <-chan struct{} { return l.done }

// Wait returns the credentials once the callback came and the code was
// exchanged. It writes no file.
func (l *Login) Wait(ctx context.Context) (Credentials, error) {
	select {
	case <-ctx.Done():
		return Credentials{}, ctx.Err()
	case <-l.done:
		return l.creds, l.err
	}
}

func (l *Login) finish(c Credentials, err error) {
	l.once.Do(func() {
		l.creds, l.err = c, err
		close(l.done)
	})
}

func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("google login: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// StartLogin listens on addr for ttl, builds the consent URL (PKCE S256,
// access_type=offline, prompt=consent, a random state) and returns at once.
func StartLogin(ctx context.Context, c Client, scopes []string, addr string, ttl time.Duration) (*Login, error) {
	if c.ID == "" || c.Secret == "" {
		return nil, fmt.Errorf("no google client: %w", ErrUnconfigured)
	}
	scopes, err := CheckScopes(scopes)
	if err != nil {
		return nil, err
	}
	if len(scopes) == 0 {
		scopes = DefaultScopes
	}
	verifier, err := randomToken()
	if err != nil {
		return nil, err
	}
	state, err := randomToken()
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("google login listen on %s: %w", addr, err)
	}
	host, _, _ := net.SplitHostPort(ln.Addr().String())
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		_ = ln.Close()
		return nil, errors.New("google login must listen on loopback")
	}
	redirect := "http://" + ln.Addr().String() + RedirectPath

	want := []string{"openid", "email"}
	for _, s := range scopes {
		want = append(want, ScopeURL[s])
	}
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{}
	q.Set("client_id", c.ID)
	q.Set("redirect_uri", redirect)
	q.Set("response_type", "code")
	q.Set("scope", strings.Join(want, " "))
	q.Set("state", state)
	q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
	q.Set("code_challenge_method", "S256")
	q.Set("access_type", "offline")
	q.Set("prompt", "consent")

	l := &Login{url: AuthorizeBase + "?" + q.Encode(), expires: time.Now().Add(ttl), done: make(chan struct{})}
	hc, _ := ctx.Value(httpClientKey{}).(*http.Client)
	ex := &exchanger{client: c, verifier: verifier, redirect: redirect, hc: hc}
	srv := &http.Server{
		Handler:           callbackHandler(state, l, ex),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = srv.Serve(ln) }()
	go func() {
		timer := time.NewTimer(ttl)
		defer timer.Stop()
		select {
		case <-l.done:
		case <-timer.C:
			l.finish(Credentials{}, ErrLoginExpired)
		case <-ctx.Done():
			l.finish(Credentials{}, ctx.Err())
		}
		// ctx may already be done here; the shutdown needs its own budget.
		shut, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	return l, nil
}

// exchanger trades the code for tokens and reads the account's email.
type exchanger struct {
	client   Client
	verifier string
	redirect string
	hc       *http.Client
	mu       sync.Mutex
	used     bool
}

func (e *exchanger) claim() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.used {
		return false
	}
	e.used = true
	return true
}

func (e *exchanger) exchange(ctx context.Context, code string) (Credentials, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("code_verifier", e.verifier)
	form.Set("redirect_uri", e.redirect)
	form.Set("client_id", e.client.ID)
	form.Set("client_secret", e.client.Secret)
	ans, err := postToken(ctx, e.hc, form)
	if err != nil {
		return Credentials{}, err
	}
	if ans.RefreshToken == "" {
		return Credentials{}, errors.New("google login: no refresh token in the answer; revoke aiman's access in your Google account and log in again")
	}
	email, err := userEmail(ctx, e.hc, ans.AccessToken)
	if err != nil {
		return Credentials{}, err
	}
	return Credentials{
		AccessToken:  ans.AccessToken,
		RefreshToken: ans.RefreshToken,
		ExpiresAt:    time.Now().Add(time.Duration(ans.ExpiresIn) * time.Second).UTC(),
		Scopes:       shortScopes(ans.Scope),
		Email:        email,
	}, nil
}

func userEmail(ctx context.Context, hc *http.Client, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, UserInfoURL, nil)
	if err != nil {
		return "", errors.New("google userinfo: bad request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("google userinfo: %w", redactURLError(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", &APIError{Status: resp.StatusCode, Message: "userinfo"}
	}
	var info struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return "", errors.New("google userinfo: bad answer")
	}
	return info.Email, nil
}

// callbackHandler answers Google's redirect. A wrong state or a missing code
// is refused and the login keeps waiting; a refused consent or a failed
// exchange ends it.
func callbackHandler(state string, l *Login, ex *exchanger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != RedirectPath {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			http.Error(w, "Google login state did not match.", http.StatusBadRequest)
			return
		}
		if msg := q.Get("error"); msg != "" {
			l.finish(Credentials{}, fmt.Errorf("google login refused: %s", msg))
			http.Error(w, "Google did not approve Aiman.", http.StatusBadRequest)
			return
		}
		code := q.Get("code")
		if code == "" {
			http.Error(w, "Google login did not return a code.", http.StatusBadRequest)
			return
		}
		if !ex.claim() {
			http.Error(w, "This Google login is already complete.", http.StatusConflict)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		creds, err := ex.exchange(ctx, code)
		if err != nil {
			l.finish(Credentials{}, err)
			http.Error(w, "Aiman could not finish the Google login. See aiman google auth status.", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<p>Aiman can read Google now. You can close this tab.</p>")
		l.finish(creds, nil)
	})
}
