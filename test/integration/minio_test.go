package integration

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// TestMinIORealIntegration verifies bucket creation, upload, download,
// checksum integrity, stat and delete against a real MinIO server.
func TestMinIORealIntegration(t *testing.T) {
	endpoint := requireEnv(t, "AIM_MINIO_ENDPOINT")
	accessKey := requireEnv(t, "AIM_MINIO_ACCESS_KEY")
	secretKey := requireEnv(t, "AIM_MINIO_SECRET_KEY")

	secure := false
	host := endpoint
	if parsed, err := url.Parse(endpoint); err == nil && parsed.Host != "" {
		secure = parsed.Scheme == "https"
		host = parsed.Host
	}

	client, err := minio.New(host, &minio.Options{
		Creds:  credentials.NewStaticV4(accessKey, secretKey, ""),
		Secure: secure,
	})
	if err != nil {
		t.Fatalf("minio client: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	bucket := fmt.Sprintf("aim-ci-%d", time.Now().UnixNano())
	object := "checks/integrity.bin"
	content := []byte("aim-ci-minio-integrity-check")

	if err := client.MakeBucket(ctx, bucket, minio.MakeBucketOptions{}); err != nil {
		t.Fatalf("make bucket: %v", err)
	}
	defer func() {
		_ = client.RemoveObject(context.Background(), bucket, object, minio.RemoveObjectOptions{})
		_ = client.RemoveBucket(context.Background(), bucket)
	}()

	info, err := client.PutObject(ctx, bucket, object, bytes.NewReader(content), int64(len(content)), minio.PutObjectOptions{
		ContentType: "application/octet-stream",
	})
	if err != nil {
		t.Fatalf("put object: %v", err)
	}
	if info.Size != int64(len(content)) {
		t.Fatalf("put size = %d, want %d", info.Size, len(content))
	}

	reader, err := client.GetObject(ctx, bucket, object, minio.GetObjectOptions{})
	if err != nil {
		t.Fatalf("get object: %v", err)
	}
	defer reader.Close()
	got, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read object: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("content mismatch: %q", got)
	}

	stat, err := client.StatObject(ctx, bucket, object, minio.StatObjectOptions{})
	if err != nil {
		t.Fatalf("stat object: %v", err)
	}
	if stat.Size != int64(len(content)) {
		t.Fatalf("stat size = %d, want %d", stat.Size, len(content))
	}

	if err := client.RemoveObject(ctx, bucket, object, minio.RemoveObjectOptions{}); err != nil {
		t.Fatalf("remove object: %v", err)
	}
	if err := client.RemoveBucket(ctx, bucket); err != nil {
		t.Fatalf("remove bucket: %v", err)
	}
}
