package main

import (
	"context"
	"io"
	"regexp"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
)

// documents/ expires after one day. Never place job state under its lifecycle.
const workerBucket = "ai-worker-state"
const workerKey = "workers/v1/laptop-audio.json"
const maxWorkerState = 512 << 10

type workerStore interface {
	load(context.Context) ([]byte, string, error)
	save(context.Context, []byte, string) error
}

type workerBlob struct{ client *azblob.Client }

func newWorkerStore(s blobStore) workerStore { return workerBlob{s.client} }

// Only a single strong, quoted Azure ETag can authorize replacement.
var workerETag = regexp.MustCompile(`^"[!#-~]{1,128}"$`)

func (s workerBlob) load(ctx context.Context) ([]byte, string, error) {
	r, err := s.client.DownloadStream(ctx, workerBucket, workerKey, nil)
	if bloberror.HasCode(err, bloberror.BlobNotFound) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", ErrUnavailable
	}
	defer r.Body.Close()
	if r.ETag == nil || !workerETag.MatchString(string(*r.ETag)) {
		return nil, "", ErrUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxWorkerState+1))
	if err != nil || len(raw) == 0 || len(raw) > maxWorkerState {
		return nil, "", ErrUnavailable
	}
	return raw, string(*r.ETag), nil
}

func (s workerBlob) save(ctx context.Context, raw []byte, etag string) error {
	if len(raw) == 0 || len(raw) > maxWorkerState {
		return ErrUnavailable
	}
	var cond blob.ModifiedAccessConditions
	if etag == "" {
		tag := azcore.ETag("*")
		cond.IfNoneMatch = &tag
	} else {
		if !workerETag.MatchString(etag) {
			return ErrUnavailable
		}
		tag := azcore.ETag(etag)
		cond.IfMatch = &tag
	}
	_, err := s.client.UploadBuffer(ctx, workerBucket, workerKey, raw, &azblob.UploadBufferOptions{
		AccessConditions: &blob.AccessConditions{ModifiedAccessConditions: &cond},
	})
	if err != nil {
		return ErrUnavailable
	}
	return nil
}
