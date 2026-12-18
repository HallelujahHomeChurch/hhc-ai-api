package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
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

func (s blobStore) list(ctx context.Context, prefix string) ([]object, error) {
	items := []object{}
	pager := s.client.NewListBlobsFlatPager(bucket, &azblob.ListBlobsFlatOptions{Prefix: &prefix})
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, v := range page.Segment.BlobItems {
			if v.Name == nil || v.Properties == nil || v.Properties.CreationTime == nil || !strings.HasPrefix(*v.Name, prefix) {
				return nil, ErrUnavailable
			}
			key := strings.TrimPrefix(*v.Name, prefix)
			if !objectID.MatchString(key) {
				return nil, ErrUnavailable
			}
			if time.Since(*v.Properties.CreationTime) >= lifetime {
				if err := s.remove(ctx, *v.Name); err != nil {
					return nil, err
				}
				continue
			}
			items = append(items, object{key, *v.Properties.CreationTime})
		}
	}
	return items, nil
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
	if r.CreationTime == nil || time.Since(*r.CreationTime) >= lifetime {
		return nil, ErrUnavailable
	}
	return io.ReadAll(io.LimitReader(r.Body, maxFile+64))
}
func (s blobStore) remove(ctx context.Context, key string) error {
	_, e := s.client.DeleteBlob(ctx, bucket, key, nil)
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
	if !objectID.MatchString(id) || len(data) == 0 || len(data) > maxFile || d.scan(ctx, data) != nil {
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
	if e != nil || len(plain) > maxFile || d.scan(ctx, plain) != nil {
		return nil, ErrUnavailable
	}
	return plain, nil
}

func storage() (fileStore, []byte, error) {
	account := os.Getenv("DOCUMENT_STORAGE")
	id, e := uuid.Parse(os.Getenv("AZURE_CLIENT_ID"))
	secret, err := base64.StdEncoding.DecodeString(os.Getenv("DOCUMENT_DATA_KEY"))
	if e != nil || id == uuid.Nil || err != nil || len(secret) != 32 || !regexp.MustCompile("^[a-z0-9]{3,24}$").MatchString(account) {
		return nil, nil, ErrUnavailable
	}
	cred, e := azidentity.NewManagedIdentityCredential(&azidentity.ManagedIdentityCredentialOptions{ID: azidentity.ClientID(id.String())})
	if e != nil {
		return nil, nil, e
	}
	client, e := azblob.NewClient("https://"+account+".blob.core.windows.net/", cred, nil)
	return blobStore{client}, secret, e
}

// Check the daemon's loaded daily database, not just its on-disk files.
func freshSignatures(version string, now time.Time) bool {
	parts := strings.Split(strings.TrimSuffix(version, "\x00"), "/")
	if len(parts) != 3 || !strings.HasPrefix(parts[0], "ClamAV ") || !strings.HasSuffix(version, "\x00") {
		return false
	}
	at, err := time.Parse(time.ANSIC, parts[2])
	return err == nil && !at.After(now) && now.Sub(at) < 72*time.Hour
}
func scannerReady(ctx context.Context) bool {
	conn, e := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", "127.0.0.1:3310")
	if e != nil {
		return false
	}
	defer conn.Close()
	if conn.SetDeadline(time.Now().Add(3*time.Second)) != nil {
		return false
	}
	if _, e = io.WriteString(conn, "zVERSION\x00"); e != nil {
		return false
	}
	data, e := io.ReadAll(io.LimitReader(conn, 180))
	return e == nil && freshSignatures(string(data), time.Now())
}

// Only clamd's exact clean result admits bytes. Never record verdict strings.
func scanFile(ctx context.Context, data []byte) error {
	if !scannerReady(ctx) {
		return ErrUnavailable
	}
	conn, e := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", "127.0.0.1:3310")
	if e != nil {
		return e
	}
	defer conn.Close()
	if e = conn.SetDeadline(time.Now().Add(12 * time.Second)); e != nil {
		return e
	}
	return scanStream(conn, data)
}
func scanStream(conn io.ReadWriter, data []byte) error {
	var msg bytes.Buffer
	msg.WriteString("zINSTREAM\x00")
	for len(data) > 0 {
		n := min(len(data), 65536)
		binary.Write(&msg, binary.BigEndian, uint32(n))
		msg.Write(data[:n])
		data = data[n:]
	}
	binary.Write(&msg, binary.BigEndian, uint32(0))
	if _, err := msg.WriteTo(conn); err != nil {
		return err
	}
	answer := make([]byte, 11)
	if _, err := io.ReadFull(conn, answer); err != nil || string(answer) != "stream: OK\x00" {
		return errors.New("scan refused")
	}
	return nil
}
