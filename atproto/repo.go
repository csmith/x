package atproto

import (
	"context"
	"encoding/json"
	"iter"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Ref identifies a version of a record. It marshals as a
// com.atproto.repo.strongRef, for records that refer to other records.
type Ref struct {
	URI string `json:"uri"`
	CID string `json:"cid"`
}

// PutRecord creates the record with the given key in the account's repo, or
// replaces it if it exists. The record is encoded as JSON, and should carry
// its own $type.
func (c *Client) PutRecord(ctx context.Context, collection, key string, record any) (Ref, error) {
	var ref Ref
	err := c.procedure(ctx,
		"com.atproto.repo.putRecord",
		struct {
			Repo       string `json:"repo"`
			Collection string `json:"collection"`
			RKey       string `json:"rkey"`
			Record     any    `json:"record"`
		}{c.DID(), collection, key, record},
		&ref,
	)
	return ref, err
}

// GetRecord gets the record with the given key from the account's repo,
// decoding its value into out unless out is nil. If there is no such record,
// the error matches [ErrRecordNotFound].
func (c *Client) GetRecord(ctx context.Context, collection, key string, out any) (Ref, error) {
	var res struct {
		Ref
		Value json.RawMessage `json:"value"`
	}
	err := c.query(ctx,
		"com.atproto.repo.getRecord",
		url.Values{
			"repo":       {c.DID()},
			"collection": {collection},
			"rkey":       {key},
		},
		&res,
	)
	if err != nil {
		return Ref{}, err
	}
	if out != nil {
		if err := json.Unmarshal(res.Value, out); err != nil {
			return Ref{}, err
		}
	}
	return res.Ref, nil
}

// DeleteRecord deletes the record with the given key from the account's repo.
// Deleting a record that doesn't exist succeeds.
func (c *Client) DeleteRecord(ctx context.Context, collection, key string) error {
	return c.procedure(ctx,
		"com.atproto.repo.deleteRecord",
		struct {
			Repo       string `json:"repo"`
			Collection string `json:"collection"`
			RKey       string `json:"rkey"`
		}{c.DID(), collection, key},
		nil,
	)
}

// Record is a record listed from a collection.
type Record struct {
	Ref
	// Value is the record itself, as JSON.
	Value json.RawMessage
}

// Key returns the record's key, the last part of its URI.
func (r Record) Key() string {
	return r.URI[strings.LastIndex(r.URI, "/")+1:]
}

// ListRecords lists every record in a collection of the account's repo, a
// page at a time. Iteration stops after the first error.
func (c *Client) ListRecords(ctx context.Context, collection string) iter.Seq2[Record, error] {
	return func(yield func(Record, error) bool) {
		query := url.Values{
			"repo":       {c.DID()},
			"collection": {collection},
			"limit":      {"100"},
		}
		for {
			var page struct {
				Cursor  string `json:"cursor"`
				Records []struct {
					Ref
					Value json.RawMessage `json:"value"`
				} `json:"records"`
			}
			if err := c.query(ctx, "com.atproto.repo.listRecords", query, &page); err != nil {
				yield(Record{}, err)
				return
			}
			for _, r := range page.Records {
				if !yield(Record{Ref: r.Ref, Value: r.Value}, nil) {
					return
				}
			}
			if page.Cursor == "" || len(page.Records) == 0 {
				return
			}
			query.Set("cursor", page.Cursor)
		}
	}
}

// Blob is an uploaded blob, as a record refers to it.
type Blob struct {
	Type     string `json:"$type"`
	Ref      Link   `json:"ref"`
	MimeType string `json:"mimeType"`
	Size     int64  `json:"size"`
}

// Link is the CID of some content, as a record refers to it.
type Link struct {
	CID string `json:"$link"`
}

// UploadBlob uploads data, such as an image, to the PDS. The blob is kept
// only if a record refers to it soon after.
func (c *Client) UploadBlob(ctx context.Context, mimeType string, data []byte) (Blob, error) {
	var res struct {
		Blob Blob `json:"blob"`
	}
	err := c.call(ctx, http.MethodPost, "com.atproto.repo.uploadBlob", nil, mimeType, data, &res)
	return res.Blob, err
}

// NewTID returns a record key for now, with a random clock ID.
func NewTID() string {
	return TID(time.Now(), rand.UintN(1024))
}

// TID returns the record key for the given time and clock ID, which must be
// below 1024. The same time and clock ID always give the same key, and keys
// sort in the order of their times.
func TID(t time.Time, clockID uint) string {
	const alphabet = "234567abcdefghijklmnopqrstuvwxyz"
	v := uint64(t.UnixMicro())&(1<<53-1)<<10 | uint64(clockID&0x3ff)
	var out [13]byte
	for i := len(out) - 1; i >= 0; i-- {
		out[i] = alphabet[v&31]
		v >>= 5
	}
	return string(out[:])
}
