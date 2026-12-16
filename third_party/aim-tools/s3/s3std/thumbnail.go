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

package s3std

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/s3"
)

func (c *Client) getImageThumbnailURL(ctx context.Context, name string, expire time.Duration, opt *s3.Image) (string, error) {
	var img image.Image
	var info *s3.ImageInfo
	var err error
	if c.cache != nil {
		info, err = c.cache.GetImageObjectKeyInfo(ctx, name, func(ctx context.Context) (*s3.ImageInfo, error) {
			var cacheErr error
			info, img, cacheErr = c.getObjectImageInfo(ctx, name)
			return info, cacheErr
		})
	} else {
		info, img, err = c.getObjectImageInfo(ctx, name)
	}
	if err != nil {
		return "", err
	}
	if !info.IsImg {
		return "", errs.New("object not image").Wrap()
	}
	if opt.Width > info.Width || opt.Width <= 0 {
		opt.Width = info.Width
	}
	if opt.Height > info.Height || opt.Height <= 0 {
		opt.Height = info.Height
	}
	opt.Format = strings.ToLower(opt.Format)
	if opt.Format == formatJpg {
		opt.Format = formatJpeg
	}
	switch opt.Format {
	case formatPng, formatJpeg, formatGif:
	default:
		opt.Format = formatPng
	}
	reqParams := make(url.Values)
	if opt.Width == info.Width && opt.Height == info.Height && (opt.Format == info.Format || opt.Format == "") {
		reqParams.Set("response-content-type", "image/"+info.Format)
		return c.presignedGetObject(ctx, name, expire, reqParams)
	}

	render := func(ctx context.Context) (string, error) {
		if img == nil {
			data, getErr := c.getObjectData(ctx, name, maxImageSize)
			if getErr != nil {
				return "", getErr
			}
			img, _, getErr = imageStat(bytes.NewReader(data))
			if getErr != nil {
				return "", getErr
			}
		}
		thumbnail := resizeImage(img, opt.Width, opt.Height)
		buf := bytes.NewBuffer(nil)
		switch opt.Format {
		case formatPng:
			err = png.Encode(buf, thumbnail)
		case formatJpeg:
			err = jpeg.Encode(buf, thumbnail, &jpeg.Options{Quality: 40})
		case formatGif:
			err = gif.Encode(buf, thumbnail, nil)
		}
		if err != nil {
			return "", errs.WrapMsg(err, "encode failed", "type", opt.Format)
		}
		cacheKey := filepath.ToSlash(filepath.Join(imageThumbnailPath, info.Etag, fmt.Sprintf("image_w%d_h%d.%s", opt.Width, opt.Height, opt.Format)))
		if err = c.putObject(ctx, cacheKey, buf.Bytes()); err != nil {
			return "", err
		}
		return cacheKey, nil
	}

	key := ""
	if c.cache != nil {
		key, err = c.cache.GetThumbnailKey(ctx, name, opt.Format, opt.Width, opt.Height, render)
	} else {
		key, err = render(ctx)
	}
	if err != nil {
		return "", err
	}
	reqParams.Set("response-content-type", "image/"+opt.Format)
	return c.presignedGetObject(ctx, key, expire, reqParams)
}

func (c *Client) getObjectImageInfo(ctx context.Context, name string) (*s3.ImageInfo, image.Image, error) {
	fileInfo, err := c.StatObject(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	if fileInfo.Size > maxImageSize {
		return nil, nil, errs.New("file size too large").Wrap()
	}
	imageData, err := c.getObjectData(ctx, name, fileInfo.Size)
	if err != nil {
		return nil, nil, err
	}
	var info s3.ImageInfo
	imageInfo, format, err := imageStat(bytes.NewReader(imageData))
	if err == nil {
		info.IsImg = true
		info.Format = format
		info.Width, info.Height = imageWidthHeight(imageInfo)
	} else {
		info.IsImg = false
	}
	info.Etag = fileInfo.ETag
	return &info, imageInfo, nil
}

func (c *Client) delObjectImageInfoKey(ctx context.Context, key string, size int64) {
	if size > 0 && size > maxImageSize {
		return
	}
	if c.cache == nil {
		return
	}
	if err := c.cache.DelObjectImageInfoKey(ctx, key); err != nil {
		log.ZError(ctx, "DelObjectImageInfoKey failed", err, "key", key)
	}
}
