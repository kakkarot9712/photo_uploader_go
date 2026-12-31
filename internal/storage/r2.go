package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// R2Config holds connection and isolation parameters for Cloudflare R2.
type R2Config struct {
	AccountID       string
	AccessKeyID     string
	SecretAccessKey string
	BucketName      string
	Region          string
	Prefix          string
	RequestTimeout  time.Duration
}

// R2Store implements Store against Cloudflare R2 using AWS SDK for Go v2.
type R2Store struct {
	client    *s3.Client
	presigner *s3.PresignClient
	bucket    string
	prefix    string
}

// NewR2Store initializes a Cloudflare R2 S3 client configured with:
//   - Custom BaseEndpoint https://<account_id>.r2.cloudflarestorage.com
//   - Region "auto"
//   - RequestChecksumCalculationWhenRequired / ResponseChecksumValidationWhenRequired
//     to avoid automatic CRC32 headers that break browser presigned PUT uploads on R2.
func NewR2Store(ctx context.Context, cfg R2Config) (*R2Store, error) {
	prefix, err := NormalizePrefix(cfg.Prefix)
	if err != nil {
		return nil, fmt.Errorf("invalid R2 prefix: %w", err)
	}
	region := cfg.Region
	if region == "" {
		region = "auto"
	}
	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	httpClient := &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConns:          16,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		},
	}

	awsCfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithRegion(region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(
			cfg.AccessKeyID,
			cfg.SecretAccessKey,
			"",
		)),
		awsconfig.WithHTTPClient(httpClient),
	)
	if err != nil {
		return nil, fmt.Errorf("load aws sdk config: %w", err)
	}

	endpoint := fmt.Sprintf("https://%s.r2.cloudflarestorage.com", cfg.AccountID)
	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})

	return &R2Store{
		client:    client,
		presigner: s3.NewPresignClient(client),
		bucket:    cfg.BucketName,
		prefix:    prefix,
	}, nil
}

// Prefix returns the normalized R2 prefix that bounds every operation.
func (r *R2Store) Prefix() string {
	return r.prefix
}

// PresignPut generates a short-lived presigned PUT URL restricted to the configured prefix.
func (r *R2Store) PresignPut(ctx context.Context, key, contentType string, ttl time.Duration) (*PresignedRequest, error) {
	if err := ValidateKey(r.prefix, key); err != nil {
		return nil, err
	}
	input := &s3.PutObjectInput{
		Bucket: aws.String(r.bucket),
		Key:    aws.String(key),
	}
	if contentType != "" {
		input.ContentType = aws.String(contentType)
	}

	res, err := r.presigner.PresignPutObject(ctx, input, s3.WithPresignExpires(ttl))
	if err != nil {
		return nil, fmt.Errorf("presign put object: %w", err)
	}

	headers := flattenSignedHeaders(res.SignedHeader)
	if contentType != "" && headers["Content-Type"] == "" {
		headers["Content-Type"] = contentType
	}
	return &PresignedRequest{
		URL:       res.URL,
		Method:    res.Method,
		Headers:   headers,
		ExpiresAt: time.Now().UTC().Add(ttl),
	}, nil
}

// PresignGet generates a short-lived presigned GET URL restricted to the configured prefix.
func (r *R2Store) PresignGet(ctx context.Context, key, downloadFilename string, ttl time.Duration) (*PresignedRequest, error) {
	if err := ValidateKey(r.prefix, key); err != nil {
		return nil, err
	}
	input := &s3.GetObjectInput{
		Bucket: aws.String(r.bucket),
		Key:    aws.String(key),
	}
	if downloadFilename != "" {
		safeName, err := SanitizeFilename(downloadFilename)
		if err == nil {
			input.ResponseContentDisposition = aws.String(fmt.Sprintf(`attachment; filename="%s"`, safeName))
		}
	}

	res, err := r.presigner.PresignGetObject(ctx, input, s3.WithPresignExpires(ttl))
	if err != nil {
		return nil, fmt.Errorf("presign get object: %w", err)
	}
	return &PresignedRequest{
		URL:       res.URL,
		Method:    res.Method,
		Headers:   flattenSignedHeaders(res.SignedHeader),
		ExpiresAt: time.Now().UTC().Add(ttl),
	}, nil
}

// HeadObject verifies object existence and retrieves metadata under the configured prefix.
func (r *R2Store) HeadObject(ctx context.Context, key string) (*ObjectInfo, error) {
	if err := ValidateKey(r.prefix, key); err != nil {
		return nil, err
	}
	out, err := r.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket:       aws.String(r.bucket),
		Key:          aws.String(key),
		ChecksumMode: types.ChecksumModeEnabled,
	})
	if err != nil {
		if isNotFoundError(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("head object: %w", err)
	}
	var meta map[string]string
	if len(out.Metadata) > 0 {
		meta = make(map[string]string, len(out.Metadata))
		for k, v := range out.Metadata {
			meta[strings.ToLower(k)] = v
		}
	}
	return &ObjectInfo{
		Key:            key,
		Size:           aws.ToInt64(out.ContentLength),
		ETag:           strings.Trim(aws.ToString(out.ETag), `"`),
		ContentType:    aws.ToString(out.ContentType),
		LastModified:   aws.ToTime(out.LastModified).UTC(),
		ChecksumSHA256: aws.ToString(out.ChecksumSHA256),
		Metadata:       meta,
	}, nil
}

// PutFile streams a local file directly to Cloudflare R2 without loading it into memory.
// It stores the local SHA-256 hex digest in object metadata so HeadObject verification
// can validate integrity reliably without assuming multipart ETags are MD5 or re-downloading
// the object over the network.
func (r *R2Store) PutFile(ctx context.Context, key, filePath, contentType string, size int64, sha256Hex string) (*PutFileResult, error) {
	if err := ValidateKey(r.prefix, key); err != nil {
		return nil, err
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("open staged file for R2 upload: %w", err)
	}
	defer f.Close()

	input := &s3.PutObjectInput{
		Bucket:        aws.String(r.bucket),
		Key:           aws.String(key),
		Body:          f,
		ContentLength: aws.Int64(size),
	}
	if contentType != "" {
		input.ContentType = aws.String(contentType)
	}
	if sha256Hex != "" {
		input.Metadata = map[string]string{
			"sha256": strings.ToLower(sha256Hex),
		}
	}

	out, err := r.client.PutObject(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("put object to R2: %w", err)
	}
	return &PutFileResult{
		ETag:           strings.Trim(aws.ToString(out.ETag), `"`),
		ChecksumSHA256: aws.ToString(out.ChecksumSHA256),
		Size:           size,
	}, nil
}

// GetObjectRange performs a bounded ranged GET (e.g. bytes=0-63) without downloading the full object.
func (r *R2Store) GetObjectRange(ctx context.Context, key string, start, end int64) ([]byte, error) {
	if err := ValidateKey(r.prefix, key); err != nil {
		return nil, err
	}
	if start < 0 || end < start || (end-start) > 64*1024 {
		return nil, errors.New("invalid byte range")
	}
	out, err := r.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(r.bucket),
		Key:    aws.String(key),
		Range:  aws.String(fmt.Sprintf("bytes=%d-%d", start, end)),
	})
	if err != nil {
		if isNotFoundError(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get object range: %w", err)
	}
	defer out.Body.Close()

	maxRead := (end - start) + 1
	data, err := io.ReadAll(io.LimitReader(out.Body, maxRead))
	if err != nil {
		return nil, fmt.Errorf("read object range: %w", err)
	}
	return data, nil
}

// ListObjects lists a single paginated slice of objects strictly under the configured prefix.
func (r *R2Store) ListObjects(ctx context.Context, continuationToken string, maxKeys int32) (*ListPage, error) {
	return r.ListPrefix(ctx, "", continuationToken, maxKeys, false)
}

// ListPrefix lists a paginated slice of objects strictly under the configured prefix plus an optional
// validated relative subfolder. When useDelimiter is true, direct child folders are returned in CommonPrefixes.
func (r *R2Store) ListPrefix(ctx context.Context, relPrefix, continuationToken string, maxKeys int32, useDelimiter bool) (*ListPage, error) {
	normRel, err := NormalizeRelativePrefix(relPrefix)
	if err != nil {
		return nil, err
	}
	fullPrefix := r.prefix + normRel
	if maxKeys <= 0 || maxKeys > 1000 {
		maxKeys = 50
	}
	input := &s3.ListObjectsV2Input{
		Bucket:  aws.String(r.bucket),
		MaxKeys: aws.Int32(maxKeys),
	}
	if fullPrefix != "" {
		input.Prefix = aws.String(fullPrefix)
	}
	if useDelimiter {
		input.Delimiter = aws.String("/")
	}
	if continuationToken != "" {
		input.ContinuationToken = aws.String(continuationToken)
	}

	out, err := r.client.ListObjectsV2(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("list objects: %w", err)
	}

	objects := make([]ObjectInfo, 0, len(out.Contents))
	for _, obj := range out.Contents {
		k := aws.ToString(obj.Key)
		if err := ValidateKey(r.prefix, k); err != nil {
			continue
		}
		// Skip directory placeholder keys ending in '/'.
		if strings.HasSuffix(k, "/") {
			continue
		}
		objects = append(objects, ObjectInfo{
			Key:          k,
			Size:         aws.ToInt64(obj.Size),
			ETag:         strings.Trim(aws.ToString(obj.ETag), `"`),
			LastModified: aws.ToTime(obj.LastModified).UTC(),
		})
	}

	var commonPrefixes []string
	for _, cp := range out.CommonPrefixes {
		p := aws.ToString(cp.Prefix)
		if !strings.HasPrefix(p, r.prefix) {
			continue
		}
		rel := strings.TrimPrefix(p, r.prefix)
		if rel != "" && rel != normRel {
			commonPrefixes = append(commonPrefixes, rel)
		}
	}

	return &ListPage{
		Objects:               objects,
		CommonPrefixes:        commonPrefixes,
		NextContinuationToken: aws.ToString(out.NextContinuationToken),
		IsTruncated:           aws.ToBool(out.IsTruncated),
	}, nil
}

// DeleteObject removes a single object strictly inside the configured prefix.
func (r *R2Store) DeleteObject(ctx context.Context, key string) error {
	if err := ValidateKey(r.prefix, key); err != nil {
		return err
	}
	_, err := r.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(r.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return fmt.Errorf("delete object: %w", err)
	}
	return nil
}

// DeleteObjects removes up to 1000 validated objects per S3/R2 request, strictly scoped
// to the configured prefix. Invalid keys are rejected and counted as failures without
// sending them to R2.
func (r *R2Store) DeleteObjects(ctx context.Context, keys []string) ([]string, int, error) {
	if len(keys) == 0 {
		return nil, 0, nil
	}
	const maxPerBatch = 1000
	var (
		deleted []string
		failed  int
	)
	for start := 0; start < len(keys); start += maxPerBatch {
		end := start + maxPerBatch
		if end > len(keys) {
			end = len(keys)
		}
		batch := make([]types.ObjectIdentifier, 0, end-start)
		for _, k := range keys[start:end] {
			if err := ValidateKey(r.prefix, k); err != nil {
				failed++
				continue
			}
			keyCopy := k
			batch = append(batch, types.ObjectIdentifier{Key: aws.String(keyCopy)})
		}
		if len(batch) == 0 {
			continue
		}
		out, err := r.client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
			Bucket: aws.String(r.bucket),
			Delete: &types.Delete{
				Objects: batch,
				Quiet:   aws.Bool(false),
			},
		})
		if err != nil {
			return deleted, failed + len(batch), fmt.Errorf("batch delete objects: %w", err)
		}
		for _, d := range out.Deleted {
			if d.Key != nil {
				deleted = append(deleted, *d.Key)
			}
		}
		failed += len(out.Errors)
	}
	return deleted, failed, nil
}

// CalculateUsage paginates through all objects under the configured prefix and sums size and count
// without retaining the full object list in memory.
func (r *R2Store) CalculateUsage(ctx context.Context) (*UsageStats, error) {
	var (
		token string
		stats UsageStats
	)
	for {
		page, err := r.ListObjects(ctx, token, 1000)
		if err != nil {
			return nil, err
		}
		for _, obj := range page.Objects {
			stats.TotalBytes += obj.Size
			stats.ObjectCount++
		}
		if !page.IsTruncated || page.NextContinuationToken == "" {
			break
		}
		token = page.NextContinuationToken
	}
	return &stats, nil
}

// CheckConnectivity verifies bucket reachability and prefix access with a minimal 1-key ListObjectsV2 call.
func (r *R2Store) CheckConnectivity(ctx context.Context) error {
	input := &s3.ListObjectsV2Input{
		Bucket:  aws.String(r.bucket),
		MaxKeys: aws.Int32(1),
	}
	if r.prefix != "" {
		input.Prefix = aws.String(r.prefix)
	}
	_, err := r.client.ListObjectsV2(ctx, input)
	if err != nil {
		return fmt.Errorf("r2 connectivity check failed: %w", err)
	}
	return nil
}

// flattenSignedHeaders converts http.Header returned by the AWS presigner into a browser-usable map.
// The "Host" header is excluded because browsers forbid manually setting it in fetch()/XHR.
func flattenSignedHeaders(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, vals := range h {
		if strings.EqualFold(k, "Host") || len(vals) == 0 {
			continue
		}
		out[k] = strings.Join(vals, ", ")
	}
	return out
}

func isNotFoundError(err error) bool {
	var notFound *types.NotFound
	var noSuchKey *types.NoSuchKey
	if errors.As(err, &notFound) || errors.As(err, &noSuchKey) {
		return true
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "NotFound", "NoSuchKey", "404":
			return true
		}
	}
	return false
}
