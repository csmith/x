package oidc

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"chameth.com/x/internal/oidctest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testAudience  = "https://service.example"
	discoveryPath = "/.well-known/openid-configuration"
	keysPath      = "/jwks"
)

var testNow = time.Date(2026, 11, 8, 14, 0, 0, 0, time.UTC)

func newVerifier(t *testing.T, p *oidctest.Provider) *BearerVerifier {
	t.Helper()
	v, _ := newVerifierWithClock(t, p)
	return v
}

// newVerifierWithClock also returns the clock the verifier's backoffs are
// timed by.
func newVerifierWithClock(t *testing.T, p *oidctest.Provider) (*BearerVerifier, *testClock) {
	t.Helper()
	v, err := NewBearerVerifier(
		BearerConfig{
			Issuer:   p.Issuer(),
			Audience: testAudience,
			WithSubject: func(ctx context.Context, subject string) context.Context {
				return context.WithValue(ctx, subjectKey{}, subject)
			},
			Now: func() time.Time { return testNow },
		},
	)
	require.NoError(t, err)
	clock := &testClock{now: testNow}
	v.clock = clock.Now
	return v, clock
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func serve(t *testing.T, v *BearerVerifier, header string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/things", nil)
	if header != "" {
		r.Header.Set("Authorization", header)
	}
	rec := httptest.NewRecorder()
	v.Require(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				subject, _ := r.Context().Value(subjectKey{}).(string)
				_, _ = w.Write([]byte("hello " + subject))
			},
		),
	).ServeHTTP(rec, r)
	return rec
}

func TestNewBearerVerifier_requiresConfig(t *testing.T) {
	audienceFunc := func(context.Context) (string, error) { return testAudience, nil }
	tests := map[string]BearerConfig{
		"no issuer":    {Audience: testAudience},
		"no audience":  {Issuer: "https://id.example"},
		"two audience": {Issuer: "https://id.example", Audience: testAudience, AudienceFunc: audienceFunc},
	}
	for name, cfg := range tests {
		t.Run(
			name,
			func(t *testing.T) {
				_, err := NewBearerVerifier(cfg)
				assert.Error(t, err)
			},
		)
	}
	_, err := NewBearerVerifier(BearerConfig{Issuer: "https://id.example", AudienceFunc: audienceFunc})
	assert.NoError(t, err)
}

func TestBearerVerifier_Require_acceptsAValidToken(t *testing.T) {
	p := oidctest.New(t, testNow)

	rec := serve(t, newVerifier(t, p), "Bearer "+p.AccessToken(testAudience, testNow, nil))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "hello service-caller", rec.Body.String())
}

func TestBearerVerifier_Require_acceptsTheSchemeInAnyCase(t *testing.T) {
	p := oidctest.New(t, testNow)

	assert.Equal(
		t,
		http.StatusOK,
		serve(t, newVerifier(t, p), "bearer "+p.AccessToken(testAudience, testNow, nil)).Code,
	)
}

func TestBearerVerifier_Require_challengesMissingTokens(t *testing.T) {
	v := newVerifier(t, oidctest.New(t, testNow))

	for _, header := range []string{"", "Bearer ", "Basic dXNlcjpwYXNz", "Bearer"} {
		rec := serve(t, v, header)
		assert.Equal(t, http.StatusUnauthorized, rec.Code, header)
		assert.Equal(t, "Bearer", rec.Header().Get("WWW-Authenticate"), header)
	}
}

func TestBearerVerifier_Require_rejectsBadTokens(t *testing.T) {
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	tests := map[string]func(p *oidctest.Provider) string{
		"another service's": func(p *oidctest.Provider) string {
			return p.AccessToken("https://other.example", testNow, nil)
		},
		"another issuer's": func(p *oidctest.Provider) string {
			return p.AccessToken(testAudience, testNow, func(c map[string]any) { c["iss"] = "https://evil.example" })
		},
		"expired": func(p *oidctest.Provider) string {
			return p.AccessToken(testAudience, testNow.Add(-2*time.Hour), nil)
		},
		"an ID token": func(p *oidctest.Provider) string {
			return p.Sign(
				p.Key,
				"JWT",
				map[string]any{
					"iss": p.Issuer(),
					"sub": "user-1",
					"aud": testAudience,
					"exp": testNow.Add(time.Hour).Unix(),
				},
			)
		},
		"untyped": func(p *oidctest.Provider) string {
			return p.Sign(
				p.Key,
				"",
				map[string]any{
					"iss": p.Issuer(),
					"sub": "user-1",
					"aud": testAudience,
					"exp": testNow.Add(time.Hour).Unix(),
				},
			)
		},
		"signed by another key": func(p *oidctest.Provider) string {
			return p.Sign(
				other,
				"at+jwt",
				map[string]any{
					"iss": p.Issuer(),
					"sub": "c",
					"aud": testAudience,
					"exp": testNow.Add(time.Hour).Unix(),
				},
			)
		},
		"not a JWT": func(*oidctest.Provider) string { return "nonsense" },
	}
	for name, token := range tests {
		t.Run(
			name,
			func(t *testing.T) {
				p := oidctest.New(t, testNow)
				rec := serve(t, newVerifier(t, p), "Bearer "+token(p))
				assert.Equal(t, http.StatusUnauthorized, rec.Code)
				assert.Equal(t, `Bearer error="invalid_token"`, rec.Header().Get("WWW-Authenticate"))
			},
		)
	}
}

func TestBearerVerifier_Verify_acceptsTheApplicationTypeForm(t *testing.T) {
	p := oidctest.New(t, testNow)
	v := newVerifier(t, p)
	raw := p.Sign(
		p.Key,
		"application/at+jwt",
		map[string]any{
			"iss": p.Issuer(),
			"sub": "c",
			"aud": []string{"https://other.example", testAudience},
			"exp": testNow.Add(time.Hour).Unix(),
		},
	)

	token, err := v.Verify(t.Context(), raw)

	require.NoError(t, err)
	assert.Equal(t, "c", token.Subject)
	assert.Equal(t, testNow.Add(time.Hour), token.Expiry.UTC())
}

func TestBearerVerifier_Verify_exposesClaims(t *testing.T) {
	p := oidctest.New(t, testNow)

	token, err := newVerifier(t, p).Verify(
		t.Context(),
		p.AccessToken(testAudience, testNow, func(c map[string]any) { c["role"] = "x" }),
	)

	require.NoError(t, err)
	var claims struct {
		Role string `json:"role"`
	}
	require.NoError(t, token.Claims(&claims))
	assert.Equal(t, "x", claims.Role)
}

func TestBearerVerifier_Require_providerDownIsRetriedAfterBackoff(t *testing.T) {
	p := oidctest.New(t, testNow)
	v, clock := newVerifierWithClock(t, p)
	header := "Bearer " + p.AccessToken(testAudience, testNow, nil)

	p.SetDown(true)
	for range 20 {
		assert.Equal(t, http.StatusBadGateway, serve(t, v, header).Code)
	}
	assert.Equal(t, 1, p.Requests(discoveryPath))

	p.SetDown(false)
	clock.Advance(failureBackoff - time.Second)
	assert.Equal(t, http.StatusBadGateway, serve(t, v, header).Code)
	assert.Equal(t, 1, p.Requests(discoveryPath))

	clock.Advance(time.Second)
	assert.Equal(t, http.StatusOK, serve(t, v, header).Code)
	assert.Equal(t, 2, p.Requests(discoveryPath))
}

func TestBearerVerifier_Verify_failedDiscoveryDoesNotWaitForARetry(t *testing.T) {
	p := oidctest.New(t, testNow)
	v, clock := newVerifierWithClock(t, p)
	raw := p.AccessToken(testAudience, testNow, nil)
	p.SetDown(true)
	_, err := v.Verify(t.Context(), raw)
	require.ErrorIs(t, err, ErrBearerUnavailable)
	clock.Advance(failureBackoff)

	// As if a retry were under way and stuck on a slow provider.
	v.discovering.Lock()
	defer v.discovering.Unlock()
	_, err = v.Verify(t.Context(), raw)

	require.ErrorIs(t, err, ErrBearerUnavailable)
	assert.Equal(t, 1, p.Requests(discoveryPath))
}

func TestBearerVerifier_Verify_badSignatureForACachedKeyIsNotFetched(t *testing.T) {
	p := oidctest.New(t, testNow)
	v := newVerifier(t, p)
	_, err := v.Verify(t.Context(), p.AccessToken(testAudience, testNow, nil))
	require.NoError(t, err)
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	for range 20 {
		_, err := v.Verify(t.Context(), p.SignWithKeyID(other, p.KeyID, "at+jwt", accessClaims(p)))
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrBearerUnavailable)
	}
	assert.Equal(t, 1, p.Requests(keysPath))
}

func TestBearerVerifier_Verify_unknownKeysAreFetchedAtMostOnceAMinute(t *testing.T) {
	p := oidctest.New(t, testNow)
	v, clock := newVerifierWithClock(t, p)
	_, err := v.Verify(t.Context(), p.AccessToken(testAudience, testNow, nil))
	require.NoError(t, err)
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	unknown := func() {
		t.Helper()
		for i := range 10 {
			_, err := v.Verify(
				t.Context(),
				p.SignWithKeyID(other, fmt.Sprint("unknown-", i), "at+jwt", accessClaims(p)),
			)
			require.Error(t, err)
			require.NotErrorIs(t, err, ErrBearerUnavailable)
			_, err = v.Verify(t.Context(), p.Sign(other, "at+jwt", accessClaims(p)))
			require.Error(t, err)
		}
	}

	unknown()
	assert.Equal(t, 1, p.Requests(keysPath), "within a minute of the first fetch")

	clock.Advance(keyRefetchInterval)
	unknown()
	assert.Equal(t, 2, p.Requests(keysPath))
}

func TestBearerVerifier_Verify_picksUpARotatedKey(t *testing.T) {
	p := oidctest.New(t, testNow)
	v, clock := newVerifierWithClock(t, p)
	_, err := v.Verify(t.Context(), p.AccessToken(testAudience, testNow, nil))
	require.NoError(t, err)

	clock.Advance(keyRefetchInterval)
	p.Rotate()
	_, err = v.Verify(t.Context(), p.AccessToken(testAudience, testNow, nil))

	require.NoError(t, err)
	assert.Equal(t, 2, p.Requests(keysPath))
}

func TestBearerVerifier_Require_keysDownIsUnavailableAndRetriedAfterBackoff(t *testing.T) {
	p := oidctest.New(t, testNow)
	v, clock := newVerifierWithClock(t, p)
	header := "Bearer " + p.AccessToken(testAudience, testNow, nil)

	p.SetKeysDown(true)
	_, err := v.Verify(t.Context(), p.AccessToken(testAudience, testNow, nil))
	require.ErrorIs(t, err, ErrBearerUnavailable)
	assert.Equal(t, http.StatusBadGateway, serve(t, v, header).Code)

	p.SetKeysDown(false)
	assert.Equal(t, http.StatusBadGateway, serve(t, v, header).Code, "within the backoff")
	assert.Equal(t, 1, p.Requests(keysPath))

	clock.Advance(failureBackoff)
	assert.Equal(t, http.StatusOK, serve(t, v, header).Code)
	assert.Equal(t, 2, p.Requests(keysPath))
}

func TestBearerVerifier_Verify_unknownKeyIsNotUnavailable(t *testing.T) {
	p := oidctest.New(t, testNow)
	v := newVerifier(t, p)
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	raw := p.Sign(
		other,
		"at+jwt",
		map[string]any{
			"iss": p.Issuer(),
			"sub": "service-caller",
			"aud": testAudience,
			"exp": testNow.Add(time.Hour).Unix(),
		},
	)

	_, err = v.Verify(t.Context(), raw)

	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrBearerUnavailable)
}

func TestBearerVerifier_Verify_audienceFuncFailureIsUnavailable(t *testing.T) {
	p := oidctest.New(t, testNow)
	calls := 0
	v, err := NewBearerVerifier(
		BearerConfig{
			Issuer: p.Issuer(),
			AudienceFunc: func(context.Context) (string, error) {
				calls++
				if calls == 1 {
					return "", errors.New("not serving yet")
				}
				return testAudience, nil
			},
			Now: func() time.Time { return testNow },
		},
	)
	require.NoError(t, err)
	raw := p.AccessToken(testAudience, testNow, nil)

	_, err = v.Verify(t.Context(), raw)
	require.ErrorIs(t, err, ErrBearerUnavailable)

	_, err = v.Verify(t.Context(), raw)
	assert.NoError(t, err)
}

func accessClaims(p *oidctest.Provider) map[string]any {
	return map[string]any{
		"iss": p.Issuer(),
		"sub": "service-caller",
		"aud": testAudience,
		"exp": testNow.Add(time.Hour).Unix(),
	}
}

func TestBearerVerifier_Verify_bareOriginAudienceMatchesWithOrWithoutTrailingSlash(t *testing.T) {
	tests := []struct {
		configured, token string
		ok                bool
	}{
		{"https://service.example", "https://service.example/", true},
		{"https://service.example/", "https://service.example", true},
		{"https://service.example:8443", "https://service.example:8443/", true},
		{"https://service.example/api", "https://service.example/api/", false},
		{"https://service.example/api/", "https://service.example/api", false},
		{"https://service.example", "https://service.example//", false},
		{"https://service.example", "https://other.example/", false},
		{"https://service.example", "https://service.example/?", false},
	}
	for _, test := range tests {
		t.Run(
			test.configured+" "+test.token,
			func(t *testing.T) {
				p := oidctest.New(t, testNow)
				v, err := NewBearerVerifier(
					BearerConfig{
						Issuer:   p.Issuer(),
						Audience: test.configured,
						Now:      func() time.Time { return testNow },
					},
				)
				require.NoError(t, err)

				_, err = v.Verify(t.Context(), p.AccessToken(test.token, testNow, nil))

				if test.ok {
					assert.NoError(t, err)
				} else {
					require.Error(t, err)
					assert.NotErrorIs(t, err, ErrBearerUnavailable)
				}
			},
		)
	}
}

func TestBearerVerifier_Verify_cancelledCallerDoesNotCacheADiscoveryFailure(t *testing.T) {
	p := oidctest.New(t, testNow)
	v := newVerifier(t, p)
	raw := p.AccessToken(testAudience, testNow, nil)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	_, _ = v.Verify(cancelled, raw)
	_, err := v.Verify(t.Context(), raw)

	require.NoError(t, err)
	assert.Equal(t, 1, p.Requests(discoveryPath))
}

func TestHasScope(t *testing.T) {
	tests := map[string]struct {
		scope any
		want  map[string]bool
	}{
		"several scopes": {
			scope: "workflows:read workflows:edit",
			want:  map[string]bool{"workflows:read": true, "workflows:edit": true, "workflows": false, "": false},
		},
		"extra spaces": {
			scope: " workflows:edit  other ",
			want:  map[string]bool{"workflows:edit": true, "other": true, "": false},
		},
		"no claim": {
			want: map[string]bool{"workflows:edit": false},
		},
		"not a string": {
			scope: []string{"workflows:edit"},
			want:  map[string]bool{"workflows:edit": false},
		},
	}
	for name, test := range tests {
		t.Run(
			name,
			func(t *testing.T) {
				p := oidctest.New(t, testNow)
				raw := p.AccessToken(
					testAudience,
					testNow,
					func(c map[string]any) {
						if test.scope != nil {
							c["scope"] = test.scope
						}
					},
				)
				r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/things", nil)
				r.Header.Set("Authorization", "Bearer "+raw)
				got := map[string]bool{}
				rec := httptest.NewRecorder()
				newVerifier(t, p).Require(
					http.HandlerFunc(
						func(_ http.ResponseWriter, r *http.Request) {
							for scope := range test.want {
								got[scope] = HasScope(r.Context(), scope)
							}
						},
					),
				).ServeHTTP(rec, r)

				require.Equal(t, http.StatusOK, rec.Code)
				assert.Equal(t, test.want, got)
			},
		)
	}
}

func TestHasScope_falseWithoutAVerifiedToken(t *testing.T) {
	assert.False(t, HasScope(t.Context(), "workflows:edit"))
}
