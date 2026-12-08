package atproto

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type thing struct {
	Type string `json:"$type"`
	Name string `json:"name"`
}

func TestPutRecord(t *testing.T) {
	f := newFakePDS(t)
	c := login(t, f)

	ref, err := c.PutRecord(t.Context(), "com.example.thing", "one", thing{"com.example.thing", "first"})
	require.NoError(t, err)
	assert.Equal(t, Ref{URI: "at://did:plc:alice/com.example.thing/one", CID: "cid-1"}, ref)

	ref, err = c.PutRecord(t.Context(), "com.example.thing", "one", thing{"com.example.thing", "second"})
	require.NoError(t, err)
	assert.Equal(t, "cid-2", ref.CID)

	f.set(func(f *fakePDS) {
		assert.JSONEq(t, `{"$type":"com.example.thing","name":"second"}`, string(f.records["com.example.thing"]["one"]))
	})
}

func TestGetRecord(t *testing.T) {
	f := newFakePDS(t)
	c := login(t, f)
	f.set(func(f *fakePDS) {
		f.records["com.example.thing"] = map[string]json.RawMessage{"one": json.RawMessage(`{"name":"first"}`)}
	})

	var got thing
	ref, err := c.GetRecord(t.Context(), "com.example.thing", "one", &got)
	require.NoError(t, err)
	assert.Equal(t, Ref{URI: "at://did:plc:alice/com.example.thing/one", CID: "cid-got"}, ref)
	assert.Equal(t, "first", got.Name)

	ref, err = c.GetRecord(t.Context(), "com.example.thing", "one", nil)
	require.NoError(t, err)
	assert.Equal(t, "cid-got", ref.CID)
}

func TestGetRecord_notFound(t *testing.T) {
	_, err := login(t, newFakePDS(t)).GetRecord(t.Context(), "com.example.thing", "missing", nil)
	require.ErrorIs(t, err, ErrRecordNotFound)
	assert.False(t, Retryable(err))
}

func TestDeleteRecord(t *testing.T) {
	f := newFakePDS(t)
	c := login(t, f)
	f.set(func(f *fakePDS) {
		f.records["com.example.thing"] = map[string]json.RawMessage{
			"one": json.RawMessage(`{}`),
			"two": json.RawMessage(`{}`),
		}
	})

	require.NoError(t, c.DeleteRecord(t.Context(), "com.example.thing", "one"))

	f.set(func(f *fakePDS) {
		assert.Equal(t, map[string]json.RawMessage{"two": json.RawMessage(`{}`)}, f.records["com.example.thing"])
	})
}

func TestListRecords(t *testing.T) {
	f := newFakePDS(t)
	c := login(t, f)
	f.set(func(f *fakePDS) {
		f.pageSize = 2
		f.records["com.example.thing"] = map[string]json.RawMessage{}
		for i := range 5 {
			f.records["com.example.thing"][strconv.Itoa(i)] = json.RawMessage(fmt.Sprintf(`{"name":"%d"}`, i))
		}
		f.records["com.example.other"] = map[string]json.RawMessage{"x": json.RawMessage(`{}`)}
	})

	var keys, names []string
	for r, err := range c.ListRecords(t.Context(), "com.example.thing") {
		require.NoError(t, err)
		var v thing
		require.NoError(t, json.Unmarshal(r.Value, &v))
		keys = append(keys, r.Key())
		names = append(names, v.Name)
		assert.Equal(t, "cid-"+r.Key(), r.CID)
	}
	assert.Equal(t, []string{"0", "1", "2", "3", "4"}, keys)
	assert.Equal(t, keys, names)
}

func TestListRecords_stopEarly(t *testing.T) {
	f := newFakePDS(t)
	c := login(t, f)
	f.set(func(f *fakePDS) {
		f.pageSize = 2
		f.records["com.example.thing"] = map[string]json.RawMessage{}
		for i := range 5 {
			f.records["com.example.thing"][strconv.Itoa(i)] = json.RawMessage(`{}`)
		}
	})

	var keys []string
	for r, err := range c.ListRecords(t.Context(), "com.example.thing") {
		require.NoError(t, err)
		keys = append(keys, r.Key())
		if len(keys) == 1 {
			break
		}
	}
	assert.Equal(t, []string{"0"}, keys)
	f.set(func(f *fakePDS) { assert.Equal(t, 1, f.lists) })
}

func TestListRecords_error(t *testing.T) {
	f := newFakePDS(t)
	c := login(t, f)
	f.set(func(f *fakePDS) { f.failWith = []int{503} })

	var errs []error
	for _, err := range c.ListRecords(t.Context(), "com.example.thing") {
		errs = append(errs, err)
	}
	require.Len(t, errs, 1)
	assert.True(t, Retryable(errs[0]))
}

func TestListRecords_empty(t *testing.T) {
	for r, err := range login(t, newFakePDS(t)).ListRecords(t.Context(), "com.example.thing") {
		require.NoError(t, err)
		t.Fatalf("listed %s from an empty collection", r.URI)
	}
}

func TestUploadBlob(t *testing.T) {
	f := newFakePDS(t)
	blob, err := login(t, f).UploadBlob(t.Context(), "image/png", []byte("not really a png"))
	require.NoError(t, err)
	assert.Equal(
		t,
		Blob{
			Type:     "blob",
			Ref:      Link{CID: "bafyblob"},
			MimeType: "image/png",
			Size:     16,
		},
		blob,
	)

	b, err := json.Marshal(blob)
	require.NoError(t, err)
	assert.JSONEq(t, `{"$type":"blob","ref":{"$link":"bafyblob"},"mimeType":"image/png","size":16}`, string(b))

	f.set(func(f *fakePDS) {
		assert.Equal(
			t,
			[]fakeBlob{
				{mimeType: "image/png", data: []byte("not really a png")},
			},
			f.blobs,
		)
	})
}

func TestUploadBlob_afterExpiry(t *testing.T) {
	f := newFakePDS(t)
	c := login(t, f)

	f.expire(false)
	_, err := c.UploadBlob(t.Context(), "image/png", []byte("data"))
	require.NoError(t, err)

	f.set(func(f *fakePDS) {
		assert.Equal(
			t,
			[]fakeBlob{
				{mimeType: "image/png", data: []byte("data")},
			},
			f.blobs,
		)
	})
}

func TestTID(t *testing.T) {
	assert.Equal(t, "2222222222222", TID(time.UnixMicro(0), 0))
	assert.Equal(t, "22222222223zz", TID(time.UnixMicro(1), 1023))

	when := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	assert.Equal(t, TID(when, 7), TID(when.In(time.FixedZone("x", 3600)), 7))
	assert.NotEqual(t, TID(when, 7), TID(when, 8))

	keys := make([]string, 0, 50)
	for i := range 50 {
		keys = append(keys, TID(when.Add(time.Duration(i)*time.Hour*24*400), uint(50-i)))
	}
	assert.True(t, sort.StringsAreSorted(keys))
	for _, k := range keys {
		assert.Len(t, k, 13)
		assert.Regexp(t, `^[234567abcdefghij][234567abcdefghijklmnopqrstuvwxyz]{12}$`, k)
	}
}

func TestNewTID(t *testing.T) {
	before := TID(time.Now(), 0)
	k := NewTID()
	after := TID(time.Now().Add(time.Microsecond), 0)
	assert.GreaterOrEqual(t, k, before)
	assert.Less(t, k, after)
}
