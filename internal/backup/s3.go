package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// S3 stores backup objects in an S3 bucket below an optional prefix.
type S3 struct {
	client *awss3.Client
	bucket string
	prefix string
}

func parseS3Destination(ctx context.Context, destination string) (*S3, error) {
	u, err := url.Parse(destination)
	if err != nil {
		return nil, fmt.Errorf("parse S3 destination %q: %w", destination, err)
	}
	if u.Scheme != "s3" || u.Host == "" || u.User != nil || u.Port() != "" {
		return nil, fmt.Errorf("parse S3 destination %q: bucket is required", destination)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("parse S3 destination %q: query and fragment are not supported", destination)
	}
	prefix := strings.Trim(u.Path, "/")
	if prefix != "" {
		if err := validatePrefix(prefix); err != nil {
			return nil, fmt.Errorf("parse S3 destination %q: invalid prefix: %w", destination, err)
		}
	}
	return NewS3(ctx, u.Host, prefix)
}

// NewS3 creates an S3 backend. AWS credentials, region, and profile selection
// are loaded through the standard AWS SDK configuration chain.
func NewS3(ctx context.Context, bucket, prefix string) (*S3, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("create S3 backend: %w", err)
	}
	if bucket == "" {
		return nil, errors.New("S3 bucket is empty")
	}
	prefix = strings.Trim(prefix, "/")
	if prefix != "" {
		if err := validatePrefix(prefix); err != nil {
			return nil, fmt.Errorf("S3 prefix %q: %w", prefix, err)
		}
	}
	endpoint := strings.TrimSpace(os.Getenv("PILORE_S3_ENDPOINT"))
	loadOptions := []func(*awsconfig.LoadOptions) error{}
	if endpoint != "" {
		if _, err := url.ParseRequestURI(endpoint); err != nil {
			return nil, fmt.Errorf("PILORE_S3_ENDPOINT %q: %w", endpoint, err)
		}
		loadOptions = append(loadOptions, awsconfig.WithDefaultRegion("us-east-1"))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, loadOptions...)
	if err != nil {
		return nil, fmt.Errorf("load AWS configuration: %w", err)
	}
	client := awss3.NewFromConfig(cfg, func(options *awss3.Options) {
		if endpoint != "" {
			options.BaseEndpoint = aws.String(endpoint)
			options.UsePathStyle = true
		}
	})
	return &S3{client: client, bucket: bucket, prefix: prefix}, nil
}

func (s *S3) String() string {
	if s.prefix == "" {
		return "s3://" + s.bucket
	}
	return "s3://" + s.bucket + "/" + s.prefix
}

func (s *S3) objectKey(key string) string {
	if s.prefix == "" {
		return key
	}
	if key == "" {
		return s.prefix + "/"
	}
	return s.prefix + "/" + key
}

func (s *S3) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := validateKey(key); err != nil {
		return fmt.Errorf("put %q: %w", key, err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("put %q: %w", key, err)
	}

	seeker, seekable := r.(io.ReadSeeker)
	var temporary *os.File
	if !seekable || size < 0 {
		var err error
		temporary, err = os.CreateTemp("", "pilore-s3-upload-*")
		if err != nil {
			return fmt.Errorf("put %q: create spool: %w", key, err)
		}
		name := temporary.Name()
		defer func() {
			_ = temporary.Close()
			_ = os.Remove(name)
		}()
		size, err = io.Copy(temporary, backendReader{ctx: ctx, r: r})
		if err != nil {
			return fmt.Errorf("put %q: spool: %w", key, err)
		}
		if _, err := temporary.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("put %q: rewind spool: %w", key, err)
		}
		seeker = temporary
	}
	body := backendReadSeeker{ctx: ctx, r: seeker}

	_, err := s.client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(s.objectKey(key)),
		Body:          body,
		ContentLength: aws.Int64(size),
	})
	if err != nil {
		return fmt.Errorf("put %q: %w", key, err)
	}
	return nil
}

type s3ReadCloser struct {
	ctx  context.Context
	body io.ReadCloser
}

func (r *s3ReadCloser) Read(p []byte) (int, error) {
	return (backendReader{ctx: r.ctx, r: r.body}).Read(p)
}

func (r *s3ReadCloser) Close() error { return r.body.Close() }

func (s *S3) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := validateKey(key); err != nil {
		return nil, fmt.Errorf("get %q: %w", key, err)
	}
	output, err := s.client.GetObject(ctx, &awss3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.objectKey(key)),
	})
	if err != nil {
		return nil, s3OperationError("get", key, err)
	}
	return &s3ReadCloser{ctx: ctx, body: output.Body}, nil
}

func (s *S3) Stat(ctx context.Context, key string) (Info, error) {
	if err := validateKey(key); err != nil {
		return Info{}, fmt.Errorf("stat %q: %w", key, err)
	}
	output, err := s.client.HeadObject(ctx, &awss3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.objectKey(key)),
	})
	if err != nil {
		return Info{}, s3OperationError("stat", key, err)
	}
	return Info{Key: key, Size: aws.ToInt64(output.ContentLength), ModTime: aws.ToTime(output.LastModified)}, nil
}

func (s *S3) List(ctx context.Context, prefix string) ([]Info, error) {
	if err := validatePrefix(prefix); err != nil {
		return nil, fmt.Errorf("list %q: %w", prefix, err)
	}
	fullPrefix := s.objectKey(prefix)
	infos := make([]Info, 0)
	var continuation *string
	seenTokens := make(map[string]struct{})
	for {
		output, err := s.client.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{
			Bucket:            aws.String(s.bucket),
			Prefix:            aws.String(fullPrefix),
			ContinuationToken: continuation,
		})
		if err != nil {
			return nil, fmt.Errorf("list %q: %w", prefix, err)
		}
		for _, object := range output.Contents {
			key := aws.ToString(object.Key)
			if s.prefix != "" {
				key = strings.TrimPrefix(key, s.prefix+"/")
			}
			if key == "" || !strings.HasPrefix(key, prefix) {
				continue
			}
			infos = append(infos, Info{
				Key:     key,
				Size:    aws.ToInt64(object.Size),
				ModTime: aws.ToTime(object.LastModified),
			})
		}
		if !aws.ToBool(output.IsTruncated) {
			break
		}
		next := aws.ToString(output.NextContinuationToken)
		if next == "" {
			return nil, fmt.Errorf("list %q: truncated S3 response has no continuation token", prefix)
		}
		if _, repeated := seenTokens[next]; repeated {
			return nil, fmt.Errorf("list %q: S3 repeated continuation token %q", prefix, next)
		}
		seenTokens[next] = struct{}{}
		continuation = output.NextContinuationToken
	}
	return infos, nil
}

func (s *S3) Delete(ctx context.Context, key string) error {
	if err := validateKey(key); err != nil {
		return fmt.Errorf("delete %q: %w", key, err)
	}
	_, err := s.client.DeleteObject(ctx, &awss3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.objectKey(key)),
	})
	if err != nil && !s3NotFound(err) {
		return fmt.Errorf("delete %q: %w", key, err)
	}
	return nil
}

func s3OperationError(operation, key string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s %q: %w", operation, key, err)
	}
	if s3NotFound(err) {
		return fmt.Errorf("%s %q: %w", operation, key, ErrNotFound)
	}
	return fmt.Errorf("%s %q: %w", operation, key, err)
}

func s3NotFound(err error) bool {
	var responseError *smithyhttp.ResponseError
	if errors.As(err, &responseError) && responseError.HTTPStatusCode() == 404 {
		return true
	}
	var apiError smithy.APIError
	if errors.As(err, &apiError) {
		switch apiError.ErrorCode() {
		case "NoSuchKey", "NotFound", "NoSuchBucket", "404":
			return true
		}
	}
	return false
}
