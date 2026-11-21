// Package storage wraps the S3-compatible object store that holds copies of
// recorded segments and thumbnails. Any S3 API works (AWS, RustFS, MinIO, R2);
// requests always use path-style addressing so self-hosted servers work without
// wildcard DNS.
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// Config holds the S3_* values from .env.
type Config struct {
	Endpoint  string // S3_ENDPOINT, e.g. http://192.168.1.50:9000; empty = AWS
	Region    string // S3_REGION
	Bucket    string // S3_BUCKET
	AccessKey string // S3_ACCESS_KEY
	SecretKey string // S3_SECRET_KEY
}

// Store reads and writes objects in one bucket.
type Store struct {
	client *s3.Client
	bucket string
}

// New builds a Store. It does no I/O; call EnsureBucket to check connectivity.
func New(cfg Config) *Store {
	client := s3.New(s3.Options{
		Region:       cfg.Region,
		Credentials:  credentials.NewStaticCredentialsProvider(cfg.AccessKey, cfg.SecretKey, ""),
		UsePathStyle: true,
		BaseEndpoint: nilIfEmpty(cfg.Endpoint),
		// Checksums only when the operation requires them: self-hosted S3
		// servers do not all accept the SDK's newer default trailing checksums.
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	return &Store{client: client, bucket: cfg.Bucket}
}

// Bucket returns the bucket name, for logging.
func (s *Store) Bucket() string { return s.bucket }

// EnsureBucket verifies the bucket is reachable and creates it if it does not
// exist yet.
func (s *Store) EnsureBucket(ctx context.Context) (created bool, err error) {
	_, err = s.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &s.bucket})
	if err == nil {
		return false, nil
	}
	var notFound *types.NotFound
	if !errors.As(err, &notFound) {
		return false, fmt.Errorf("head bucket %q: %w", s.bucket, err)
	}
	if _, err = s.client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &s.bucket}); err != nil {
		return false, fmt.Errorf("create bucket %q: %w", s.bucket, err)
	}
	return true, nil
}

// PutFile uploads exactly size bytes of the file at path under key. Reading is
// capped at size so a file that is still growing uploads a consistent prefix
// whose length matches what the caller records.
func (s *Store) PutFile(ctx context.Context, key, path string, size int64, contentType string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open %q: %w", path, err)
	}
	defer f.Close()

	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        &s.bucket,
		Key:           &key,
		Body:          io.NewSectionReader(f, 0, size),
		ContentLength: &size,
		ContentType:   &contentType,
	})
	if err != nil {
		return fmt.Errorf("put object %q: %w", key, err)
	}
	return nil
}

// Get opens an object. rangeHeader is an HTTP Range value ("bytes=0-1023") or
// empty for the whole object. The caller must close Body.
func (s *Store) Get(ctx context.Context, key, rangeHeader string) (*s3.GetObjectOutput, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: &s.bucket,
		Key:    &key,
		Range:  nilIfEmpty(rangeHeader),
	})
	if err != nil {
		return nil, fmt.Errorf("get object %q: %w", key, err)
	}
	return out, nil
}

// IsInvalidRange reports whether err is S3's answer to an unsatisfiable Range.
func IsInvalidRange(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode() == "InvalidRange"
}

// Delete removes objects. Deleting a key that does not exist is not an error in
// S3, so this is safe to retry.
func (s *Store) Delete(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	objs := make([]types.ObjectIdentifier, 0, len(keys))
	for _, k := range keys {
		objs = append(objs, types.ObjectIdentifier{Key: aws.String(k)})
	}
	out, err := s.client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
		Bucket: &s.bucket,
		Delete: &types.Delete{Objects: objs, Quiet: aws.Bool(true)},
	})
	if err != nil {
		return fmt.Errorf("delete %d objects: %w", len(keys), err)
	}
	if len(out.Errors) > 0 {
		e := out.Errors[0]
		return fmt.Errorf("delete %d objects: %d failed, first %q: %s",
			len(keys), len(out.Errors), aws.ToString(e.Key), aws.ToString(e.Message))
	}
	return nil
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
