// Package blob is where the audio files live: a folder on disk when running locally, or a bucket on
// any S3-compatible service (Cloudflare R2, Google Cloud Storage, AWS S3, MinIO) when hosted.
package blob

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type Store interface {
	Name() string
	Put(ctx context.Context, name string, data []byte, contentType string) error
	Get(ctx context.Context, name string) ([]byte, error)
	// Serve streams a file to the browser, honouring Range requests so playback can seek.
	Serve(w http.ResponseWriter, r *http.Request, name string)
}

type Settings struct {
	Dir       string // used when no bucket is configured
	Endpoint  string // host only, for example <account>.r2.cloudflarestorage.com or storage.googleapis.com
	Bucket    string
	AccessKey string
	SecretKey string
	Region    string
	Insecure  bool // plain HTTP, for a local MinIO
}

// Open returns the bucket store when a bucket is configured, and the disk store otherwise.
func Open(s Settings) (Store, error) {
	if s.Bucket == "" {
		return &disk{dir: s.Dir}, os.MkdirAll(s.Dir, 0o700)
	}
	if s.Endpoint == "" || s.AccessKey == "" || s.SecretKey == "" {
		return nil, errors.New("a bucket needs S3_ENDPOINT, S3_ACCESS_KEY_ID and S3_SECRET_ACCESS_KEY as well as S3_BUCKET")
	}
	endpoint := strings.TrimPrefix(strings.TrimPrefix(s.Endpoint, "https://"), "http://")
	region := s.Region
	if region == "" {
		region = "auto" // what R2 expects; other services name a real region
	}
	client, err := minio.New(endpoint, &minio.Options{Creds: credentials.NewStaticV4(s.AccessKey, s.SecretKey, ""),
		Secure: !s.Insecure, Region: region})
	if err != nil {
		return nil, err
	}
	return &bucket{client: client, bucket: s.Bucket}, nil
}

type disk struct{ dir string }

func (d *disk) Name() string { return "disk" }

func (d *disk) Put(_ context.Context, name string, data []byte, _ string) error {
	return os.WriteFile(filepath.Join(d.dir, filepath.Base(name)), data, 0o600)
}

func (d *disk) Get(_ context.Context, name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(d.dir, filepath.Base(name)))
}

func (d *disk) Serve(w http.ResponseWriter, r *http.Request, name string) {
	http.ServeFile(w, r, filepath.Join(d.dir, filepath.Base(name)))
}

type bucket struct {
	client *minio.Client
	bucket string
}

func (b *bucket) Name() string { return "bucket:" + b.bucket }

func (b *bucket) Put(ctx context.Context, name string, data []byte, contentType string) error {
	_, err := b.client.PutObject(ctx, b.bucket, name, bytes.NewReader(data), int64(len(data)), minio.PutObjectOptions{ContentType: contentType})
	return err
}

func (b *bucket) Get(ctx context.Context, name string) ([]byte, error) {
	object, err := b.client.GetObject(ctx, b.bucket, name, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	defer object.Close()
	return io.ReadAll(object)
}

func (b *bucket) Serve(w http.ResponseWriter, r *http.Request, name string) {
	object, err := b.client.GetObject(r.Context(), b.bucket, name, minio.GetObjectOptions{})
	if err != nil {
		http.Error(w, "That file is not available.", http.StatusNotFound)
		return
	}
	defer object.Close()
	info, err := object.Stat()
	if err != nil {
		http.Error(w, "That file is not available.", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", info.ContentType)
	http.ServeContent(w, r, name, info.LastModified, object)
}
