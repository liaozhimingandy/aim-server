// Copyright © 2023 OpenIM. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package s3std implements the AIM object storage interface with the standard
// S3 API only. It is intentionally vendor-neutral: any S3-compatible service
// (RustFS, AWS S3, Ceph RGW, ...) can be used by changing configuration.
package s3std

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/aim-im/aim-tools/s3"
	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	aws3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const (
	minPartSize int64 = 1024 * 1024 * 5        // 5MB
	maxPartSize int64 = 1024 * 1024 * 1024 * 5 // 5GB
	maxNumSize  int64 = 10000

	maxImageWidth      = 1024
	maxImageHeight     = 1024
	maxImageSize       = 1024 * 1024 * 50
	imageThumbnailPath = "aim/thumbnail"

	successCode = http.StatusOK
)

var _ s3.Interface = (*Client)(nil)

// Config is the standard S3 connection configuration. Endpoint is used by
// server-side operations; SignEndpoint is used to generate URLs consumed by
// clients. When SignEndpoint is empty Endpoint is used for both.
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

// Client implements s3.Interface using the AWS SDK S3 client.
type Client struct {
	conf      Config
	bucket    string
	client    *aws3.Client
	sign      *aws3.Client
	presign   *aws3.PresignClient
	postSign  *aws3.PresignClient
	cache     s3.Cache
	initOnce  bool
	initError error
}

func normalizeEndpoint(endpoint string) (string, error) {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return "", errors.New("s3 endpoint is empty")
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", fmt.Errorf("parse s3 endpoint: %w", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("s3 endpoint must be an absolute URL: %s", endpoint)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

func newClient(endpoint, region string, creds aws.CredentialsProvider, forcePathStyle bool) *aws3.Client {
	cfg := aws.Config{
		Region:      region,
		Credentials: creds,
	}
	return aws3.NewFromConfig(cfg, func(o *aws3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = forcePathStyle
	})
}

// New creates a standard S3 adapter. It verifies connectivity and ensures the
// bucket exists, matching the behaviour of the previous object storage driver.
func New(ctx context.Context, cache s3.Cache, conf Config) (*Client, error) {
	endpoint, err := normalizeEndpoint(conf.Endpoint)
	if err != nil {
		return nil, err
	}
	signEndpoint := conf.SignEndpoint
	if strings.TrimSpace(signEndpoint) == "" {
		signEndpoint = endpoint
	}
	if signEndpoint, err = normalizeEndpoint(signEndpoint); err != nil {
		return nil, err
	}
	if conf.Region == "" {
		conf.Region = "us-east-1"
	}
	if conf.Bucket == "" {
		return nil, errors.New("s3 bucket is empty")
	}
	if err := validateBucketName(conf.Bucket); err != nil {
		return nil, err
	}
	if conf.AccessKeyID == "" || conf.SecretAccessKey == "" {
		return nil, errors.New("s3 access key or secret key is empty")
	}

	creds := credentials.NewStaticCredentialsProvider(conf.AccessKeyID, conf.SecretAccessKey, conf.SessionToken)
	client := newClient(endpoint, conf.Region, creds, conf.ForcePathStyle)
	signClient := client
	if signEndpoint != endpoint {
		signClient = newClient(signEndpoint, conf.Region, creds, conf.ForcePathStyle)
	}

	c := &Client{
		conf:     conf,
		bucket:   conf.Bucket,
		client:   client,
		sign:     signClient,
		presign:  aws3.NewPresignClient(signClient),
		postSign: aws3.NewPresignClient(signClient),
		cache:    cache,
	}
	if err := c.ensureBucket(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// validateBucketName 保证对象存储与"项目"绑定，而不是与"入口域名"绑定。
//
// 反例（必须在启动期直接失败，而不是运行期悄悄建出一堆域名桶）：
//
//	bucket = "file.aim.alsoapp.com"   域名被当成桶名
//	bucket = "https://file.aim..."    URL 被当成桶名
//	bucket = "aim/data"               路径被当成桶名
//
// 对象存储只在内部网络被访问，客户端拿到的永远是通过 Nginx 文件域下发的
// 预签名 URL；域名怎么换都不应影响桶的命名。
func validateBucketName(bucket string) error {
	name := strings.TrimSpace(bucket)
	if name == "" {
		return errors.New("s3 bucket is empty")
	}
	if strings.Contains(name, "://") || strings.ContainsAny(name, "./:\\") {
		return fmt.Errorf("s3 bucket %q 不合法：桶名必须是与项目绑定的稳定标识（例如 aim），不允许使用域名、URL 或路径", bucket)
	}
	if name != strings.ToLower(name) {
		return fmt.Errorf("s3 bucket %q 不合法：桶名必须为小写（例如 aim）", bucket)
	}
	return nil
}

func (c *Client) ensureBucket(ctx context.Context) error {
	_, err := c.client.HeadBucket(ctx, &aws3.HeadBucketInput{Bucket: aws.String(c.bucket)})
	if err == nil {
		return nil
	}
	if !c.IsNotFound(err) {
		return fmt.Errorf("head bucket %q: %w", c.bucket, err)
	}
	if _, err = c.client.CreateBucket(ctx, &aws3.CreateBucketInput{Bucket: aws.String(c.bucket)}); err != nil {
		return fmt.Errorf("create bucket %q: %w", c.bucket, err)
	}
	return nil
}

// Engine returns the stable object-storage engine name persisted with objects.
func (c *Client) Engine() string {
	return "s3"
}

func (c *Client) PartLimit() (*s3.PartLimit, error) {
	return &s3.PartLimit{
		MinPartSize: minPartSize,
		MaxPartSize: maxPartSize,
		MaxNumSize:  maxNumSize,
	}, nil
}

func (c *Client) formatETag(etag string) string {
	return strings.Trim(etag, `"`)
}

func (c *Client) PartSize(ctx context.Context, size int64) (int64, error) {
	if size <= 0 {
		return 0, errors.New("size must be greater than 0")
	}
	if size > maxPartSize*maxNumSize {
		return 0, fmt.Errorf("s3 object size must be less than the maximum allowed limit")
	}
	if size <= minPartSize*maxNumSize {
		return minPartSize, nil
	}
	partSize := size / maxNumSize
	if size%maxNumSize != 0 {
		partSize++
	}
	return partSize, nil
}

func (c *Client) IsNotFound(err error) bool {
	var respErr *awshttp.ResponseError
	if errors.As(err, &respErr) && respErr.Response != nil && respErr.Response.StatusCode == http.StatusNotFound {
		return true
	}
	var apiErr interface{ ErrorCode() string }
	if errors.As(err, &apiErr) {
		code := apiErr.ErrorCode()
		return code == "NoSuchKey" || code == "NotFound" || code == "NoSuchBucket"
	}
	return false
}

func (c *Client) PresignedPutObject(ctx context.Context, name string, expire time.Duration, opt *s3.PutOption) (*s3.PresignedPutResult, error) {
	params := &aws3.PutObjectInput{Bucket: aws.String(c.bucket), Key: aws.String(name)}
	if opt != nil && opt.ContentType != "" {
		params.ContentType = aws.String(opt.ContentType)
	}
	res, err := c.presign.PresignPutObject(ctx, params, aws3.WithPresignExpires(expire))
	if err != nil {
		return nil, err
	}
	return &s3.PresignedPutResult{URL: res.URL, Header: res.SignedHeader}, nil
}

func (c *Client) DeleteObject(ctx context.Context, name string) error {
	info, err := c.client.HeadObject(ctx, &aws3.HeadObjectInput{Bucket: aws.String(c.bucket), Key: aws.String(name)})
	if err != nil {
		if c.IsNotFound(err) {
			return nil
		}
		return err
	}
	if info.ContentLength != nil {
		c.delObjectImageInfoKey(ctx, name, *info.ContentLength)
	}
	_, err = c.client.DeleteObject(ctx, &aws3.DeleteObjectInput{Bucket: aws.String(c.bucket), Key: aws.String(name)})
	return err
}

func (c *Client) CopyObject(ctx context.Context, src string, dst string) (*s3.CopyObjectInfo, error) {
	res, err := c.client.CopyObject(ctx, &aws3.CopyObjectInput{
		Bucket:     aws.String(c.bucket),
		CopySource: aws.String(c.bucket + "/" + src),
		Key:        aws.String(dst),
	})
	if err != nil {
		return nil, err
	}
	if res.CopyObjectResult == nil || res.CopyObjectResult.ETag == nil || *res.CopyObjectResult.ETag == "" {
		return nil, errors.New("CopyObject etag is nil")
	}
	return &s3.CopyObjectInfo{
		Key:  dst,
		ETag: c.formatETag(*res.CopyObjectResult.ETag),
	}, nil
}

func (c *Client) StatObject(ctx context.Context, name string) (*s3.ObjectInfo, error) {
	res, err := c.client.HeadObject(ctx, &aws3.HeadObjectInput{Bucket: aws.String(c.bucket), Key: aws.String(name)})
	if err != nil {
		return nil, err
	}
	if res.ETag == nil || *res.ETag == "" {
		return nil, errors.New("HeadObject etag is nil")
	}
	if res.ContentLength == nil {
		return nil, errors.New("HeadObject object size is nil")
	}
	info := &s3.ObjectInfo{
		ETag: c.formatETag(*res.ETag),
		Key:  name,
		Size: *res.ContentLength,
	}
	if res.LastModified == nil {
		info.LastModified = time.Unix(0, 0)
	} else {
		info.LastModified = *res.LastModified
	}
	return info, nil
}

func (c *Client) InitiateMultipartUpload(ctx context.Context, name string, opt *s3.PutOption) (*s3.InitiateMultipartUploadResult, error) {
	params := &aws3.CreateMultipartUploadInput{Bucket: aws.String(c.bucket), Key: aws.String(name)}
	if opt != nil && opt.ContentType != "" {
		params.ContentType = aws.String(opt.ContentType)
	}
	res, err := c.client.CreateMultipartUpload(ctx, params)
	if err != nil {
		return nil, err
	}
	if res.UploadId == nil || *res.UploadId == "" {
		return nil, errors.New("CreateMultipartUpload upload id is nil")
	}
	return &s3.InitiateMultipartUploadResult{
		Key:      name,
		Bucket:   c.bucket,
		UploadID: *res.UploadId,
	}, nil
}

func (c *Client) CompleteMultipartUpload(ctx context.Context, uploadID string, name string, parts []s3.Part) (*s3.CompleteMultipartUploadResult, error) {
	params := &aws3.CompleteMultipartUploadInput{
		Bucket:   aws.String(c.bucket),
		Key:      aws.String(name),
		UploadId: aws.String(uploadID),
		MultipartUpload: &types.CompletedMultipartUpload{
			Parts: make([]types.CompletedPart, 0, len(parts)),
		},
	}
	for _, part := range parts {
		params.MultipartUpload.Parts = append(params.MultipartUpload.Parts, types.CompletedPart{
			ETag:       aws.String(strings.Trim(part.ETag, `"`)),
			PartNumber: aws.Int32(int32(part.PartNumber)),
		})
	}
	res, err := c.client.CompleteMultipartUpload(ctx, params)
	if err != nil {
		return nil, err
	}
	if res.ETag == nil || *res.ETag == "" {
		return nil, errors.New("CompleteMultipartUpload etag is nil")
	}
	info := &s3.CompleteMultipartUploadResult{
		Key:    name,
		Bucket: c.bucket,
		ETag:   c.formatETag(*res.ETag),
	}
	if res.Location != nil {
		info.Location = *res.Location
	}
	c.delObjectImageInfoKey(ctx, name, -1)
	return info, nil
}

func (c *Client) AbortMultipartUpload(ctx context.Context, uploadID string, name string) error {
	_, err := c.client.AbortMultipartUpload(ctx, &aws3.AbortMultipartUploadInput{Bucket: aws.String(c.bucket), Key: aws.String(name), UploadId: aws.String(uploadID)})
	return err
}

func (c *Client) ListUploadedParts(ctx context.Context, uploadID string, name string, partNumberMarker int, maxParts int) (*s3.ListUploadedPartsResult, error) {
	params := &aws3.ListPartsInput{
		Bucket:           aws.String(c.bucket),
		Key:              aws.String(name),
		UploadId:         aws.String(uploadID),
		PartNumberMarker: aws.String(strconv.Itoa(partNumberMarker)),
		MaxParts:         aws.Int32(int32(maxParts)),
	}
	res, err := c.client.ListParts(ctx, params)
	if err != nil {
		return nil, err
	}
	info := &s3.ListUploadedPartsResult{
		Key:           name,
		UploadID:      uploadID,
		UploadedParts: make([]s3.UploadedPart, 0, len(res.Parts)),
	}
	if res.MaxParts != nil {
		info.MaxParts = int(*res.MaxParts)
	}
	if res.NextPartNumberMarker != nil {
		info.NextPartNumberMarker, _ = strconv.Atoi(*res.NextPartNumberMarker)
	}
	for _, part := range res.Parts {
		var val s3.UploadedPart
		if part.PartNumber != nil {
			val.PartNumber = int(*part.PartNumber)
		}
		if part.LastModified != nil {
			val.LastModified = *part.LastModified
		}
		if part.ETag != nil {
			val.ETag = c.formatETag(*part.ETag)
		}
		if part.Size != nil {
			val.Size = *part.Size
		}
		info.UploadedParts = append(info.UploadedParts, val)
	}
	return info, nil
}

func (c *Client) AuthSign(ctx context.Context, uploadID string, name string, expire time.Duration, partNumbers []int) (*s3.AuthSignResult, error) {
	res := &s3.AuthSignResult{
		Parts: make([]s3.SignPart, 0, len(partNumbers)),
	}
	params := &aws3.UploadPartInput{
		Bucket:   aws.String(c.bucket),
		Key:      aws.String(name),
		UploadId: aws.String(uploadID),
	}
	opt := aws3.WithPresignExpires(expire)
	for _, number := range partNumbers {
		params.PartNumber = aws.Int32(int32(number))
		val, err := c.presign.PresignUploadPart(ctx, params, opt)
		if err != nil {
			return nil, err
		}
		u, err := url.Parse(val.URL)
		if err != nil {
			return nil, err
		}
		query := u.Query()
		u.RawQuery = ""
		urlstr := u.String()
		if res.URL == "" {
			res.URL = urlstr
		}
		if res.URL == urlstr {
			urlstr = ""
		}
		res.Parts = append(res.Parts, s3.SignPart{
			PartNumber: number,
			URL:        urlstr,
			Query:      query,
			Header:     val.SignedHeader,
		})
	}
	return res, nil
}

func (c *Client) AccessURL(ctx context.Context, name string, expire time.Duration, opt *s3.AccessURLOption) (string, error) {
	if opt != nil && opt.Image != nil {
		opt.Filename = ""
		opt.ContentType = ""
	}
	if expire <= 0 {
		expire = time.Hour * 24 * 365 * 99
	} else if expire < time.Second {
		expire = time.Second
	}
	if opt != nil && opt.Image != nil {
		img := opt.Image
		if img.Width >= 0 && img.Height >= 0 && (img.Width > 0 || img.Height > 0 || img.Format != "") {
			if img.Width <= maxImageWidth && img.Height <= maxImageHeight {
				return c.getImageThumbnailURL(ctx, name, expire, img)
			}
		}
	}
	reqParams := make(url.Values)
	if opt != nil {
		if opt.ContentType != "" {
			reqParams.Set("response-content-type", opt.ContentType)
		}
		if opt.Filename != "" {
			reqParams.Set("response-content-disposition", `attachment; filename*=UTF-8''`+url.PathEscape(opt.Filename))
		}
	}
	return c.presignedGetObject(ctx, name, expire, reqParams)
}

func (c *Client) presignedGetObject(ctx context.Context, name string, expire time.Duration, query url.Values) (string, error) {
	if c.conf.PublicRead {
		return c.buildPublicURL(name)
	}
	params := &aws3.GetObjectInput{
		Bucket: aws.String(c.bucket),
		Key:    aws.String(name),
	}
	if len(query) > 0 {
		params.ResponseContentType = aws.String(query.Get("response-content-type"))
		params.ResponseContentDisposition = aws.String(query.Get("response-content-disposition"))
	}
	res, err := c.presign.PresignGetObject(ctx, params, aws3.WithPresignExpires(expire))
	if err != nil {
		return "", err
	}
	return res.URL, nil
}

func (c *Client) FormData(ctx context.Context, name string, size int64, contentType string, duration time.Duration) (*s3.FormData, error) {
	expires := time.Now().Add(duration)
	conditions := []any{
		map[string]string{"bucket": c.bucket},
		map[string]string{"success_action_status": strconv.Itoa(successCode)},
		[]any{"content-length-range", int64(0), size},
	}
	if contentType != "" {
		conditions = append(conditions, map[string]string{"Content-Type": contentType})
	}
	res, err := c.postSign.PresignPostObject(ctx, &aws3.PutObjectInput{
		Bucket: aws.String(c.bucket),
		Key:    aws.String(name),
	}, func(o *aws3.PresignPostOptions) {
		o.Expires = duration
		o.Conditions = conditions
	})
	if err != nil {
		return nil, err
	}
	res.Values["success_action_status"] = strconv.Itoa(successCode)
	// The POST policy checks the Content-Type form field, not the file part's
	// Content-Type header. Strict S3 implementations such as RustFS reject the
	// upload when the field is absent even if the file part declares the type.
	if contentType != "" {
		res.Values["Content-Type"] = contentType
	}
	return &s3.FormData{
		URL:          res.URL,
		File:         "file",
		FormData:     res.Values,
		Expires:      expires,
		SuccessCodes: []int{successCode},
	}, nil
}

func (c *Client) getObjectData(ctx context.Context, name string, size int64) ([]byte, error) {
	limit := size
	if limit <= 0 || limit > maxImageSize {
		limit = maxImageSize
	}
	res, err := c.client.GetObject(ctx, &aws3.GetObjectInput{
		Bucket: aws.String(c.bucket),
		Key:    aws.String(name),
	})
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, limit))
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (c *Client) putObject(ctx context.Context, name string, data []byte) error {
	_, err := c.client.PutObject(ctx, &aws3.PutObjectInput{
		Bucket:        aws.String(c.bucket),
		Key:           aws.String(name),
		Body:          bytes.NewReader(data),
		ContentLength: aws.Int64(int64(len(data))),
	})
	return err
}

// PutObject uploads server-owned bytes with an explicit content type and cache-control policy.
//
// It is used by features whose payload is produced by the server itself (sticker artwork and
// thumbnails migrated out of the binary), so the object is created with the right headers once
// instead of being rewritten through a presigned PUT.
func (c *Client) PutObject(ctx context.Context, name string, data []byte, contentType, cacheControl string) error {
	if len(data) == 0 {
		return errors.New("put object: empty payload")
	}
	in := &aws3.PutObjectInput{
		Bucket:        aws.String(c.bucket),
		Key:           aws.String(name),
		Body:          bytes.NewReader(data),
		ContentLength: aws.Int64(int64(len(data))),
	}
	if contentType != "" {
		in.ContentType = aws.String(contentType)
	}
	if cacheControl != "" {
		in.CacheControl = aws.String(cacheControl)
	}
	_, err := c.client.PutObject(ctx, in)
	return err
}

// GetObject reads a small object into memory (bounded by maxBytes). It exists for server-side
// inspection of server-owned assets (sticker validation/migration), not for proxying downloads.
func (c *Client) GetObject(ctx context.Context, name string, maxBytes int64) ([]byte, error) {
	limit := maxBytes
	if limit <= 0 || limit > maxImageSize {
		limit = maxImageSize
	}
	res, err := c.client.GetObject(ctx, &aws3.GetObjectInput{
		Bucket: aws.String(c.bucket),
		Key:    aws.String(name),
	})
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, limit))
	if err != nil {
		return nil, err
	}
	return data, nil
}

// ListObjects returns every key under a prefix (paginated internally). It is used by the sticker
// consistency/prune tooling, never by request paths.
func (c *Client) ListObjects(ctx context.Context, prefix string) ([]string, error) {
	var out []string
	p := aws3.NewListObjectsV2Paginator(c.client, &aws3.ListObjectsV2Input{
		Bucket: aws.String(c.bucket),
		Prefix: aws.String(prefix),
	})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return out, err
		}
		for _, obj := range page.Contents {
			if obj.Key != nil {
				out = append(out, *obj.Key)
			}
		}
	}
	return out, nil
}

// Check verifies connectivity and bucket access for health checks.
func Check(ctx context.Context, conf *Config) error {
	if conf == nil {
		return errors.New("s3 config is nil")
	}
	c, err := New(ctx, nil, *conf)
	if err != nil {
		return err
	}
	_, err = c.client.HeadBucket(ctx, &aws3.HeadBucketInput{Bucket: aws.String(c.bucket)})
	return err
}

func (c *Client) presignURLWithParams(ctx context.Context, name string, expire time.Duration, query url.Values) (string, error) {
	return c.presignedGetObject(ctx, name, expire, query)
}

func (c *Client) buildPublicURL(name string) (string, error) {
	base, err := url.Parse(c.conf.SignEndpoint)
	if err != nil {
		return "", err
	}
	p := path.Join(base.Path, c.bucket, name)
	base.Path = p
	return base.String(), nil
}
