// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package store

import (
	"context"
	"fmt"
	"io"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/HeimdallOS/image-builder/internal/service"
)

// S3Config selects a bucket in an S3-compatible object store. The access
// keys come from the AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY
// environment variables.
type S3Config struct {
	Endpoint string
	Bucket   string
	Region   string
	Insecure bool
}

// S3 stores objects in a bucket.
type S3 struct {
	client *minio.Client
	bucket string
}

// NewS3 connects to the object store and checks that the bucket exists.
func NewS3(ctx context.Context, cfg S3Config) (*S3, error) {
	client, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:  credentials.NewEnvAWS(),
		Secure: !cfg.Insecure,
		Region: cfg.Region,
	})
	if err != nil {
		return nil, fmt.Errorf("connecting to object store %s: %w", cfg.Endpoint, err)
	}

	exists, err := client.BucketExists(ctx, cfg.Bucket)
	if err != nil {
		return nil, fmt.Errorf("checking bucket %s at %s: %w", cfg.Bucket, cfg.Endpoint, err)
	}

	if !exists {
		return nil, fmt.Errorf("bucket %s does not exist at %s", cfg.Bucket, cfg.Endpoint)
	}

	return &S3{client: client, bucket: cfg.Bucket}, nil
}

// Get opens an object. The error wraps service.ErrNotFound when it does
// not exist.
func (s *S3) Get(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	info, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		return nil, 0, s.wrap(key, err)
	}

	obj, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, 0, s.wrap(key, err)
	}

	return obj, info.Size, nil
}

// Put uploads an object.
func (s *S3) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if _, err := s.client.PutObject(ctx, s.bucket, key, r, size, minio.PutObjectOptions{}); err != nil {
		return fmt.Errorf("uploading object %s to bucket %s: %w", key, s.bucket, err)
	}

	return nil
}

func (s *S3) wrap(key string, err error) error {
	if minio.ToErrorResponse(err).Code == minio.NoSuchKey {
		return fmt.Errorf("object %s: %w", key, service.ErrNotFound)
	}

	return fmt.Errorf("reading object %s from bucket %s: %w", key, s.bucket, err)
}
