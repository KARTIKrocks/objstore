// Package s3 provides an AWS S3 storage backend for objstore.
package s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/KARTIKrocks/objstore"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithy "github.com/aws/smithy-go"
)

// Config holds configuration for S3 storage.
type Config struct {
	// Bucket is the S3 bucket name.
	Bucket string

	// Region is the AWS region.
	Region string

	// AccessKeyID is the AWS access key (optional if using IAM roles).
	AccessKeyID string

	// SecretAccessKey is the AWS secret key (optional if using IAM roles).
	SecretAccessKey string

	// Endpoint is a custom endpoint for S3-compatible services (e.g., MinIO).
	Endpoint string

	// Prefix is a path prefix for all operations.
	Prefix string

	// UsePathStyle uses path-style URLs instead of virtual-hosted-style.
	UsePathStyle bool

	// BaseURL is the public URL prefix for serving files.
	BaseURL string

	// DefaultACL is the default ACL for uploaded files.
	DefaultACL string

	// UploadPartSize is the part size, in bytes, used to buffer and upload a
	// Put body once it exceeds this size. Must be at least 5MiB (S3's minimum
	// part size) when set. Zero uses the AWS SDK's default (5MiB).
	UploadPartSize int64

	// UploadConcurrency is the number of parts uploaded in parallel once a Put
	// body is large enough to require multipart upload. Zero uses the AWS
	// SDK's default (5).
	UploadConcurrency int
}

// DefaultConfig returns a default S3 configuration.
func DefaultConfig() Config {
	return Config{
		Region:     "us-east-1",
		DefaultACL: "private",
	}
}

// WithBucket returns a new config with the specified bucket.
func (c Config) WithBucket(bucket string) Config {
	c.Bucket = bucket
	return c
}

// WithRegion returns a new config with the specified region.
func (c Config) WithRegion(region string) Config {
	c.Region = region
	return c
}

// WithCredentials returns a new config with the specified credentials.
func (c Config) WithCredentials(accessKeyID, secretAccessKey string) Config {
	c.AccessKeyID = accessKeyID
	c.SecretAccessKey = secretAccessKey
	return c
}

// WithEndpoint returns a new config with a custom endpoint.
func (c Config) WithEndpoint(endpoint string) Config {
	c.Endpoint = endpoint
	return c
}

// WithPrefix returns a new config with the specified prefix.
func (c Config) WithPrefix(prefix string) Config {
	c.Prefix = prefix
	return c
}

// WithPathStyle returns a new config with path-style URLs enabled.
func (c Config) WithPathStyle(pathStyle bool) Config {
	c.UsePathStyle = pathStyle
	return c
}

// WithBaseURL returns a new config with the specified base URL.
func (c Config) WithBaseURL(url string) Config {
	c.BaseURL = url
	return c
}

// WithDefaultACL returns a new config with the specified default ACL.
func (c Config) WithDefaultACL(acl string) Config {
	c.DefaultACL = acl
	return c
}

// WithUploadPartSize returns a new config with the specified multipart
// upload part size, in bytes. Must be at least 5MiB (S3's minimum part size).
func (c Config) WithUploadPartSize(partSize int64) Config {
	c.UploadPartSize = partSize
	return c
}

// WithUploadConcurrency returns a new config with the specified number of
// parts uploaded in parallel once a Put body is large enough to require
// multipart upload.
func (c Config) WithUploadConcurrency(concurrency int) Config {
	c.UploadConcurrency = concurrency
	return c
}

// Storage implements objstore.Storage for AWS S3.
type Storage struct {
	client        *s3.Client
	presignClient *s3.PresignClient
	uploader      *manager.Uploader //nolint:staticcheck // feature/s3/transfermanager is pre-1.0 (breaking changes possible); manager remains GA and actively patched.
	config        Config
}

// isPlaintextEndpoint reports whether a custom endpoint is served over plain
// HTTP. An empty endpoint means AWS itself, which is always TLS.
func isPlaintextEndpoint(endpoint string) bool {
	return strings.HasPrefix(strings.ToLower(endpoint), "http://")
}

// abortTimeout bounds how long abortOrphanedMultipart's fallback cleanup
// call can add to a failed Put's return time.
const abortTimeout = 10 * time.Second

// New creates a new S3 storage.
func New(ctx context.Context, cfg Config) (*Storage, error) {
	if cfg.Bucket == "" {
		return nil, fmt.Errorf("%w: bucket is required", objstore.ErrInvalidConfig)
	}
	if cfg.UploadPartSize != 0 && cfg.UploadPartSize < manager.MinUploadPartSize {
		return nil, fmt.Errorf("%w: UploadPartSize must be at least %d bytes (S3's minimum part size)",
			objstore.ErrInvalidConfig, manager.MinUploadPartSize)
	}
	if cfg.UploadConcurrency < 0 {
		return nil, fmt.Errorf("%w: UploadConcurrency must not be negative", objstore.ErrInvalidConfig)
	}

	// Build AWS config options
	var awsOpts []func(*config.LoadOptions) error

	awsOpts = append(awsOpts, config.WithRegion(cfg.Region))

	// Add credentials if provided
	if cfg.AccessKeyID != "" && cfg.SecretAccessKey != "" {
		awsOpts = append(awsOpts, config.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, ""),
		))
	}

	// For a streaming (unseekable) body the SDK computes a *trailing* checksum,
	// which it refuses to send without TLS — so against a plain-HTTP endpoint
	// every streaming Put fails with "unseekable stream is not supported without
	// TLS and trailing checksum". That is the local MinIO setup. Compute
	// checksums only where the operation requires them, which restores streaming
	// uploads; TLS endpoints (AWS, DigitalOcean Spaces) keep the stricter
	// default, so integrity checking is unchanged in production.
	if isPlaintextEndpoint(cfg.Endpoint) {
		awsOpts = append(awsOpts, config.WithRequestChecksumCalculation(
			aws.RequestChecksumCalculationWhenRequired,
		))
	}

	// Load AWS config
	awsCfg, err := config.LoadDefaultConfig(ctx, awsOpts...)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", objstore.ErrInvalidConfig, err)
	}

	// Build S3 client options
	var s3Opts []func(*s3.Options)

	if cfg.Endpoint != "" {
		s3Opts = append(s3Opts, func(o *s3.Options) {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
		})
	}

	if cfg.UsePathStyle {
		s3Opts = append(s3Opts, func(o *s3.Options) {
			o.UsePathStyle = true
		})
	}

	// Create S3 client
	client := s3.NewFromConfig(awsCfg, s3Opts...)

	uploader := manager.NewUploader(client, func(u *manager.Uploader) { //nolint:staticcheck // see Storage.uploader
		if cfg.UploadPartSize > 0 {
			u.PartSize = cfg.UploadPartSize
		}
		if cfg.UploadConcurrency > 0 {
			u.Concurrency = cfg.UploadConcurrency
		}
		// manager.Uploader has its own, separate RequestChecksumCalculation
		// setting (default WhenSupported) that the plaintext-endpoint relaxation
		// above does not reach — it only configures the underlying client, which
		// a multipart upload's CreateMultipartUpload/UploadPart calls bypass in
		// favor of this Uploader-level default. Mirror the same relaxation here
		// so a multipart upload against a plain-HTTP endpoint doesn't attach a
		// checksum header the endpoint may not expect, for the same reason a
		// direct PutObject doesn't.
		if isPlaintextEndpoint(cfg.Endpoint) {
			u.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		}
	})

	return &Storage{
		client:        client,
		presignClient: s3.NewPresignClient(client),
		uploader:      uploader,
		config:        cfg,
	}, nil
}

// Close is a no-op for S3 storage (the HTTP client is managed by the SDK).
func (st *Storage) Close() error {
	return nil
}

// Put uploads content to S3.
func (st *Storage) Put(ctx context.Context, path string, reader io.Reader, opts ...objstore.PutOption) (*objstore.FileInfo, error) {
	options := objstore.ApplyPutOptions(opts)

	key := st.key(path)

	// Detect content type
	contentType := options.ContentType
	if contentType == "" {
		contentType = objstore.DetectContentType(path)
	}

	// Build input
	input := &s3.PutObjectInput{
		Bucket:      aws.String(st.config.Bucket),
		Key:         aws.String(key),
		Body:        reader,
		ContentType: aws.String(contentType),
	}

	// Conditional writes are evaluated atomically by S3 (on
	// CompleteMultipartUpload for large bodies; manager.Uploader copies these
	// fields there).
	switch {
	case options.IfMatch != "":
		input.IfMatch = aws.String(quoteETag(options.IfMatch))
	case !options.Overwrite:
		input.IfNoneMatch = aws.String("*")
	}

	// Set ACL
	acl := options.ACL
	if acl == "" {
		acl = st.config.DefaultACL
	}
	if acl != "" {
		input.ACL = types.ObjectCannedACL(acl)
	}

	// Set cache control
	if options.CacheControl != "" {
		input.CacheControl = aws.String(options.CacheControl)
	}

	// Set metadata
	if len(options.Metadata) > 0 {
		input.Metadata = options.Metadata
	}

	// Upload — Uploader transparently switches to a multipart upload once the
	// body exceeds its part size (default 5MiB), so a single Put is no longer
	// capped at S3's 5GB PutObject limit. It also buffers each part into memory
	// itself, so an unseekable reader (e.g. a network stream) no longer needs to
	// be spooled to a temp file first.
	result, err := st.uploader.Upload(ctx, input) //nolint:staticcheck // see Storage.uploader
	if err != nil {
		// A PreconditionFailed CompleteMultipartUpload still leaves the
		// upload's parts sitting on S3 uncommitted (the object was never
		// created), so this needs the same cleanup as any other multipart
		// failure — run it before mapping the error, not instead of it.
		st.abortOrphanedMultipart(key, err) //nolint:contextcheck // deliberately retries with a fresh context, see doc comment above

		return nil, mapPutError(err, options)
	}

	etag := ""
	if result.ETag != nil {
		etag = strings.Trim(*result.ETag, "\"")
	}

	return &objstore.FileInfo{
		Path:         path,
		Name:         filepath.Base(path),
		ContentType:  contentType,
		ETag:         etag,
		LastModified: time.Now(),
		Metadata:     options.Metadata,
	}, nil
}

// mapPutError translates a failed conditional upload into objstore sentinels.
// With If-Match, a missing object is reported by S3 as NoSuchKey (404) rather
// than PreconditionFailed.
func mapPutError(err error, options *objstore.PutOptions) error {
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	switch code := apiErr.ErrorCode(); {
	// ConditionalRequestConflict (409) means a concurrent write to the key
	// raced this one; like a mismatch, the caller should re-read and retry.
	case (code == "PreconditionFailed" || code == "ConditionalRequestConflict") && options.IfMatch != "":
		return fmt.Errorf("%w: %w", objstore.ErrPreconditionFailed, err)
	case code == "PreconditionFailed":
		return objstore.ErrAlreadyExists
	case options.IfMatch != "" && (code == "NoSuchKey" || code == "NotFound"):
		return fmt.Errorf("%w: %w", objstore.ErrPreconditionFailed, objstore.ErrNotFound)
	}
	return err
}

// quoteETag wraps an ETag in the double quotes S3 uses on the wire; FileInfo
// carries it unquoted.
func quoteETag(etag string) string {
	if strings.HasPrefix(etag, `"`) {
		return etag
	}
	return `"` + etag + `"`
}

// abortOrphanedMultipart best-effort cleans up a multipart upload that
// manager.Uploader failed to abort itself. Its own abort attempt reuses the
// ctx passed to Upload, so when that ctx is what caused the failure (a
// deadline or cancellation), the abort call fails too and the already
// uploaded parts are left on S3 accruing storage cost. Retrying the abort
// with a fresh, short-lived context recovers that case; it is a no-op (and
// its error is discarded) when there is nothing to abort or the original
// abort already succeeded.
//
// This runs synchronously, so a Put that fails this way can take up to
// abortTimeout longer to return than the failure itself did. That's a
// deliberate trade-off: Put's contract is that no S3 interaction continues
// once it returns, which a fire-and-forget goroutine here would break for a
// benefit (shaving a few seconds off an already-failed call) that matters far
// less than either the cost being borne by a large object upload or the
// simplicity of not needing goroutine lifecycle handling for a rare path.
func (st *Storage) abortOrphanedMultipart(key string, uploadErr error) {
	var failure manager.MultiUploadFailure
	if !errors.As(uploadErr, &failure) || failure.UploadID() == "" {
		return
	}

	abortCtx, cancel := context.WithTimeout(context.Background(), abortTimeout)
	defer cancel()
	_, _ = st.client.AbortMultipartUpload(abortCtx, &s3.AbortMultipartUploadInput{
		Bucket:   aws.String(st.config.Bucket),
		Key:      aws.String(key),
		UploadId: aws.String(failure.UploadID()),
	})
}

// Get retrieves content from S3.
func (st *Storage) Get(ctx context.Context, path string, opts ...objstore.GetOption) (io.ReadCloser, error) {
	key := st.key(path)

	options := objstore.ApplyGetOptions(opts)
	if options.Offset < 0 {
		return nil, objstore.ErrInvalidRange
	}

	input := &s3.GetObjectInput{
		Bucket: aws.String(st.config.Bucket),
		Key:    aws.String(key),
	}
	if rng := formatRange(options); rng != "" {
		input.Range = aws.String(rng)
	}

	result, err := st.client.GetObject(ctx, input)
	if err != nil {
		if isNotFoundError(err) {
			return nil, objstore.ErrNotFound
		}
		if isInvalidRangeError(err) {
			return nil, objstore.ErrInvalidRange
		}
		return nil, err
	}

	return result.Body, nil
}

// formatRange builds an HTTP Range header value from GetOptions, or "" if no
// range was requested. A Length large enough that Offset+Length-1 would
// overflow int64 falls back to an open-ended range, which is equivalent for
// any real object.
func formatRange(options *objstore.GetOptions) string {
	if options.Offset == 0 && options.Length <= 0 {
		return ""
	}
	if options.Length > 0 && options.Length-1 <= math.MaxInt64-options.Offset {
		return fmt.Sprintf("bytes=%d-%d", options.Offset, options.Offset+options.Length-1)
	}
	return fmt.Sprintf("bytes=%d-", options.Offset)
}

// Delete removes a file from S3.
func (st *Storage) Delete(ctx context.Context, path string) error {
	key := st.key(path)

	_, err := st.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(st.config.Bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		if isNotFoundError(err) {
			return objstore.ErrNotFound
		}
		return err
	}

	return nil
}

// Exists checks if a file exists in S3.
func (st *Storage) Exists(ctx context.Context, path string) (bool, error) {
	key := st.key(path)

	_, err := st.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(st.config.Bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		if isNotFoundError(err) {
			return false, nil
		}
		return false, err
	}

	return true, nil
}

// Stat returns file information from S3.
func (st *Storage) Stat(ctx context.Context, path string) (*objstore.FileInfo, error) {
	key := st.key(path)

	result, err := st.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(st.config.Bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		if isNotFoundError(err) {
			return nil, objstore.ErrNotFound
		}
		return nil, err
	}

	etag := ""
	if result.ETag != nil {
		etag = strings.Trim(*result.ETag, "\"")
	}

	contentType := "application/octet-stream"
	if result.ContentType != nil {
		contentType = *result.ContentType
	}

	var lastModified time.Time
	if result.LastModified != nil {
		lastModified = *result.LastModified
	}

	var size int64
	if result.ContentLength != nil {
		size = *result.ContentLength
	}

	return &objstore.FileInfo{
		Path:         path,
		Name:         filepath.Base(path),
		Size:         size,
		ContentType:  contentType,
		ETag:         etag,
		LastModified: lastModified,
		Metadata:     result.Metadata,
	}, nil
}

// List returns files matching the prefix in S3.
func (st *Storage) List(ctx context.Context, prefix string, opts ...objstore.ListOption) (*objstore.ListResult, error) {
	options := objstore.ApplyListOptions(opts)

	input := &s3.ListObjectsV2Input{
		Bucket:  aws.String(st.config.Bucket),
		Prefix:  aws.String(st.key(prefix)),
		MaxKeys: objstore.ClampToInt32Ptr(options.MaxKeys),
	}

	if !options.Recursive && options.Delimiter != "" {
		input.Delimiter = aws.String(options.Delimiter)
	}

	if options.Token != "" {
		input.ContinuationToken = aws.String(options.Token)
	}

	result, err := st.client.ListObjectsV2(ctx, input)
	if err != nil {
		return nil, err
	}

	listResult := &objstore.ListResult{
		Files:    make([]*objstore.FileInfo, 0, len(result.Contents)),
		Prefixes: make([]string, 0, len(result.CommonPrefixes)),
	}

	// Process files
	for _, obj := range result.Contents {
		if obj.Key == nil {
			continue
		}

		path := st.stripPrefix(*obj.Key)

		var lastModified time.Time
		if obj.LastModified != nil {
			lastModified = *obj.LastModified
		}

		var size int64
		if obj.Size != nil {
			size = *obj.Size
		}

		etag := ""
		if obj.ETag != nil {
			etag = strings.Trim(*obj.ETag, "\"")
		}

		listResult.Files = append(listResult.Files, &objstore.FileInfo{
			Path:         path,
			Name:         filepath.Base(path),
			Size:         size,
			ContentType:  objstore.DetectContentType(path),
			ETag:         etag,
			LastModified: lastModified,
		})
	}

	// Process common prefixes
	for _, p := range result.CommonPrefixes {
		if p.Prefix != nil {
			listResult.Prefixes = append(listResult.Prefixes, st.stripPrefix(*p.Prefix))
		}
	}

	// Set pagination info
	if result.IsTruncated != nil {
		listResult.IsTruncated = *result.IsTruncated
	}
	if result.NextContinuationToken != nil {
		listResult.NextToken = *result.NextContinuationToken
	}

	return listResult, nil
}

// Copy copies a file in S3.
func (st *Storage) Copy(ctx context.Context, src, dst string) error {
	srcKey := st.key(src)
	dstKey := st.key(dst)

	copySource := fmt.Sprintf("%s/%s", st.config.Bucket, url.PathEscape(srcKey))

	_, err := st.client.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket:     aws.String(st.config.Bucket),
		CopySource: aws.String(copySource),
		Key:        aws.String(dstKey),
	})
	if err != nil {
		if isNotFoundError(err) {
			return objstore.ErrNotFound
		}
		return err
	}

	return nil
}

// Move moves a file in S3.
func (st *Storage) Move(ctx context.Context, src, dst string) error {
	if err := st.Copy(ctx, src, dst); err != nil {
		return err
	}
	return st.Delete(ctx, src)
}

// URL returns a public URL for the file.
func (st *Storage) URL(ctx context.Context, path string) (string, error) {
	if st.config.BaseURL != "" {
		return strings.TrimSuffix(st.config.BaseURL, "/") + "/" + strings.TrimPrefix(path, "/"), nil
	}

	// Build default S3 URL
	key := st.key(path)
	if st.config.Endpoint != "" {
		return fmt.Sprintf("%s/%s/%s", strings.TrimSuffix(st.config.Endpoint, "/"), st.config.Bucket, key), nil
	}

	return fmt.Sprintf("https://%s.s3.%s.amazonaws.com/%s", st.config.Bucket, st.config.Region, key), nil
}

// SignedURL returns a pre-signed URL for temporary access.
func (st *Storage) SignedURL(ctx context.Context, path string, opts ...objstore.SignedURLOption) (string, error) {
	options := objstore.ApplySignedURLOptions(opts)

	key := st.key(path)

	if options.Method == http.MethodPut {
		input := &s3.PutObjectInput{
			Bucket: aws.String(st.config.Bucket),
			Key:    aws.String(key),
		}
		if options.ContentType != "" {
			input.ContentType = aws.String(options.ContentType)
		}
		if options.ContentLength < 0 {
			return "", fmt.Errorf("%w: signed content length must be positive", objstore.ErrInvalidConfig)
		}
		if options.ContentLength > 0 {
			// Signs the content-length header, so S3 rejects any other size.
			input.ContentLength = aws.Int64(options.ContentLength)
		}

		result, err := st.presignClient.PresignPutObject(ctx, input, s3.WithPresignExpires(options.Expires))
		if err != nil {
			return "", err
		}
		return result.URL, nil
	}

	// Default to GET
	result, err := st.presignClient.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(st.config.Bucket),
		Key:    aws.String(key),
	}, s3.WithPresignExpires(options.Expires))
	if err != nil {
		return "", err
	}

	return result.URL, nil
}

// DeleteMultiple deletes multiple files in S3.
// This implements the objstore.BatchDeleter interface.
func (st *Storage) DeleteMultiple(ctx context.Context, paths []string) error {
	if len(paths) == 0 {
		return nil
	}

	objects := make([]types.ObjectIdentifier, len(paths))
	for i, path := range paths {
		key := st.key(path)
		objects[i] = types.ObjectIdentifier{Key: aws.String(key)}
	}

	output, err := st.client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
		Bucket: aws.String(st.config.Bucket),
		Delete: &types.Delete{Objects: objects},
	})
	if err != nil {
		return err
	}

	// Check for per-object errors
	if len(output.Errors) > 0 {
		var errMsgs []string
		for _, e := range output.Errors {
			errMsgs = append(errMsgs, fmt.Sprintf("%s: %s", aws.ToString(e.Key), aws.ToString(e.Message)))
		}
		return fmt.Errorf("failed to delete %d objects: %s", len(output.Errors), strings.Join(errMsgs, "; "))
	}

	return nil
}

// key returns the full S3 key with prefix.
func (st *Storage) key(path string) string {
	path = strings.TrimPrefix(path, "/")
	if st.config.Prefix != "" {
		return strings.TrimSuffix(st.config.Prefix, "/") + "/" + path
	}
	return path
}

// stripPrefix removes the configured prefix from a key.
func (st *Storage) stripPrefix(key string) string {
	if st.config.Prefix != "" {
		prefix := strings.TrimSuffix(st.config.Prefix, "/") + "/"
		return strings.TrimPrefix(key, prefix)
	}
	return key
}

// isNotFoundError checks if an error is a not found error using proper AWS SDK error types.
func isNotFoundError(err error) bool {
	if err == nil {
		return false
	}

	// Check for NoSuchKey
	if _, ok := errors.AsType[*types.NoSuchKey](err); ok {
		return true
	}

	// Check for NotFound (returned by HeadObject)
	if _, ok := errors.AsType[*types.NotFound](err); ok {
		return true
	}

	// Check for generic API error with 404 status code
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok {
		return apiErr.ErrorCode() == "NotFound" || apiErr.ErrorCode() == "NoSuchKey"
	}

	return false
}

// isInvalidRangeError checks if an error is S3's response to a Range header
// that falls outside the object's bounds.
func isInvalidRangeError(err error) bool {
	if err == nil {
		return false
	}
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok {
		return apiErr.ErrorCode() == "InvalidRange"
	}
	return false
}
