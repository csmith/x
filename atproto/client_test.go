package atproto

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testHandle   = "alice.example.com"
	testDID      = "did:plc:alice"
	testPassword = "app-password"
)

// fakePDS is an in-memory PDS holding one account's repo.
type fakePDS struct {
	*httptest.Server

	mu        sync.Mutex
	records   map[string]map[string]json.RawMessage
	access    map[string]bool
	refresh   map[string]bool
	tokens    int
	cids      int
	pageSize  int
	failWith  []int
	logins    int
	refreshes int
	lists     int
	blobs     []fakeBlob
}

type fakeBlob struct {
	mimeType string
	data     []byte
}

func newFakePDS(t *testing.T) *fakePDS {
	f := &fakePDS{
		records:  map[string]map[string]json.RawMessage{},
		access:   map[string]bool{},
		refresh:  map[string]bool{},
		pageSize: 100,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /xrpc/com.atproto.server.createSession", f.createSession)
	mux.HandleFunc("POST /xrpc/com.atproto.server.refreshSession", f.refreshSession)
	mux.HandleFunc("POST /xrpc/com.atproto.repo.putRecord", f.authed(f.putRecord))
	mux.HandleFunc("GET /xrpc/com.atproto.repo.getRecord", f.authed(f.getRecord))
	mux.HandleFunc("POST /xrpc/com.atproto.repo.deleteRecord", f.authed(f.deleteRecord))
	mux.HandleFunc("GET /xrpc/com.atproto.repo.listRecords", f.authed(f.listRecords))
	mux.HandleFunc("POST /xrpc/com.atproto.repo.uploadBlob", f.authed(f.uploadBlob))
	f.Server = httptest.NewServer(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				f.mu.Lock()
				defer f.mu.Unlock()
				if len(f.failWith) > 0 {
					status := f.failWith[0]
					f.failWith = f.failWith[1:]
					xrpcError(w, status, "Failing", "told to fail")
					return
				}
				mux.ServeHTTP(w, r)
			},
		),
	)
	t.Cleanup(f.Close)
	return f
}

func (f *fakePDS) newSession(w http.ResponseWriter) {
	f.tokens++
	access, refresh := fmt.Sprintf("access-%d", f.tokens), fmt.Sprintf("refresh-%d", f.tokens)
	f.access[access] = true
	f.refresh[refresh] = true
	writeJSON(w, map[string]string{"did": testDID, "handle": testHandle, "accessJwt": access, "refreshJwt": refresh})
}

func (f *fakePDS) createSession(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Identifier string `json:"identifier"`
		Password   string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		xrpcError(w, http.StatusBadRequest, "InvalidRequest", err.Error())
		return
	}
	if (in.Identifier != testHandle && in.Identifier != testDID) || in.Password != testPassword {
		xrpcError(w, http.StatusUnauthorized, "AuthenticationRequired", "Invalid identifier or password")
		return
	}
	f.logins++
	f.newSession(w)
}

func (f *fakePDS) refreshSession(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !f.refresh[token] {
		xrpcError(w, http.StatusBadRequest, "ExpiredToken", "Token has expired")
		return
	}
	delete(f.refresh, token)
	f.refreshes++
	f.newSession(w)
}

func (f *fakePDS) authed(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !f.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")] {
			xrpcError(w, http.StatusBadRequest, "ExpiredToken", "Token has expired")
			return
		}
		h(w, r)
	}
}

func (f *fakePDS) putRecord(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Repo       string          `json:"repo"`
		Collection string          `json:"collection"`
		RKey       string          `json:"rkey"`
		Record     json.RawMessage `json:"record"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Repo != testDID {
		xrpcError(w, http.StatusBadRequest, "InvalidRequest", "bad request")
		return
	}
	if f.records[in.Collection] == nil {
		f.records[in.Collection] = map[string]json.RawMessage{}
	}
	f.records[in.Collection][in.RKey] = in.Record
	f.cids++
	writeJSON(w, Ref{URI: f.uri(in.Collection, in.RKey), CID: fmt.Sprintf("cid-%d", f.cids)})
}

func (f *fakePDS) getRecord(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	value, ok := f.records[q.Get("collection")][q.Get("rkey")]
	if q.Get("repo") != testDID || !ok {
		xrpcError(w, http.StatusBadRequest, "RecordNotFound", "Could not locate record")
		return
	}
	writeJSON(w, map[string]any{"uri": f.uri(q.Get("collection"), q.Get("rkey")), "cid": "cid-got", "value": value})
}

func (f *fakePDS) deleteRecord(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Collection string `json:"collection"`
		RKey       string `json:"rkey"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		xrpcError(w, http.StatusBadRequest, "InvalidRequest", err.Error())
		return
	}
	delete(f.records[in.Collection], in.RKey)
	writeJSON(w, map[string]any{})
}

func (f *fakePDS) listRecords(w http.ResponseWriter, r *http.Request) {
	f.lists++
	q := r.URL.Query()
	collection := q.Get("collection")
	keys := slices.Sorted(func(yield func(string) bool) {
		for k := range f.records[collection] {
			if k > q.Get("cursor") && !yield(k) {
				return
			}
		}
	})
	var out struct {
		Cursor  string           `json:"cursor,omitempty"`
		Records []map[string]any `json:"records"`
	}
	out.Records = []map[string]any{}
	for _, k := range keys[:min(len(keys), f.pageSize)] {
		out.Records = append(
			out.Records,
			map[string]any{"uri": f.uri(collection, k), "cid": "cid-" + k, "value": f.records[collection][k]},
		)
		out.Cursor = k
	}
	writeJSON(w, out)
}

func (f *fakePDS) uploadBlob(w http.ResponseWriter, r *http.Request) {
	data, _ := io.ReadAll(r.Body)
	f.blobs = append(f.blobs, fakeBlob{mimeType: r.Header.Get("Content-Type"), data: data})
	writeJSON(
		w,
		map[string]any{
			"blob": map[string]any{
				"$type":    "blob",
				"ref":      map[string]string{"$link": "bafyblob"},
				"mimeType": r.Header.Get("Content-Type"),
				"size":     len(data),
			},
		},
	)
}

func (f *fakePDS) uri(collection, key string) string {
	return "at://" + testDID + "/" + collection + "/" + key
}

func (f *fakePDS) set(fn func(f *fakePDS)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// expire makes the PDS refuse every access token it has given out, and
// optionally every refresh token too.
func (f *fakePDS) expire(refresh bool) {
	f.set(func(f *fakePDS) {
		clear(f.access)
		if refresh {
			clear(f.refresh)
		}
	})
}

func xrpcError(w http.ResponseWriter, status int, name, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(map[string]string{"error": name, "message": message}); err != nil {
		panic(err)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		panic(err)
	}
}

func login(t *testing.T, f *fakePDS) *Client {
	c, err := Login(t.Context(), f.URL+"/", testHandle, testPassword)
	require.NoError(t, err)
	return c
}

func TestLogin(t *testing.T) {
	f := newFakePDS(t)

	for _, identifier := range []string{testHandle, testDID} {
		c, err := Login(t.Context(), f.URL, identifier, testPassword)
		require.NoError(t, err)
		assert.Equal(t, testDID, c.DID())
	}
}

func TestLogin_refused(t *testing.T) {
	f := newFakePDS(t)

	_, err := Login(t.Context(), f.URL, testHandle, "wrong")
	require.Error(t, err)
	assert.False(t, Retryable(err))
	var xe *Error
	require.ErrorAs(t, err, &xe)
	assert.Equal(t, http.StatusUnauthorized, xe.Status)
	assert.Equal(t, "AuthenticationRequired", xe.Name)
}

func TestLogin_unreachable(t *testing.T) {
	f := newFakePDS(t)
	f.Close()

	_, err := Login(t.Context(), f.URL, testHandle, testPassword)
	require.Error(t, err)
	assert.True(t, Retryable(err))
}

func TestSession_refreshedWhenExpired(t *testing.T) {
	f := newFakePDS(t)
	c := login(t, f)

	f.expire(false)
	_, err := c.PutRecord(t.Context(), "com.example.thing", "one", map[string]string{"a": "b"})
	require.NoError(t, err)

	f.set(func(f *fakePDS) {
		assert.Equal(t, 1, f.logins)
		assert.Equal(t, 1, f.refreshes)
		assert.Contains(t, f.records["com.example.thing"], "one")
	})
}

func TestSession_loginAgainWhenRefreshExpired(t *testing.T) {
	f := newFakePDS(t)
	c := login(t, f)

	f.expire(true)
	_, err := c.PutRecord(t.Context(), "com.example.thing", "one", map[string]string{"a": "b"})
	require.NoError(t, err)

	f.set(func(f *fakePDS) {
		assert.Equal(t, 2, f.logins)
		assert.Equal(t, 0, f.refreshes)
	})
}

func TestSession_renewedOnceForConcurrentRequests(t *testing.T) {
	f := newFakePDS(t)
	c := login(t, f)

	f.expire(false)
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			_, err := c.PutRecord(t.Context(), "com.example.thing", strconv.Itoa(i), map[string]string{})
			assert.NoError(t, err)
		})
	}
	wg.Wait()

	f.set(func(f *fakePDS) {
		assert.Equal(t, 1, f.logins)
		assert.Equal(t, 1, f.refreshes)
		assert.Len(t, f.records["com.example.thing"], 10)
	})
}

func TestSession_passwordChanged(t *testing.T) {
	f := newFakePDS(t)
	c, err := Login(t.Context(), f.URL, testHandle, testPassword)
	require.NoError(t, err)
	c.password = "revoked"

	f.expire(true)
	_, err = c.PutRecord(t.Context(), "com.example.thing", "one", map[string]string{})
	require.Error(t, err)
	assert.False(t, Retryable(err))
}

func TestErrors(t *testing.T) {
	tests := []struct {
		status    int
		retryable bool
	}{
		{http.StatusBadRequest, false},
		{http.StatusForbidden, false},
		{http.StatusRequestTimeout, true},
		{http.StatusTooManyRequests, true},
		{http.StatusInternalServerError, true},
		{http.StatusBadGateway, true},
		{http.StatusServiceUnavailable, true},
	}
	for _, tt := range tests {
		t.Run(strconv.Itoa(tt.status), func(t *testing.T) {
			f := newFakePDS(t)
			c := login(t, f)
			f.set(func(f *fakePDS) { f.failWith = []int{tt.status} })

			_, err := c.PutRecord(t.Context(), "com.example.thing", "one", map[string]string{})
			require.Error(t, err)
			assert.Equal(t, tt.retryable, Retryable(err))
			var xe *Error
			require.ErrorAs(t, err, &xe)
			assert.Equal(t, "com.atproto.repo.putRecord", xe.Method)
			assert.Equal(t, tt.status, xe.Status)
			assert.Equal(t, "Failing", xe.Name)
			assert.Equal(t, "told to fail", xe.Message)
		})
	}
}

func TestErrors_cancelled(t *testing.T) {
	c := login(t, newFakePDS(t))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := c.PutRecord(ctx, "com.example.thing", "one", map[string]string{})
	require.ErrorIs(t, err, context.Canceled)
	assert.False(t, Retryable(err))
}

func TestErrors_unencodableRecord(t *testing.T) {
	_, err := login(t, newFakePDS(t)).PutRecord(
		t.Context(),
		"com.example.thing",
		"one",
		map[string]any{"f": func() {}},
	)
	require.Error(t, err)
	assert.False(t, Retryable(err))
}
