package oidc

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
)

// ErrBearerUnavailable is wrapped by errors from Verify when the provider could
// not be discovered or its signing keys could not be fetched, so the token was
// not fully checked.
var ErrBearerUnavailable = errors.New("token verification is unavailable")

type BearerConfig struct {
	// Issuer is the OpenID Connect issuer URL the tokens must come from.
	Issuer string
	// Audience is the audience tokens must name, normally the service's URL.
	// Exactly one of Audience and AudienceFunc must be set.
	Audience string
	// AudienceFunc gives the audience on first use, for services that only
	// know their URL once they are serving. It is called again after a
	// failure.
	AudienceFunc func(context.Context) (string, error)
	// WithSubject, if set, is given the request context and the token's
	// subject by Require, and returns the context the wrapped handler sees.
	WithSubject func(ctx context.Context, subject string) context.Context
	// Now is the clock tokens are checked against. It defaults to time.Now.
	Now func() time.Time
}

// BearerVerifier checks RFC 9068 access tokens sent as
// "Authorization: Bearer <token>".
//
// The provider is discovered on first use rather than at construction, so a
// service still starts while its provider is down. A failed discovery is tried
// again once ten seconds have passed; until then, and while that retry is
// under way, requests fail at once with the same error. Signing keys are
// cached, and fetched again only for a token naming a key ID that isn't
// cached, or naming none and verified by no cached key, at most once a minute,
// or ten seconds after a failed fetch. Callers
// without a valid token can't make the verifier contact the provider any more
// often than that, and a provider's rotated key, which comes with a new key
// ID, is still picked up.
type BearerVerifier struct {
	issuer      string
	audience    func(context.Context) (string, error)
	withSubject func(context.Context, string) context.Context
	now         func() time.Time
	// clock times the backoffs, apart from now, which tests fix.
	clock func() time.Time

	// discovering is held while the provider is being discovered.
	discovering sync.Mutex

	mu          sync.Mutex
	verifier    *audienceVerifier
	discoverErr error
	failedAt    time.Time
}

const (
	// keyRefetchInterval is the least time between fetches of the provider's
	// signing keys.
	keyRefetchInterval = time.Minute
	// failureBackoff is how long a failed discovery or key fetch is reported
	// again rather than retried.
	failureBackoff = 10 * time.Second
)

// NewBearerVerifier checks cfg and returns a BearerVerifier for it. The
// provider is not contacted until the first token is verified.
func NewBearerVerifier(cfg BearerConfig) (*BearerVerifier, error) {
	if cfg.Issuer == "" {
		return nil, errors.New("the token issuer must be set")
	}
	if (cfg.Audience == "") == (cfg.AudienceFunc == nil) {
		return nil, errors.New("exactly one of the token audience and audience func must be set")
	}
	v := &BearerVerifier{
		issuer:      cfg.Issuer,
		audience:    cfg.AudienceFunc,
		withSubject: cfg.WithSubject,
		now:         cfg.Now,
		clock:       time.Now,
	}
	if cfg.Audience != "" {
		v.audience = func(context.Context) (string, error) { return cfg.Audience, nil }
	}
	if v.now == nil {
		v.now = time.Now
	}
	return v, nil
}

// Require passes requests to next only with a valid token. A request without
// one gets a 401 with a WWW-Authenticate challenge, never a redirect. If the
// provider can't be reached it gets a 502 instead, since that isn't the
// caller's fault and a 401 might send it off to fetch a new token.
func (v *BearerVerifier) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			raw, ok := BearerToken(r)
			if !ok {
				w.Header().Set("WWW-Authenticate", "Bearer")
				http.Error(w, "An access token is required", http.StatusUnauthorized)
				return
			}
			token, err := v.Verify(r.Context(), raw)
			if errors.Is(err, ErrBearerUnavailable) {
				slog.Error("Failed to set up access token verification", "error", err)
				http.Error(w, "Token verification is unavailable", http.StatusBadGateway)
				return
			}
			if err != nil {
				slog.Warn("Rejected access token", "error", err, "path", r.URL.Path)
				w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
				http.Error(w, "Invalid access token", http.StatusUnauthorized)
				return
			}
			ctx := context.WithValue(r.Context(), scopesKey{}, token.scopes())
			if v.withSubject != nil {
				ctx = v.withSubject(ctx, token.Subject)
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		},
	)
}

// BearerToken returns the token from r's Authorization header, and whether
// there was a non-empty one using the Bearer scheme.
func BearerToken(r *http.Request) (string, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}

// AccessToken is a verified access token.
type AccessToken struct {
	Subject string
	Expiry  time.Time
	idToken *oidc.IDToken
}

// Claims decodes the token's claims into v.
func (t *AccessToken) Claims(v any) error {
	return t.idToken.Claims(v)
}

// scopes returns the scopes in the token's space-delimited scope claim, or
// none if the claim is missing or isn't a string.
func (t *AccessToken) scopes() []string {
	var claims struct {
		Scope any `json:"scope"`
	}
	if err := t.Claims(&claims); err != nil {
		return nil
	}
	scope, _ := claims.Scope.(string)
	return strings.Fields(scope)
}

type scopesKey struct{}

// HasScope reports whether the request with context ctx was authenticated by
// an access token granting scope, for handlers behind [BearerVerifier.Require]
// or the bearer paths of [BrowserLogin]. Only an exact match for one of the
// token's scopes counts. It is false for a request authenticated by a browser
// session, or by a token without a valid scope claim.
func HasScope(ctx context.Context, scope string) bool {
	scopes, _ := ctx.Value(scopesKey{}).([]string)
	return scope != "" && slices.Contains(scopes, scope)
}

// Verify checks raw is an access token from the issuer for the audience. The
// error wraps ErrBearerUnavailable if the provider could not be discovered or
// its signing keys could not be fetched.
//
// A token is accepted if it is a JWT of type at+jwt, signed by one of the
// issuer's keys, issued by the issuer, unexpired, and with the configured
// audience (normally the service's own URL) among its audiences. An audience
// that is a bare origin matches with or without a trailing slash, as some
// clients add one. Scopes aren't checked here; see [HasScope]. The type check
// is what stops an ID token, which is signed by the same keys, standing in for
// an access token.
func (v *BearerVerifier) Verify(ctx context.Context, raw string) (*AccessToken, error) {
	verifier, err := v.discover(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBearerUnavailable, err)
	}
	id, err := verifier.tokens.Verify(ctx, raw)
	if errors.Is(err, errKeysUnavailable) {
		return nil, fmt.Errorf("%w: %w", ErrBearerUnavailable, err)
	}
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(id.Audience, func(a string) bool { return audienceMatches(verifier.audience, a) }) {
		return nil, fmt.Errorf("token audience %q does not include %q", id.Audience, verifier.audience)
	}
	if err := checkType(raw); err != nil {
		return nil, err
	}
	return &AccessToken{Subject: id.Subject, Expiry: id.Expiry, idToken: id}, nil
}

// audienceVerifier verifies tokens, leaving the audience to be checked
// against audience.
type audienceVerifier struct {
	tokens   *tokenVerifier
	audience string
}

// audienceMatches reports whether a token audience of got names want: exactly,
// or as the same bare origin with or without a trailing slash.
func audienceMatches(want, got string) bool {
	if want == got {
		return true
	}
	want, got = strings.TrimSuffix(want, "/"), strings.TrimSuffix(got, "/")
	return want == got && isOrigin(want)
}

func isOrigin(s string) bool {
	u, err := url.Parse(s)
	return err == nil &&
		u.Scheme != "" &&
		u.Host != "" &&
		u.Opaque == "" &&
		u.User == nil &&
		u.Path == "" &&
		u.RawQuery == "" &&
		!u.ForceQuery &&
		u.Fragment == ""
}

func (v *BearerVerifier) discover(ctx context.Context) (*audienceVerifier, error) {
	verifier, done, err := v.discovered()
	if done {
		return verifier, err
	}
	// Callers that already have an error to give don't wait for a retry.
	if v.lastDiscoverErr() != nil {
		if !v.discovering.TryLock() {
			return nil, v.lastDiscoverErr()
		}
	} else {
		v.discovering.Lock()
	}
	defer v.discovering.Unlock()
	if verifier, done, err := v.discovered(); done {
		return verifier, err
	}

	audience, err := v.audience(ctx)
	if err != nil {
		return nil, fmt.Errorf("work out token audience: %w", err)
	}
	verifier, err = v.discoverProvider(ctx, audience)

	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil {
		v.discoverErr, v.failedAt = err, v.clock()
		return nil, err
	}
	v.verifier, v.discoverErr = verifier, nil
	return verifier, nil
}

// discovered returns the verifier from an earlier discovery, or the error from
// one that failed within failureBackoff, and whether there was either.
func (v *BearerVerifier) discovered() (*audienceVerifier, bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.verifier != nil {
		return v.verifier, true, nil
	}
	if v.discoverErr != nil && v.clock().Sub(v.failedAt) < failureBackoff {
		return nil, true, v.discoverErr
	}
	return nil, false, nil
}

func (v *BearerVerifier) lastDiscoverErr() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.discoverErr
}

// discoverProvider ignores ctx's cancellation, so a caller giving up can't
// leave a failure cached for everyone else.
func (v *BearerVerifier) discoverProvider(ctx context.Context, audience string) (*audienceVerifier, error) {
	provider, err := oidc.NewProvider(providerContext(context.WithoutCancel(ctx)), v.issuer)
	if err != nil {
		return nil, fmt.Errorf("discover OIDC provider: %w", err)
	}
	tokens, err := newTokenVerifier(provider, v.issuer, oidc.Config{SkipClientIDCheck: true, Now: v.now}, v.clock)
	if err != nil {
		return nil, err
	}
	return &audienceVerifier{tokens: tokens, audience: audience}, nil
}

// providerContext gives go-oidc's requests a timeout, since discovery holds a
// lock that every caller waits on.
func providerContext(ctx context.Context) context.Context {
	return oidc.ClientContext(ctx, &http.Client{Timeout: defaultTimeout})
}

// errKeysUnavailable is wrapped by errors from tokenVerifier.Verify when the
// provider's signing keys could not be fetched, so the token was not checked.
var errKeysUnavailable = errors.New("the provider's signing keys could not be fetched")

// tokenVerifier verifies JWTs signed with the provider's keys, telling a
// failure to fetch the keys apart from a bad token.
type tokenVerifier struct {
	verifier *oidc.IDTokenVerifier
}

func newTokenVerifier(
	provider *oidc.Provider,
	issuer string,
	config oidc.Config,
	clock func() time.Time,
) (*tokenVerifier, error) {
	var metadata struct {
		KeysURL    string   `json:"jwks_uri"`
		Algorithms []string `json:"id_token_signing_alg_values_supported"`
	}
	if err := provider.Claims(&metadata); err != nil {
		return nil, fmt.Errorf("read OIDC provider metadata: %w", err)
	}
	config.SupportedSigningAlgs = metadata.Algorithms
	return &tokenVerifier{
		verifier: oidc.NewVerifier(issuer, &keySet{url: metadata.KeysURL, clock: clock}, &config),
	}, nil
}

func (v *tokenVerifier) Verify(ctx context.Context, raw string) (*oidc.IDToken, error) {
	var fetchErr error
	id, err := v.verifier.Verify(context.WithValue(ctx, keyFetchErrorKey{}, &fetchErr), raw)
	if fetchErr != nil {
		return nil, fmt.Errorf("%w: %w", errKeysUnavailable, fetchErr)
	}
	return id, err
}

type keyFetchErrorKey struct{}

// keySet caches the provider's signing keys, fetching them again only for a
// token whose key ID isn't cached, and no more often than keyRefetchInterval,
// or failureBackoff after a failed fetch. go-oidc's RemoteKeySet fetches again
// for any token no cached key verifies, which lets anyone make it contact the
// provider at will.
//
// A failure to fetch the keys is recorded in the *error under keyFetchErrorKey
// in the context, as go-oidc's verifier turns every signature error into the
// same string, so it couldn't otherwise be told apart from a bad signature.
type keySet struct {
	url   string
	clock func() time.Time

	// fetching is held while the keys are being fetched.
	fetching sync.Mutex

	mu        sync.Mutex
	keys      []jose.JSONWebKey
	fetchedAt time.Time
	fetchErr  error
}

func (k *keySet) VerifySignature(ctx context.Context, raw string) ([]byte, error) {
	jws, err := jose.ParseSignedCompact(raw, signingAlgorithms)
	if err != nil {
		return nil, fmt.Errorf("parse token: %w", err)
	}
	keyID := jws.Signatures[0].Header.KeyID
	keys, fetchedAt, _ := k.cached()
	if payload, known := verifyWith(jws, keys, keyID); payload != nil || known {
		return payload, signatureErr(payload)
	}

	k.fetching.Lock()
	defer k.fetching.Unlock()
	keys, latest, fetchErr := k.cached()
	wait := keyRefetchInterval
	if fetchErr != nil {
		wait = failureBackoff
	}
	if latest.Equal(fetchedAt) && (latest.IsZero() || k.clock().Sub(latest) >= wait) {
		keys, fetchErr = k.fetch(ctx)
	}
	if payload, _ := verifyWith(jws, keys, keyID); payload != nil {
		return payload, nil
	}
	if fetchErr != nil {
		if report, ok := ctx.Value(keyFetchErrorKey{}).(*error); ok {
			*report = fetchErr
		}
		return nil, fetchErr
	}
	return nil, signatureErr(nil)
}

// signingAlgorithms are those go-oidc supports. Its verifier has already
// checked the token's algorithm against the provider's.
var signingAlgorithms = []jose.SignatureAlgorithm{
	jose.RS256, jose.RS384, jose.RS512,
	jose.ES256, jose.ES384, jose.ES512,
	jose.PS256, jose.PS384, jose.PS512,
	jose.EdDSA,
}

func (k *keySet) cached() ([]jose.JSONWebKey, time.Time, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.keys, k.fetchedAt, k.fetchErr
}

// fetch fetches the keys and caches them, returning the cached keys and the
// fetch's error. The keys cached before are kept if the fetch fails.
func (k *keySet) fetch(ctx context.Context) ([]jose.JSONWebKey, error) {
	keys, err := fetchKeys(context.WithoutCancel(ctx), k.url)
	k.mu.Lock()
	defer k.mu.Unlock()
	k.fetchedAt, k.fetchErr = k.clock(), err
	if err == nil {
		k.keys = keys
	}
	return k.keys, err
}

func fetchKeys(ctx context.Context, url string) ([]jose.JSONWebKey, error) {
	ctx, cancel := context.WithTimeout(ctx, defaultTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("fetch signing keys: %w", err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch signing keys: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch signing keys: %s", res.Status)
	}
	var set jose.JSONWebKeySet
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&set); err != nil {
		return nil, fmt.Errorf("decode signing keys: %w", err)
	}
	return set.Keys, nil
}

// verifyWith returns jws's payload if one of keys verifies it, and whether
// keys has any for keyID. A token without a key ID is tried against every
// key, and its key is never known.
func verifyWith(jws *jose.JSONWebSignature, keys []jose.JSONWebKey, keyID string) ([]byte, bool) {
	known := false
	for _, key := range keys {
		if keyID != "" && key.KeyID != keyID {
			continue
		}
		known = keyID != ""
		if payload, err := jws.Verify(key); err == nil {
			return payload, known
		}
	}
	return nil, known
}

func signatureErr(payload []byte) error {
	if payload != nil {
		return nil
	}
	return errors.New("no signing key verifies the token")
}

// checkType requires the RFC 9068 type in the JWT header, in either of the
// forms the RFC allows.
func checkType(raw string) error {
	encoded, _, _ := strings.Cut(raw, ".")
	header, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return fmt.Errorf("decode token header: %w", err)
	}
	var h struct {
		Type string `json:"typ"`
	}
	if err := json.Unmarshal(header, &h); err != nil {
		return fmt.Errorf("parse token header: %w", err)
	}
	if t := strings.ToLower(h.Type); t != "at+jwt" && t != "application/at+jwt" {
		return fmt.Errorf("token type %q is not an access token", h.Type)
	}
	return nil
}
