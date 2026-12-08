// Package atproto writes to an AT Protocol personal data server (PDS) as one
// account, logged in with an app password: putting, getting, deleting and
// listing records, uploading blobs, and making record keys.
package atproto

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const defaultTimeout = 30 * time.Second

// Client makes requests to a PDS as one logged-in account. It is safe for
// concurrent use.
//
// When the PDS says the login has expired, the client renews it, logging in
// afresh if need be, and repeats the request once.
type Client struct {
	pds        string
	identifier string
	password   string
	httpClient *http.Client

	mu      sync.Mutex
	session session
}

type session struct {
	did     string
	access  string
	refresh string
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient sets the client used for requests to the PDS. The default
// client times out after 30 seconds.
func WithHTTPClient(client *http.Client) Option {
	return func(c *Client) {
		c.httpClient = client
	}
}

// Login logs in to the PDS at the given URL (e.g. https://bsky.social) as the
// account with the given handle or DID, using an app password.
func Login(ctx context.Context, pds, identifier, password string, opts ...Option) (*Client, error) {
	c := &Client{
		pds:        strings.TrimSuffix(pds, "/"),
		identifier: identifier,
		password:   password,
		httpClient: &http.Client{Timeout: defaultTimeout},
	}
	for _, opt := range opts {
		opt(c)
	}

	s, err := c.createSession(ctx)
	if err != nil {
		return nil, err
	}
	c.session = s
	return c, nil
}

// DID returns the DID of the logged-in account.
func (c *Client) DID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.session.did
}

func (c *Client) query(ctx context.Context, nsid string, query url.Values, out any) error {
	return c.call(ctx, http.MethodGet, nsid, query, "", nil, out)
}

func (c *Client) procedure(ctx context.Context, nsid string, in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("encode %s request: %w", nsid, err)
	}
	return c.call(ctx, http.MethodPost, nsid, nil, "application/json", b, out)
}

// call makes an XRPC request as the logged-in account, renewing the session
// and trying once more if the PDS says it has expired. The response is
// decoded into out unless it is nil.
func (c *Client) call(
	ctx context.Context,
	method, nsid string,
	query url.Values,
	contentType string,
	body []byte,
	out any,
) error {
	c.mu.Lock()
	s := c.session
	c.mu.Unlock()

	err := c.do(ctx, method, nsid, query, contentType, body, s.access, out)
	var xe *Error
	if !errors.As(err, &xe) || !xe.expiredSession() {
		return err
	}

	s, err = c.renew(ctx, s.access)
	if err != nil {
		return err
	}
	return c.do(ctx, method, nsid, query, contentType, body, s.access, out)
}

// renew replaces the session that used the given access token, unless another
// request already has.
func (c *Client) renew(ctx context.Context, stale string) (session, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session.access != stale {
		return c.session, nil
	}

	s, err := c.refreshSession(ctx, c.session.refresh)
	if err != nil {
		if Retryable(err) {
			return session{}, err
		}
		s, err = c.createSession(ctx)
		if err != nil {
			return session{}, err
		}
	}
	c.session = s
	return s, nil
}

func (c *Client) createSession(ctx context.Context) (session, error) {
	b, err := json.Marshal(map[string]string{"identifier": c.identifier, "password": c.password})
	if err != nil {
		return session{}, err
	}
	return c.sessionCall(ctx, "com.atproto.server.createSession", "application/json", b, "")
}

func (c *Client) refreshSession(ctx context.Context, refresh string) (session, error) {
	return c.sessionCall(ctx, "com.atproto.server.refreshSession", "", nil, refresh)
}

func (c *Client) sessionCall(
	ctx context.Context,
	nsid, contentType string,
	body []byte,
	token string,
) (session, error) {
	var res struct {
		DID        string `json:"did"`
		AccessJWT  string `json:"accessJwt"`
		RefreshJWT string `json:"refreshJwt"`
	}
	if err := c.do(ctx, http.MethodPost, nsid, nil, contentType, body, token, &res); err != nil {
		return session{}, err
	}
	if res.DID == "" || res.AccessJWT == "" {
		return session{}, fmt.Errorf("%s: response has no DID or access token", nsid)
	}
	return session{did: res.DID, access: res.AccessJWT, refresh: res.RefreshJWT}, nil
}

func (c *Client) do(
	ctx context.Context,
	method, nsid string,
	query url.Values,
	contentType string,
	body []byte,
	token string,
	out any,
) error {
	target := c.pds + "/xrpc/" + nsid
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return fmt.Errorf("build %s request: %w", nsid, err)
	}
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	res, err := c.httpClient.Do(req)
	if err != nil {
		return &Error{Method: nsid, err: err, retryable: ctx.Err() == nil}
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusOK {
		return responseError(nsid, res)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, res.Body)
		return nil
	}
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		return &Error{
			Method:    nsid,
			Status:    res.StatusCode,
			err:       fmt.Errorf("decode response: %w", err),
			retryable: ctx.Err() == nil,
		}
	}
	return nil
}

// Error is a request to the PDS that failed, either because it couldn't be
// made or because the PDS refused it.
type Error struct {
	// Method is the XRPC method called, e.g. com.atproto.repo.putRecord.
	Method string
	// Status is the HTTP status the PDS answered with, or 0 if there was no
	// answer.
	Status int
	// Name and Message are the error the PDS gave, if any, e.g. RecordNotFound.
	Name    string
	Message string

	err       error
	retryable bool
}

func responseError(nsid string, res *http.Response) *Error {
	b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	var body struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	e := &Error{Method: nsid, Status: res.StatusCode}
	if json.Unmarshal(b, &body) == nil && body.Error != "" {
		e.Name, e.Message = body.Error, body.Message
	} else {
		e.Message = strings.TrimSpace(string(b))
	}
	return e
}

func (e *Error) Error() string {
	if e.err != nil {
		return fmt.Sprintf("%s: %v", e.Method, e.err)
	}
	msg := fmt.Sprintf("%s: status %d", e.Method, e.Status)
	if e.Name != "" {
		msg += ": " + e.Name
	}
	if e.Message != "" {
		msg += ": " + e.Message
	}
	return msg
}

func (e *Error) Unwrap() error {
	return e.err
}

// ErrRecordNotFound matches, with errors.Is, the error from getting a record
// that doesn't exist.
var ErrRecordNotFound = errors.New("record not found")

func (e *Error) Is(target error) bool {
	return target == ErrRecordNotFound && e.Name == "RecordNotFound"
}

// Retryable reports whether the request might succeed if made again: it
// couldn't be made or its answer couldn't be read, or the PDS failed or asked
// for it to be slowed down. A request the PDS refused, or one whose context
// ended, is not retryable.
func (e *Error) Retryable() bool {
	if e.err != nil {
		return e.retryable
	}
	return e.Status == http.StatusRequestTimeout || e.Status == http.StatusTooManyRequests || e.Status >= 500
}

func (e *Error) expiredSession() bool {
	return e.Status == http.StatusUnauthorized || e.Name == "ExpiredToken"
}

// Retryable reports whether err is a failed request to the PDS that might
// succeed if made again. Any other error, such as a record that can't be
// encoded as JSON, is not.
func Retryable(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Retryable()
}
