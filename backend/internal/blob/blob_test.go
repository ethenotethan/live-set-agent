package blob

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeS3 keeps objects in memory and speaks just enough of the S3 protocol for a put and a get.
func fakeS3(t *testing.T) *httptest.Server {
	var mu sync.Mutex
	objects := map[string][]byte{}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256") {
			t.Errorf("unsigned request: %s %s", r.Method, r.URL.Path)
		}
		switch r.Method {
		case http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			if strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
				body = unchunk(body) // over plain HTTP the client signs the body in chunks
			}
			objects[r.URL.Path] = body
			w.Header().Set("ETag", `"abc"`)
		case http.MethodGet, http.MethodHead:
			data, ok := objects[r.URL.Path]
			if !ok {
				http.Error(w, `<Error><Code>NoSuchKey</Code></Error>`, http.StatusNotFound)
				return
			}
			w.Header().Set("ETag", `"abc"`)
			w.Header().Set("Content-Type", "audio/mpeg")
			http.ServeContent(w, r, "", time.Unix(1700000000, 0), bytes.NewReader(data))
		}
	}))
}

// unchunk strips S3's signed-chunk framing: "<hex size>;chunk-signature=...\r\n<data>\r\n", repeated.
func unchunk(framed []byte) (data []byte) {
	for len(framed) > 0 {
		header, rest, found := bytes.Cut(framed, []byte("\r\n"))
		if !found {
			break
		}
		size, err := strconv.ParseInt(strings.SplitN(string(header), ";", 2)[0], 16, 64)
		if err != nil || size == 0 || int(size) > len(rest) {
			break
		}
		data = append(data, rest[:size]...)
		framed = bytes.TrimPrefix(rest[size:], []byte("\r\n"))
	}
	return data
}

func TestStoresPutAndServeWithRanges(t *testing.T) {
	s3 := fakeS3(t)
	defer s3.Close()
	inBucket, err := Open(Settings{Endpoint: s3.URL, Bucket: "tracks", AccessKey: "id", SecretKey: "secret", Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	onDisk, err := Open(Settings{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range []Store{onDisk, inBucket} {
		if err := store.Put(context.Background(), "a.mp3", []byte("0123456789"), "audio/mpeg"); err != nil {
			t.Fatalf("%s put: %v", store.Name(), err)
		}
		if back, err := store.Get(context.Background(), "a.mp3"); err != nil || string(back) != "0123456789" {
			t.Errorf("%s get: %q %v", store.Name(), back, err)
		}
		for ask, want := range map[string]string{"": "0123456789", "bytes=2-5": "2345"} {
			request := httptest.NewRequest("GET", "/", nil)
			if ask != "" {
				request.Header.Set("Range", ask)
			}
			answer := httptest.NewRecorder()
			store.Serve(answer, request, "a.mp3")
			if answer.Body.String() != want {
				t.Errorf("%s range %q: got %q (status %d)", store.Name(), ask, answer.Body.String(), answer.Code)
			}
		}
		missing := httptest.NewRecorder()
		store.Serve(missing, httptest.NewRequest("GET", "/", nil), "nope.mp3")
		if missing.Code != http.StatusNotFound {
			t.Errorf("%s missing file: status %d", store.Name(), missing.Code)
		}
	}
	if _, err := Open(Settings{Bucket: "tracks"}); err == nil {
		t.Error("a bucket with no endpoint or keys should be refused")
	}
}
