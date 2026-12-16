package s3

import (
	"client-plugin/util"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"golang.org/x/sync/errgroup"
)

// Merge strategies for S3 destinations. The legacy client-side merge downloads
// every chunk and re-uploads it with a single PutObject, which caps the merged
// object at the 5 GiB PutObject limit. The multipart strategy copies the chunks
// inside the bucket instead, so the remaining limits are 5 GiB per part,
// 10000 parts and 5 TiB per object.
const (
	ComposeModeClient    = "client"
	ComposeModeMultipart = "multipart"
	ComposeModeAuto      = "auto"
)

const (
	// putObjectLimit is the largest body a single PutObject / CopyObject can
	// carry (S3 protocol limit).
	putObjectLimit = 5 * 1024 * 1024 * 1024
	// maxMultipartParts is the S3 limit on parts per multipart upload.
	maxMultipartParts = 10000
	// multipartRequestTimeout bounds a single CreateMultipartUpload,
	// UploadPartCopy, CompleteMultipartUpload or AbortMultipartUpload call.
	// Server-side copies of a 512 MiB chunk need far more headroom than the 30s
	// used by the legacy merge client. It is applied to the response-header
	// wait, not to http.Client.Timeout: the server only answers once the copy
	// is done, so a client-side total timeout would abort a healthy copy.
	multipartRequestTimeout = 10 * time.Minute
	// multipartComposeBudget bounds the whole CreateMultipartUpload ->
	// UploadPartCopy x N -> CompleteMultipartUpload run. multipartRequestTimeout
	// bounds a single call; the loop needs N of them, and unlike a GCS compose
	// UploadPartCopy really moves bytes server-side. The caller passes the merge
	// context (util.MergeTimeout, 30s), which only fits a metadata-only compose.
	multipartComposeBudget = 30 * time.Minute
	// multipartCopyConcurrency bounds how many UploadPartCopy calls run at
	// once. The storage copies bytes server-side, so a serial run of 200 parts
	// takes minutes; 8 in flight keeps the backend busy without starving other
	// work on the same bucket.
	multipartCopyConcurrency = 8
)

// ComposeRouter picks the merge strategy at runtime (s3_compose_mode), so both
// implementations stay available without touching the legacy code path.
type ComposeRouter struct {
	mode      string
	legacy    *Compose
	multipart *MultipartCompose
}

// NewComposeWithMode builds a router honouring mode ("client", "multipart" or
// "auto"; anything else falls back to auto).
func NewComposeWithMode(
	mode, bucket, region, accessKey, secretKey, endpoint string,
	usePathStyle bool,
	logPrefix string,
	logger *slog.Logger,
) *ComposeRouter {
	legacy := NewCompose(bucket, region, accessKey, secretKey, endpoint, usePathStyle, logPrefix, logger)
	return &ComposeRouter{
		mode:      normalizeComposeMode(mode),
		legacy:    legacy,
		multipart: &MultipartCompose{Compose: legacy},
	}
}

func normalizeComposeMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case ComposeModeClient:
		return ComposeModeClient
	case ComposeModeMultipart:
		return ComposeModeMultipart
	default:
		return ComposeModeAuto
	}
}

// ComposeFile merges the chunks with the configured strategy. In auto mode the
// multipart path wins, and the legacy path is only used when the backend cannot
// copy parts and the merged object still fits in a single PutObject.
func (r *ComposeRouter) ComposeFile(
	ctx context.Context,
	objectName string,
	parts []string,
	logPrefix string,
	logger *slog.Logger,
) error {
	switch r.mode {
	case ComposeModeClient:
		return r.legacy.ComposeFile(ctx, objectName, parts, logPrefix, logger)
	case ComposeModeMultipart:
		return r.multipart.ComposeFile(ctx, objectName, parts, logPrefix, logger)
	}

	err := r.multipart.ComposeFile(ctx, objectName, parts, logPrefix, logger)
	if err == nil {
		return nil
	}

	// The legacy merge can only carry one PutObject body, so it is a valid
	// fallback only while the merged object fits. Anything larger has no
	// fallback at all: downloading it would burn disk and bandwidth before the
	// storage rejects the re-upload anyway.
	total, sizeErr := r.multipart.totalSize(ctx, parts)
	if sizeErr == nil && total <= putObjectLimit {
		logger.Warn("multipart compose failed, falling back to client-side merge",
			slog.String("pre", logPrefix),
			slog.String("object", objectName),
			slog.Int64("mergedBytes", total),
			slog.Any("err", err))
		return r.legacy.ComposeFile(ctx, objectName, parts, logPrefix, logger)
	}
	if isUnsupportedCopyError(err) {
		if sizeErr != nil {
			return fmt.Errorf("multipart compose of %s failed because the backend does not support UploadPartCopy, "+
				"and the client-side fallback cannot be sized: %w", objectName, err)
		}
		return fmt.Errorf("multipart compose of %s failed because the backend does not support UploadPartCopy, "+
			"and the client-side fallback cannot carry %d bytes (PutObject limit is %d): %w",
			objectName, total, putObjectLimit, err)
	}
	return err
}

// MultipartCompose merges chunks with CreateMultipartUpload + UploadPartCopy +
// CompleteMultipartUpload. Chunk data never passes through this process: the
// storage copies it internally, so the client neither downloads nor re-uploads
// the payload and no local temp file is needed.
type MultipartCompose struct {
	*Compose // reuse bucket/region/credentials/endpoint and the legacy fallback
}

func (m *MultipartCompose) ComposeFile(
	ctx context.Context,
	objectName string,
	parts []string,
	logPrefix string,
	logger *slog.Logger,
) error {
	switch len(parts) {
	case 0:
		return nil
	case 1:
		// A single chunk comes from AutoSelectChunkSize, which never exceeds
		// 512 MiB, so the legacy CopyObject path is always inside its limit.
		return m.Compose.ComposeFile(ctx, objectName, parts, logPrefix, logger)
	}
	if len(parts) > maxMultipartParts {
		return fmt.Errorf("compose %s: %d parts exceeds the %d-part multipart limit",
			objectName, len(parts), maxMultipartParts)
	}

	select {
	case <-ctx.Done():
		return fmt.Errorf("compose %s canceled before connect: %w", objectName, ctx.Err())
	default:
	}

	// A caller that already gave up is honoured above; past that point the merge
	// runs on its own deadline. Every chunk is already in the bucket, so cutting
	// the copies short would waste the whole transfer.
	composeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), multipartComposeBudget)
	defer cancel()

	client, err := m.newClient(composeCtx)
	if err != nil {
		return fmt.Errorf("new multipart s3 client failed: %w", err)
	}

	created, err := client.CreateMultipartUpload(composeCtx, &s3.CreateMultipartUploadInput{
		Bucket: aws.String(m.bucket),
		Key:    aws.String(objectName),
	})
	if err != nil {
		return fmt.Errorf("create multipart upload for %s failed: %w", objectName, err)
	}
	uploadID := aws.ToString(created.UploadId)
	if uploadID == "" {
		return fmt.Errorf("create multipart upload for %s returned no upload id", objectName)
	}
	completed := false
	defer func() {
		if completed {
			return
		}
		// Abort must outlive a canceled caller context, otherwise a failed
		// compose leaves an incomplete upload behind for the bucket lifecycle
		// rules to clean up.
		abortCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, abortErr := client.AbortMultipartUpload(abortCtx, &s3.AbortMultipartUploadInput{
			Bucket:   aws.String(m.bucket),
			Key:      aws.String(objectName),
			UploadId: aws.String(uploadID),
		}); abortErr != nil {
			logger.Warn("abort multipart upload failed",
				slog.String("pre", logPrefix),
				slog.String("object", objectName),
				slog.String("uploadId", uploadID),
				slog.Any("err", abortErr))
		}
	}()

	// Each part is copied independently: S3 accepts the parts of one upload in
	// any order and only requires CompleteMultipartUpload to list them by
	// ascending part number. Pre-allocating the slice keeps that order and
	// gives every goroutine its own index, so no lock is needed.
	completedParts := make([]types.CompletedPart, len(parts))
	g, gctx := errgroup.WithContext(composeCtx)
	g.SetLimit(multipartCopyConcurrency)
	for i, part := range parts {
		g.Go(func() error {
			partNumber := int32(i + 1)
			out, copyErr := client.UploadPartCopy(gctx, &s3.UploadPartCopyInput{
				Bucket:     aws.String(m.bucket),
				Key:        aws.String(objectName),
				UploadId:   aws.String(uploadID),
				PartNumber: aws.Int32(partNumber),
				CopySource: aws.String(fmt.Sprintf("/%s/%s", m.bucket, part)),
			})
			if copyErr != nil {
				return fmt.Errorf("upload part copy %d of %s (from %s) failed: %w",
					partNumber, objectName, part, copyErr)
			}
			if out.CopyPartResult == nil || aws.ToString(out.CopyPartResult.ETag) == "" {
				return fmt.Errorf("upload part copy %d of %s returned no ETag", partNumber, objectName)
			}
			completedParts[i] = types.CompletedPart{
				ETag:       aws.String(aws.ToString(out.CopyPartResult.ETag)),
				PartNumber: aws.Int32(partNumber),
			}
			logger.Info("upload part copy success",
				slog.String("pre", logPrefix),
				slog.String("object", objectName),
				slog.Int("partNumber", int(partNumber)),
				slog.String("from", part))
			return nil
		})
	}
	// Wait before returning: the deferred AbortMultipartUpload must not run
	// while copies are still in flight.
	if err := g.Wait(); err != nil {
		return err
	}

	if _, err = client.CompleteMultipartUpload(composeCtx, &s3.CompleteMultipartUploadInput{
		Bucket:   aws.String(m.bucket),
		Key:      aws.String(objectName),
		UploadId: aws.String(uploadID),
		MultipartUpload: &types.CompletedMultipartUpload{
			Parts: completedParts,
		},
	}); err != nil {
		return fmt.Errorf("complete multipart upload for %s failed: %w", objectName, err)
	}
	completed = true

	logger.Info("multipart compose success",
		slog.String("pre", logPrefix),
		slog.String("finalObject", objectName),
		slog.Int("parts", len(parts)))

	// The chunks are no longer referenced once the merged object exists.
	for _, part := range parts {
		delInput := &s3.DeleteObjectInput{
			Bucket: aws.String(m.bucket),
			Key:    aws.String(part),
		}
		if _, delErr := client.DeleteObject(composeCtx, delInput); delErr != nil {
			logger.Warn("delete part object failed",
				slog.String("pre", logPrefix),
				slog.String("part", part),
				slog.Any("err", delErr))
		}
	}
	return nil
}

// totalSize sums the chunk sizes with HeadObject. It is only called on the
// fallback path, where knowing the merged size decides whether the legacy
// merge can possibly succeed.
func (m *MultipartCompose) totalSize(ctx context.Context, parts []string) (int64, error) {
	client, err := m.newClient(ctx)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, part := range parts {
		out, headErr := client.HeadObject(ctx, &s3.HeadObjectInput{
			Bucket: aws.String(m.bucket),
			Key:    aws.String(part),
		})
		if headErr != nil {
			return 0, headErr
		}
		total += aws.ToInt64(out.ContentLength)
	}
	return total, nil
}

// newClient builds a dedicated S3 client: the legacy 30s client in compose.go is
// too tight for server-side copies of a 512 MiB chunk.
func (m *MultipartCompose) newClient(ctx context.Context) (*s3.Client, error) {
	// No http.Client.Timeout: it bounds the whole request including the body,
	// and a server-side copy of a 512 MiB chunk must be allowed to finish. The
	// server only answers once the copy is done, so the budget belongs to the
	// response-header wait; the caller's context (UploadTimeout) bounds the rest.
	httpClient := util.NewLongRunningHTTPClient(multipartRequestTimeout)

	loadOpts := []func(*config.LoadOptions) error{
		config.WithRegion(m.region),
		config.WithHTTPClient(httpClient),
		config.WithCredentialsProvider(aws.CredentialsProviderFunc(func(ctx context.Context) (aws.Credentials, error) {
			return aws.Credentials{
				AccessKeyID:     m.accessKey,
				SecretAccessKey: m.secretKey,
				Source:          "custom-config",
			}, nil
		})),
	}
	if m.endpoint != "" {
		endpointResolver := aws.EndpointResolverWithOptionsFunc(
			func(service, region string, options ...interface{}) (aws.Endpoint, error) {
				return aws.Endpoint{
					URL:           m.endpoint,
					SigningRegion: m.region,
				}, nil
			},
		)
		loadOpts = append(loadOpts, config.WithEndpointResolverWithOptions(endpointResolver))
	}

	cfg, err := config.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, fmt.Errorf("load config failed: %w", err)
	}
	return s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.UsePathStyle = m.usePathStyle
	}), nil
}

// isUnsupportedCopyError reports whether err means "this backend cannot do
// server-side part copies", which is the only case where auto mode degrades to
// the legacy client-side merge.
func isUnsupportedCopyError(err error) bool {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "NotImplemented", "MethodNotAllowed", "InvalidRequest":
			return true
		}
	}
	var respErr *smithyhttp.ResponseError
	if errors.As(err, &respErr) {
		switch respErr.HTTPStatusCode() {
		case http.StatusNotImplemented, http.StatusMethodNotAllowed:
			return true
		}
	}
	return false
}
