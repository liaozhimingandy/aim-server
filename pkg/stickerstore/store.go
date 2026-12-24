// Package stickerstore is a thin object-storage layer dedicated to sticker artwork.
//
// Design rules (do not relax without a review):
//   - Sticker binaries live in RustFS; AIM Server only owns metadata, authorization and
//     the object-key namespace. The API never proxies bytes as the primary path.
//   - Object keys are stable and derived from stable IDs (pack/asset/user), never from the
//     entry domain, never from a presigned URL and never from user-supplied paths.
//   - Clients only ever see `https://file.aim.alsoapp.com/aim/sticker/...` (presigned GET).
//     Internal endpoints (host.docker.internal / 10.x / container names) must never leak.
package stickerstore

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/aim-im/aim-tools/s3/s3std"
)

// BucketPrefix is the logical namespace inside the shared AIM bucket. Official artwork and
// user-owned custom stickers are isolated by prefix instead of by bucket: one bucket keeps the
// nginx /aim/ rule, SigV4 signing and the ops tooling simple.
const (
	PrefixOfficial = "sticker/official"
	PrefixCustom   = "sticker/custom"
)

// TTL policy: official packs are versioned + content-addressed-ish (sha256 in metadata), so a
// long-lived URL is safe and lets clients cache aggressively. Custom stickers are user-private
// and can be deleted, so their URLs stay short-lived.
const (
	OfficialURLTTL = 7 * 24 * time.Hour
	CustomURLTTL   = 15 * time.Minute
)

// ID segments must be single path components: no dots (a domain like file.aim.alsoapp.com must
// never be able to become part of a key), no slashes, no "..".
var (
	idPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	extPattern  = regexp.MustCompile(`^[a-z0-9]{1,5}$`)
	ErrNotFound = errors.New("sticker object not found")
)

// Config mirrors the shared S3 settings. It is intentionally a plain struct so tests and the
// ops tool can construct it without pulling the whole server config in.
type Config struct {
	Endpoint        string
	SignEndpoint    string
	Region          string
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	ForcePathStyle  bool
	PublicRead      bool
}

// Store wraps the shared S3 adapter with sticker-specific key rules.
type Store struct {
	client     *s3std.Client
	bucket     string
	publicBase string
}

// New creates the sticker store. It verifies connectivity (and the bucket) once at startup.
func New(ctx context.Context, cfg Config) (*Store, error) {
	s3cfg := s3std.Config{
		Endpoint:        cfg.Endpoint,
		SignEndpoint:    cfg.SignEndpoint,
		Region:          cfg.Region,
		Bucket:          cfg.Bucket,
		AccessKeyID:     cfg.AccessKeyID,
		SecretAccessKey: cfg.SecretAccessKey,
		SessionToken:    cfg.SessionToken,
		ForcePathStyle:  cfg.ForcePathStyle,
		PublicRead:      cfg.PublicRead,
	}
	client, err := s3std.New(ctx, nil, s3cfg)
	if err != nil {
		return nil, err
	}
	base := strings.TrimSpace(cfg.SignEndpoint)
	if base == "" {
		base = strings.TrimSpace(cfg.Endpoint)
	}
	return &Store{client: client, bucket: cfg.Bucket, publicBase: strings.TrimRight(base, "/")}, nil
}

// FromConfig adapts the server config struct.
func FromConfig(ctx context.Context, cfg Config) (*Store, error) { return New(ctx, cfg) }

func (s *Store) Bucket() string { return s.bucket }

// PublicBase is the client-facing file domain, e.g. https://file.aim.alsoapp.com.
func (s *Store) PublicBase() string { return s.publicBase }

func validID(v string) bool { return idPattern.MatchString(strings.TrimSpace(v)) }

func normalizeExt(ext, format string) (string, error) {
	e := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ext), "."))
	if e == "" {
		switch strings.ToLower(strings.TrimSpace(format)) {
		case "png":
			e = "png"
		case "gif":
			e = "gif"
		case "webp", "webp_animated":
			e = "webp"
		case "jpg", "jpeg":
			e = "jpg"
		default:
			return "", fmt.Errorf("unsupported sticker format %q", format)
		}
	}
	if e == "jpeg" {
		e = "jpg"
	}
	if !extPattern.MatchString(e) {
		return "", fmt.Errorf("invalid sticker extension %q", ext)
	}
	return e, nil
}

// KeyOfficial returns `sticker/official/<pack>/<asset>.<ext>`.
func (s *Store) KeyOfficial(packID, assetID, format string) (string, error) {
	if !validID(packID) {
		return "", fmt.Errorf("invalid pack id %q", packID)
	}
	if !validID(assetID) {
		return "", fmt.Errorf("invalid asset id %q", assetID)
	}
	ext, err := normalizeExt("", format)
	if err != nil {
		return "", err
	}
	return path.Join(PrefixOfficial, packID, assetID+"."+ext), nil
}

// KeyOfficialThumb returns `sticker/official/<pack>/<asset>.thumb.png`.
func (s *Store) KeyOfficialThumb(packID, assetID string) (string, error) {
	if !validID(packID) || !validID(assetID) {
		return "", fmt.Errorf("invalid official sticker identity")
	}
	return path.Join(PrefixOfficial, packID, assetID+".thumb.png"), nil
}

// KeyCustom returns `sticker/custom/<user>/<asset>.<ext>`.
// The user segment is the AIM user ID (an opaque identifier), never a phone number or nickname.
func (s *Store) KeyCustom(userID, assetID, format string) (string, error) {
	if !validID(userID) {
		return "", fmt.Errorf("invalid user id")
	}
	if !validID(assetID) {
		return "", fmt.Errorf("invalid asset id %q", assetID)
	}
	ext, err := normalizeExt("", format)
	if err != nil {
		return "", err
	}
	return path.Join(PrefixCustom, userID, assetID+"."+ext), nil
}

// KeyFromPublicURL maps a client-visible object URL back to a key, but only when it points at
// this store's public endpoint and inside the sticker namespace. Anything else is rejected so a
// user can never make the server sign an arbitrary object.
func (s *Store) KeyFromPublicURL(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	if u == "" {
		return "", errors.New("empty object url")
	}
	for _, base := range []string{s.publicBase} {
		if base == "" {
			continue
		}
		if !strings.HasPrefix(u, base+"/") {
			continue
		}
		rest := strings.TrimPrefix(u, base+"/")
		rest = strings.SplitN(rest, "?", 2)[0]
		rest = strings.TrimPrefix(rest, s.bucket+"/")
		if !strings.HasPrefix(rest, "sticker/") {
			return "", fmt.Errorf("object key outside sticker namespace")
		}
		return rest, nil
	}
	return "", fmt.Errorf("object url host is not the sticker file domain")
}

// Put uploads (or overwrites with identical bytes) a sticker object. Idempotent by design:
// the key is derived from stable IDs and the payload is content-validated by the caller.
func (s *Store) Put(ctx context.Context, key string, data []byte, contentType, cacheControl string) error {
	if len(data) == 0 {
		return errors.New("empty sticker payload")
	}
	if !strings.HasPrefix(key, "sticker/") {
		return fmt.Errorf("refusing to write outside sticker namespace: %s", key)
	}
	return s.client.PutObject(ctx, key, data, contentType, cacheControl)
}

// Stat returns the stored size in bytes.
func (s *Store) Stat(ctx context.Context, key string) (int64, error) {
	info, err := s.client.StatObject(ctx, key)
	if err != nil {
		if s.client.IsNotFound(err) {
			return 0, ErrNotFound
		}
		return 0, err
	}
	return info.Size, nil
}

// Exists reports whether the object is present.
func (s *Store) Exists(ctx context.Context, key string) (bool, error) {
	_, err := s.Stat(ctx, key)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Presign returns a client-accessible URL on the file domain.
func (s *Store) Presign(ctx context.Context, key string, ttl time.Duration) (string, error) {
	if !strings.HasPrefix(key, "sticker/") {
		return "", fmt.Errorf("refusing to sign outside sticker namespace: %s", key)
	}
	return s.client.AccessURL(ctx, key, ttl, nil)
}

// PublicURL is the non-signed URL shape, used only for logging/diagnostics.
func (s *Store) PublicURL(key string) string {
	if s.publicBase == "" {
		return key
	}
	return s.publicBase + "/" + s.bucket + "/" + strings.TrimPrefix(key, "/")
}

// Get reads an object's bytes (bounded), used for server-side inspection of already-uploaded
// stickers so metadata is derived from real content instead of client claims.
func (s *Store) Get(ctx context.Context, key string, maxBytes int64) ([]byte, error) {
	if !strings.HasPrefix(key, "sticker/") && !strings.HasPrefix(key, "data/") && !strings.HasPrefix(key, "u_") {
		return nil, fmt.Errorf("refusing to read outside allowed namespaces: %s", key)
	}
	return s.client.GetObject(ctx, key, maxBytes)
}

// ListPrefix returns every key under a prefix (used by consistency and prune tooling).
func (s *Store) ListPrefix(ctx context.Context, prefix string) ([]string, error) {
	if !strings.HasPrefix(prefix, "sticker/") {
		return nil, fmt.Errorf("refusing to list outside sticker namespace: %s", prefix)
	}
	return s.client.ListObjects(ctx, prefix)
}

// Delete removes an object. Callers must prove "no references" before calling.
func (s *Store) Delete(ctx context.Context, key string) error {
	if !strings.HasPrefix(key, "sticker/") {
		return fmt.Errorf("refusing to delete outside sticker namespace: %s", key)
	}
	return s.client.DeleteObject(ctx, key)
}

// ContentTypeFor maps a sticker format to a MIME type.
func ContentTypeFor(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "png":
		return "image/png"
	case "gif":
		return "image/gif"
	case "webp", "webp_animated":
		return "image/webp"
	case "jpg", "jpeg":
		return "image/jpeg"
	default:
		return "application/octet-stream"
	}
}

// CacheControlFor is the object-level cache policy: official artwork never changes under the
// same key (a pack bump changes the version and the key), custom stickers are private/short.
func CacheControlFor(official bool) string {
	if official {
		return "public, max-age=31536000, immutable"
	}
	return "private, max-age=3600"
}
