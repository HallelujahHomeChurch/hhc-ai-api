package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"log"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/google/uuid"
)

const bucket = "documents"
const maxFile = 8 << 20
const maxFiles = 16
const lifetime = 24 * time.Hour

var objectID = regexp.MustCompile("^[A-Za-z0-9_-]{43}\\.(txt|md|csv|png|jpe?g|docx|xlsx|pptx|pdf)$")

type object struct {
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
}
type fileStore interface {
	list(context.Context, string) ([]object, error)
	put(context.Context, string, []byte) error
	get(context.Context, string) ([]byte, error)
	remove(context.Context, string) error
}
type blobStore struct{ client *azblob.Client }

var ownerPrefix = regexp.MustCompile("^[a-f0-9]{64}$")

// Expiration is enforced on every read, including during cleanup outages.
// Sweep inactive accounts too. Blob lifecycle remains the fallback if the
// replica is down. Never log identifiers, object names or storage errors.
func (s blobStore) cleanup(ctx context.Context) {
	tick := time.NewTicker(5 * time.Minute)
	defer tick.Stop()
	for {
		batch, cancel := context.WithTimeout(ctx, 4*time.Minute)
		_, err := s.list(batch, "")
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Print("document expiration sweep incomplete")
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s blobStore) list(ctx context.Context, prefix string) ([]object, error) {
	var incomplete error
	items := []object{}
	pager := s.client.NewListBlobsFlatPager(bucket, &azblob.ListBlobsFlatOptions{Prefix: &prefix})
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, v := range page.Segment.BlobItems {
			if v.Name == nil || v.Properties == nil || v.Properties.CreationTime == nil || !strings.HasPrefix(*v.Name, prefix) {
				incomplete = ErrUnavailable
				continue
			}
			owner, key, ok := strings.Cut(*v.Name, "/")
			if !ok || !ownerPrefix.MatchString(owner) || !objectID.MatchString(key) {
				if prefix == "" {
					// This object was not written by the document service.
					continue
				}
				return nil, ErrUnavailable
			}
			if time.Since(*v.Properties.CreationTime) >= lifetime {
				if err := s.remove(ctx, *v.Name); err != nil {
					incomplete = err
				}
				continue
			}
			if prefix != "" {
				items = append(items, object{key, *v.Properties.CreationTime})
			}
		}
	}
	return items, incomplete
}
func (s blobStore) put(ctx context.Context, key string, data []byte) error {
	anyTag := azcore.ETag("*")
	_, err := s.client.UploadBuffer(ctx, bucket, key, data, &azblob.UploadBufferOptions{AccessConditions: &blob.AccessConditions{ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfNoneMatch: &anyTag}}})
	return err
}
func (s blobStore) get(ctx context.Context, key string) ([]byte, error) {
	r, e := s.client.DownloadStream(ctx, bucket, key, nil)
	if e != nil {
		return nil, e
	}
	defer r.Body.Close()
	data, err := io.ReadAll(io.LimitReader(r.Body, maxFile+64))
	if err != nil || r.CreationTime == nil || time.Since(*r.CreationTime) >= lifetime {
		return nil, ErrUnavailable
	}
	return data, nil
}
func (s blobStore) remove(ctx context.Context, key string) error {
	_, e := s.client.DeleteBlob(ctx, bucket, key, nil)
	if bloberror.HasCode(e, bloberror.BlobNotFound) {
		return nil // Racing a sweep or a user deletion.
	}
	return e
}

// Separate the object namespace and data key even across accounts that share
// the same WebUI role. Neither the e-mail nor the original filename goes to Blob.
func (d *desk) key(user, domain string) []byte {
	h := hmac.New(sha256.New, d.master)
	h.Write([]byte(domain + "\x00" + user))
	return h.Sum(nil)
}
func (d *desk) prefix(user string) string { return hex.EncodeToString(d.key(user, "prefix")) + "/" }
func (d *desk) aead(user string) cipher.AEAD {
	block, _ := aes.NewCipher(d.key(user, "file"))
	a, _ := cipher.NewGCMWithRandomNonce(block)
	return a
}
func (d *desk) save(ctx context.Context, user, kind string, data []byte, active func() bool) (object, error) {
	id := opaque() + "." + kind
	if !objectID.MatchString(id) || len(data) == 0 || len(data) > maxFile {
		return object{}, ErrUnavailable
	}
	d.writes.Lock()
	defer d.writes.Unlock()
	items, e := d.store.list(ctx, d.prefix(user))
	if e != nil || len(items) >= maxFiles {
		return object{}, ErrUnavailable
	}
	encrypted := d.aead(user).Seal(nil, nil, data, []byte(id))
	if !active() {
		return object{}, ErrUnavailable
	}
	return object{id, time.Now().UTC()}, d.store.put(ctx, d.prefix(user)+id, encrypted)
}
func (d *desk) load(ctx context.Context, user, id string) ([]byte, error) {
	if !objectID.MatchString(id) {
		return nil, ErrUnavailable
	}
	raw, e := d.store.get(ctx, d.prefix(user)+id)
	if e != nil {
		return nil, e
	}
	plain, e := d.aead(user).Open(nil, nil, raw, []byte(id))
	if e != nil || len(plain) > maxFile {
		return nil, ErrUnavailable
	}
	return plain, nil
}

func storage() (blobStore, []byte, error) {
	account := os.Getenv("DOCUMENT_STORAGE")
	id, e := uuid.Parse(os.Getenv("AZURE_CLIENT_ID"))
	secret, err := base64.StdEncoding.DecodeString(os.Getenv("DOCUMENT_DATA_KEY"))
	if e != nil || id == uuid.Nil || err != nil || len(secret) != 32 || !regexp.MustCompile("^[a-z0-9]{3,24}$").MatchString(account) {
		return blobStore{}, nil, ErrUnavailable
	}
	cred, e := azidentity.NewManagedIdentityCredential(&azidentity.ManagedIdentityCredentialOptions{ID: azidentity.ClientID(id.String())})
	if e != nil {
		return blobStore{}, nil, e
	}
	client, e := azblob.NewClient("https://"+account+".blob.core.windows.net/", cred, nil)
	return blobStore{client}, secret, e
}
