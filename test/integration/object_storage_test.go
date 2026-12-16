package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/aim-im/aim-tools/s3"
	"github.com/aim-im/aim-tools/s3/s3std"
)

func newObjectStorageClient(t *testing.T) (*s3std.Client, string) {
	t.Helper()
	endpoint := requireEnv(t, "AIM_S3_ENDPOINT")
	accessKey := requireEnv(t, "AIM_S3_ACCESS_KEY")
	secretKey := requireEnv(t, "AIM_S3_SECRET_KEY")
	bucket := requireEnv(t, "AIM_S3_BUCKET")

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	client, err := s3std.New(ctx, nil, s3std.Config{
		Endpoint:        endpoint,
		SignEndpoint:    endpoint,
		Region:          "us-east-1",
		Bucket:          bucket,
		AccessKeyID:     accessKey,
		SecretAccessKey: secretKey,
		ForcePathStyle:  true,
	})
	if err != nil {
		t.Fatalf("create object storage client: %v", err)
	}
	return client, bucket
}

func randomKey(prefix string) string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	}
	return fmt.Sprintf("%s-%x", prefix, b)
}

func httpPut(t *testing.T, rawURL string, header http.Header, body []byte) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, rawURL, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("new put request: %v", err)
	}
	for key, values := range header {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		t.Fatalf("put object: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(resp.Body)
		t.Fatalf("put object status=%d body=%s", resp.StatusCode, data)
	}
	return resp
}

func httpGet(t *testing.T, rawURL string) ([]byte, string) {
	t.Helper()
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Get(rawURL)
	if err != nil {
		t.Fatalf("get object: %v", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read object: %v", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		t.Fatalf("get object status=%d body=%s", resp.StatusCode, data)
	}
	return data, resp.Header.Get("Content-Type")
}

// TestObjectStoragePresignedRoundTrip verifies standard S3 put/get/stat/delete
// through presigned URLs and covers the file upload path used by clients.
func TestObjectStoragePresignedRoundTrip(t *testing.T) {
	client, _ := newObjectStorageClient(t)
	ctx := context.Background()
	key := randomKey("checks/roundtrip")
	content := []byte("aim-object-storage-roundtrip")

	put, err := client.PresignedPutObject(ctx, key, 10*time.Minute, &s3.PutOption{ContentType: "text/plain"})
	if err != nil {
		t.Fatalf("presign put: %v", err)
	}
	httpPut(t, put.URL, put.Header, content)

	info, err := client.StatObject(ctx, key)
	if err != nil {
		t.Fatalf("stat object: %v", err)
	}
	if info.Size != int64(len(content)) {
		t.Fatalf("stat size=%d want=%d", info.Size, len(content))
	}
	if info.ETag == "" {
		t.Fatal("stat etag is empty")
	}

	rawURL, err := client.AccessURL(ctx, key, 10*time.Minute, nil)
	if err != nil {
		t.Fatalf("access url: %v", err)
	}
	got, contentType := httpGet(t, rawURL)
	if !bytes.Equal(got, content) {
		t.Fatalf("content mismatch: %q", got)
	}
	if contentType != "text/plain" {
		t.Fatalf("content type=%q want=text/plain", contentType)
	}

	if err := client.DeleteObject(ctx, key); err != nil {
		t.Fatalf("delete object: %v", err)
	}
	if _, err := client.StatObject(ctx, key); err != nil && !client.IsNotFound(err) {
		t.Fatalf("stat deleted object: %v", err)
	}
}

func uploadMultipart(t *testing.T, size int64, parts int) {
	t.Helper()
	client, _ := newObjectStorageClient(t)
	ctx := context.Background()
	key := randomKey("checks/multipart")

	init, err := client.InitiateMultipartUpload(ctx, key, &s3.PutOption{ContentType: "application/octet-stream"})
	if err != nil {
		t.Fatalf("init multipart: %v", err)
	}
	partSize := size / int64(parts)
	completed := make([]s3.Part, 0, parts)
	for i := 1; i <= parts; i++ {
		body := bytes.Repeat([]byte{byte(i)}, int(partSize))
		sign, err := client.AuthSign(ctx, init.UploadID, key, 10*time.Minute, []int{i})
		if err != nil {
			t.Fatalf("sign part %d: %v", i, err)
		}
		if len(sign.Parts) != 1 {
			t.Fatalf("sign part %d: got %d parts", i, len(sign.Parts))
		}
		part := sign.Parts[0]
		base := part.URL
		if base == "" {
			base = sign.URL
		}
		u, err := url.Parse(base)
		if err != nil {
			t.Fatalf("parse part url: %v", err)
		}
		q := u.Query()
		for k, values := range part.Query {
			for _, value := range values {
				q.Add(k, value)
			}
		}
		u.RawQuery = q.Encode()
		resp := httpPut(t, u.String(), part.Header, body)
		etag := resp.Header.Get("ETag")
		if etag == "" {
			t.Fatalf("part %d has no etag", i)
		}
		completed = append(completed, s3.Part{PartNumber: i, ETag: etag})
	}

	list, err := client.ListUploadedParts(ctx, init.UploadID, key, 0, 1000)
	if err != nil {
		t.Fatalf("list parts: %v", err)
	}
	if len(list.UploadedParts) != parts {
		t.Fatalf("uploaded parts=%d want=%d", len(list.UploadedParts), parts)
	}

	result, err := client.CompleteMultipartUpload(ctx, init.UploadID, key, completed)
	if err != nil {
		t.Fatalf("complete multipart: %v", err)
	}
	if result.ETag == "" {
		t.Fatal("complete etag is empty")
	}
	info, err := client.StatObject(ctx, key)
	if err != nil {
		t.Fatalf("stat multipart object: %v", err)
	}
	if info.Size != size {
		t.Fatalf("multipart size=%d want=%d", info.Size, size)
	}
	if err := client.DeleteObject(ctx, key); err != nil {
		t.Fatalf("delete multipart object: %v", err)
	}
}

// TestObjectStorageMultipart covers the 5MB boundary and 100MB resumable path.
func TestObjectStorageMultipart(t *testing.T) {
	uploadMultipart(t, 5*1024*1024, 1)
	large := os.Getenv("AIM_S3_LARGE_TEST")
	if large == "" {
		large = "1"
	}
	if v, err := strconv.ParseBool(large); err == nil && v {
		uploadMultipart(t, 100*1024*1024, 20)
	}
}

// TestObjectStorageAbortMultipart verifies an interrupted upload can be aborted.
func TestObjectStorageAbortMultipart(t *testing.T) {
	client, _ := newObjectStorageClient(t)
	ctx := context.Background()
	key := randomKey("checks/abort")
	init, err := client.InitiateMultipartUpload(ctx, key, nil)
	if err != nil {
		t.Fatalf("init multipart: %v", err)
	}
	uploadID := init.UploadID
	if err := client.AbortMultipartUpload(ctx, uploadID, key); err != nil {
		t.Fatalf("abort multipart: %v", err)
	}
	if _, err := client.ListUploadedParts(ctx, uploadID, key, 0, 100); err != nil {
		// Some S3 implementations return NoSuchUpload after abort; that is success.
		if !client.IsNotFound(err) {
			t.Fatalf("list aborted upload: %v", err)
		}
	}
}

// TestObjectStorageImageThumbnail verifies the image AccessURL path.
func TestObjectStorageImageThumbnail(t *testing.T) {
	client, _ := newObjectStorageClient(t)
	ctx := context.Background()
	key := randomKey("checks/image") + ".png"
	img := image.NewRGBA(image.Rect(0, 0, 300, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 300; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 255), G: uint8(y % 255), B: 128, A: 255})
		}
	}
	buf := bytes.NewBuffer(nil)
	if err := png.Encode(buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	put, err := client.PresignedPutObject(ctx, key, 10*time.Minute, &s3.PutOption{ContentType: "image/png"})
	if err != nil {
		t.Fatalf("presign image put: %v", err)
	}
	httpPut(t, put.URL, put.Header, buf.Bytes())

	rawURL, err := client.AccessURL(ctx, key, 10*time.Minute, &s3.AccessURLOption{
		Image: &s3.Image{Width: 100, Height: 100, Format: "png"},
	})
	if err != nil {
		t.Fatalf("image access url: %v", err)
	}
	got, contentType := httpGet(t, rawURL)
	if len(got) == 0 {
		t.Fatal("thumbnail is empty")
	}
	if contentType != "image/png" {
		t.Fatalf("thumbnail content type=%q", contentType)
	}
	_ = client.DeleteObject(ctx, key)
}

// TestObjectStorageFormData verifies the presigned POST flow used by the web
// client for avatar and image uploads.
func TestObjectStorageFormData(t *testing.T) {
	client, _ := newObjectStorageClient(t)
	ctx := context.Background()
	key := randomKey("checks/formdata") + ".txt"
	content := []byte("aim-form-data-upload")
	contentType := "text/plain"

	fd, err := client.FormData(ctx, key, int64(len(content)), contentType, 10*time.Minute)
	if err != nil {
		t.Fatalf("form data: %v", err)
	}
	if fd.FormData["Content-Type"] != contentType {
		t.Fatalf("form content type=%q want=%q", fd.FormData["Content-Type"], contentType)
	}
	body := bytes.NewBuffer(nil)
	writer := multipart.NewWriter(body)
	for field, value := range fd.FormData {
		if err := writer.WriteField(field, value); err != nil {
			t.Fatalf("write field %s: %v", field, err)
		}
	}
	part, err := writer.CreateFormFile(fd.File, "upload.txt")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("write form file: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, fd.URL, body)
	if err != nil {
		t.Fatalf("new post request: %v", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		t.Fatalf("post form: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		data, _ := io.ReadAll(resp.Body)
		t.Fatalf("form post status=%d body=%s", resp.StatusCode, data)
	}

	info, err := client.StatObject(ctx, key)
	if err != nil {
		t.Fatalf("stat form object: %v", err)
	}
	if info.Size != int64(len(content)) {
		t.Fatalf("form size=%d want=%d", info.Size, len(content))
	}

	rawURL, err := client.AccessURL(ctx, key, 10*time.Minute, nil)
	if err != nil {
		t.Fatalf("form access url: %v", err)
	}
	got, _ := httpGet(t, rawURL)
	if !bytes.Equal(got, content) {
		t.Fatalf("form content mismatch: %q", got)
	}
	_ = client.DeleteObject(ctx, key)
}
