// Package s3 is the S3 store.Provider. It never pre-signs GETs: objects
// are served by the app after it authorizes the request, or, in a bucket
// whose template has PublicPrefixes, read straight from S3 by anyone with
// their URL.
package s3

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/Kolonnade/Poikile/bucket"
	"github.com/Kolonnade/Poikile/store"
)

// api is the subset of *awss3.Client the provider uses. It has no List or
// HeadBucket on purpose: keys come from the app's database. HeadObject
// names a key's current version so Delete can remove it by id.
type api interface {
	CreateBucket(ctx context.Context, params *awss3.CreateBucketInput, optFns ...func(*awss3.Options)) (*awss3.CreateBucketOutput, error)
	PutPublicAccessBlock(ctx context.Context, params *awss3.PutPublicAccessBlockInput, optFns ...func(*awss3.Options)) (*awss3.PutPublicAccessBlockOutput, error)
	PutBucketEncryption(ctx context.Context, params *awss3.PutBucketEncryptionInput, optFns ...func(*awss3.Options)) (*awss3.PutBucketEncryptionOutput, error)
	PutBucketVersioning(ctx context.Context, params *awss3.PutBucketVersioningInput, optFns ...func(*awss3.Options)) (*awss3.PutBucketVersioningOutput, error)
	PutBucketLifecycleConfiguration(ctx context.Context, params *awss3.PutBucketLifecycleConfigurationInput, optFns ...func(*awss3.Options)) (*awss3.PutBucketLifecycleConfigurationOutput, error)
	PutBucketCors(ctx context.Context, params *awss3.PutBucketCorsInput, optFns ...func(*awss3.Options)) (*awss3.PutBucketCorsOutput, error)
	PutBucketPolicy(ctx context.Context, params *awss3.PutBucketPolicyInput, optFns ...func(*awss3.Options)) (*awss3.PutBucketPolicyOutput, error)
	PutBucketLogging(ctx context.Context, params *awss3.PutBucketLoggingInput, optFns ...func(*awss3.Options)) (*awss3.PutBucketLoggingOutput, error)
	PutObject(ctx context.Context, params *awss3.PutObjectInput, optFns ...func(*awss3.Options)) (*awss3.PutObjectOutput, error)
	GetObject(ctx context.Context, params *awss3.GetObjectInput, optFns ...func(*awss3.Options)) (*awss3.GetObjectOutput, error)
	DeleteObject(ctx context.Context, params *awss3.DeleteObjectInput, optFns ...func(*awss3.Options)) (*awss3.DeleteObjectOutput, error)
	HeadObject(ctx context.Context, params *awss3.HeadObjectInput, optFns ...func(*awss3.Options)) (*awss3.HeadObjectOutput, error)
	DeleteBucket(ctx context.Context, params *awss3.DeleteBucketInput, optFns ...func(*awss3.Options)) (*awss3.DeleteBucketOutput, error)
}

// presigner signs browser uploads. Only POST: no GET or PUT pre-signing.
type presigner interface {
	PresignPostObject(ctx context.Context, params *awss3.PutObjectInput, optFns ...func(*awss3.PresignPostOptions)) (*awss3.PresignedPostRequest, error)
}

// Options configure a Provider.
type Options struct {
	// Region is used for the bucket location constraint (none for
	// us-east-1 or empty).
	Region string
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// AllowUnsupported is for local S3-compatible dev servers such as
	// MinIO: an EnsureBucket step the server answers with NotImplemented
	// is skipped instead of failing. Leave it false on AWS, where every
	// step must apply.
	AllowUnsupported bool
	// PublicPrefixes are the key prefixes PublicURL accepts: the
	// PublicPrefixes of the template the app's public buckets are ensured
	// with. Empty means PublicURL always returns store.ErrNotPublic.
	PublicPrefixes []string
	// PublicBaseURL is where public objects are read from, with
	// "{bucket}" standing for the bucket's name, such as
	// "https://cdn.example.com" (a CDN in front of one bucket) or
	// "http://localhost:9000/{bucket}" (path-style MinIO). Empty means
	// "https://{bucket}.s3.<Region>.amazonaws.com".
	PublicBaseURL string
}

// Provider is a store.Provider on S3 or an S3-compatible endpoint.
type Provider struct {
	api     api
	presign presigner
	opts    Options
}

var (
	_ store.Provider    = (*Provider)(nil)
	_ store.PublicURLer = (*Provider)(nil)
)

// New wraps client. Use one Provider per credential (IAM role), so each
// role's permissions bound what its Provider can do.
func New(client *awss3.Client, o Options) *Provider {
	return newWithAPI(client, awss3.NewPresignClient(client), o)
}

func newWithAPI(a api, p presigner, o Options) *Provider {
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Provider{api: a, presign: p, opts: o}
}

// FromProfile builds a Provider from a shared-config profile, so each IAM
// role is a profile and gets its own Provider. Empty profile or region use
// the SDK's default chain; a non-empty endpoint selects an S3-compatible
// service with path-style addressing.
func FromProfile(ctx context.Context, profile, region, endpoint string) (*Provider, error) {
	var lo []func(*config.LoadOptions) error
	if profile != "" {
		lo = append(lo, config.WithSharedConfigProfile(profile))
	}
	if region != "" {
		lo = append(lo, config.WithRegion(region))
	}
	cfg, err := config.LoadDefaultConfig(ctx, lo...)
	if err != nil {
		return nil, fmt.Errorf("s3: load AWS config: %w", err)
	}
	client := awss3.NewFromConfig(cfg, func(o *awss3.Options) {
		if endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
			o.UsePathStyle = true
		}
	})
	return New(client, Options{Region: cfg.Region}), nil
}

// FromStatic builds a Provider for an S3-compatible endpoint, such as a
// local MinIO, with static credentials and path-style addressing. An empty
// o.Region means us-east-1.
func FromStatic(endpoint, accessKey, secretKey string, o Options) (*Provider, error) {
	if endpoint == "" || accessKey == "" || secretKey == "" {
		return nil, errors.New("s3: endpoint, access key and secret key are required")
	}
	if o.Region == "" {
		o.Region = "us-east-1"
	}
	client := awss3.New(awss3.Options{
		Region:       o.Region,
		Credentials:  credentials.NewStaticCredentialsProvider(accessKey, secretKey, ""),
		BaseEndpoint: aws.String(endpoint),
		UsePathStyle: true,
	})
	return New(client, o), nil
}

// Get opens an object. A missing bucket or key returns store.ErrNotFound.
// It asks for the object's checksums, so SHA256 is the one stored with the
// object (empty if it has none) and the SDK checks the bytes against it as
// they are read.
func (p *Provider) Get(ctx context.Context, b, key string) (io.ReadCloser, store.ObjectInfo, error) {
	if err := store.ValidKey(key); err != nil {
		return nil, store.ObjectInfo{}, err
	}
	out, err := p.api.GetObject(ctx, &awss3.GetObjectInput{Bucket: aws.String(b), Key: aws.String(key), ChecksumMode: types.ChecksumModeEnabled})
	if err != nil {
		if notFound(err) || denied(err) {
			return nil, store.ObjectInfo{}, fmt.Errorf("s3: get %s/%s: %w", b, key, store.ErrNotFound)
		}
		return nil, store.ObjectInfo{}, fmt.Errorf("s3: get %s/%s: %w", b, key, err)
	}
	return out.Body, store.ObjectInfo{
		ContentType:        aws.ToString(out.ContentType),
		Size:               aws.ToInt64(out.ContentLength),
		CacheControl:       aws.ToString(out.CacheControl),
		ContentDisposition: aws.ToString(out.ContentDisposition),
		SHA256:             hexSum(out.ChecksumSHA256, out.ChecksumType),
	}, nil
}

// hexSum turns S3's base64 SHA-256 checksum into lowercase hex. A
// composite checksum (a multipart upload's hash of part hashes) is not the
// object's SHA-256, so it is dropped, as is anything malformed.
func hexSum(b64 *string, typ types.ChecksumType) string {
	if b64 == nil || typ == types.ChecksumTypeComposite {
		return ""
	}
	raw, err := base64.StdEncoding.DecodeString(*b64)
	if err != nil || len(raw) != sha256.Size {
		return ""
	}
	return hex.EncodeToString(raw)
}

// Put writes an object, replacing any at key. A missing bucket returns
// store.ErrNoBucket.
//
// Every write carries the body's SHA-256 as its x-amz-checksum-sha256, so
// S3 checks the bytes it received and stores the checksum with the object.
// When info.SHA256 is set it is sent as is, and S3 refuses bytes that don't
// match (store.ErrChecksumMismatch). Otherwise Put hashes the body first:
// a seekable body is read and rewound; a stream is copied to a temporary
// file as it is hashed, then sent from there.
func (p *Provider) Put(ctx context.Context, b, key string, body io.Reader, info store.ObjectInfo) error {
	return p.write(ctx, b, key, body, info, false)
}

// Create writes an object only if key holds none, with S3's conditional
// write (If-None-Match: *); otherwise it returns store.ErrExists and the
// object is unchanged. A key whose current version is a delete marker
// counts as absent. When two Creates race, S3 may answer one with 409
// ConditionalRequestConflict; Create then sends it again (up to
// createAttempts times in all), so it ends in success or ErrExists. A
// stream with info.SHA256 set can't be resent, and its 409 is returned as
// an error that is not ErrExists.
func (p *Provider) Create(ctx context.Context, b, key string, body io.Reader, info store.ObjectInfo) error {
	return p.write(ctx, b, key, body, info, true)
}

func (p *Provider) write(ctx context.Context, b, key string, body io.Reader, info store.ObjectInfo, create bool) error {
	if err := store.ValidKey(key); err != nil {
		return err
	}
	if err := store.CheckInfo(info); err != nil {
		return err
	}
	op := "put"
	if create {
		op = "create"
	}
	sum := info.SHA256
	if sum == "" {
		var size int64
		var cleanup func()
		var err error
		body, sum, size, cleanup, err = hashBody(body)
		if err != nil {
			return fmt.Errorf("s3: %s %s/%s: %w", op, b, key, err)
		}
		defer cleanup()
		info.Size = size
	}
	raw, _ := hex.DecodeString(sum) // CheckInfo checked it
	in := &awss3.PutObjectInput{
		Bucket:         aws.String(b),
		Key:            aws.String(key),
		Body:           body,
		ChecksumSHA256: aws.String(base64.StdEncoding.EncodeToString(raw)),
	}
	if create {
		in.IfNoneMatch = aws.String("*")
	}
	if info.ContentType != "" {
		in.ContentType = aws.String(info.ContentType)
	}
	if info.CacheControl != "" {
		in.CacheControl = aws.String(info.CacheControl)
	}
	if info.ContentDisposition != "" {
		in.ContentDisposition = aws.String(info.ContentDisposition)
	}
	if info.Size > 0 {
		in.ContentLength = aws.Int64(info.Size)
	}
	var opts []func(*awss3.Options)
	if _, ok := body.(io.Seeker); !ok {
		// A stream can't be hashed before it is sent, so sign it as
		// UNSIGNED-PAYLOAD; without this the SDK refuses it over plain
		// HTTP (a local MinIO). The checksum header still covers it.
		opts = append(opts, awss3.WithAPIOptions(v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware))
	}
	start := int64(-1)
	if sk, ok := body.(io.Seeker); ok && create {
		if pos, err := sk.Seek(0, io.SeekCurrent); err == nil {
			start = pos
		}
	}
	_, err := p.api.PutObject(ctx, in, opts...)
	for i := 1; i < createAttempts && err != nil && create && conflict(err) && start >= 0; i++ {
		if _, serr := body.(io.Seeker).Seek(start, io.SeekStart); serr != nil {
			break
		}
		_, err = p.api.PutObject(ctx, in, opts...)
	}
	if err != nil {
		switch {
		case noBucket(err):
			return fmt.Errorf("s3: %s %s/%s: %w", op, b, key, store.ErrNoBucket)
		case create && preconditionFailed(err):
			return fmt.Errorf("s3: %s %s/%s: %w", op, b, key, store.ErrExists)
		case badDigest(err):
			return fmt.Errorf("s3: %s %s/%s: %w", op, b, key, store.ErrChecksumMismatch)
		}
		return fmt.Errorf("s3: %s %s/%s: %w", op, b, key, err)
	}
	return nil
}

// createAttempts bounds how often Create sends a write S3 answered with 409
// ConditionalRequestConflict.
const createAttempts = 5

// hashBody returns body's SHA-256 in hex and its length, and a body to send
// in its place, positioned where body was. A seekable body is read and
// rewound; anything else is copied to a temporary file, which cleanup
// removes.
func hashBody(body io.Reader) (io.Reader, string, int64, func(), error) {
	h := sha256.New()
	if s, ok := body.(io.ReadSeeker); ok {
		start, err := s.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, "", 0, nil, err
		}
		n, err := io.Copy(h, s)
		if err != nil {
			return nil, "", 0, nil, err
		}
		if _, err := s.Seek(start, io.SeekStart); err != nil {
			return nil, "", 0, nil, err
		}
		return s, hex.EncodeToString(h.Sum(nil)), n, func() {}, nil
	}
	f, err := os.CreateTemp("", "poikile-s3-put-*")
	if err != nil {
		return nil, "", 0, nil, err
	}
	cleanup := func() {
		f.Close()
		os.Remove(f.Name())
	}
	n, err := io.Copy(io.MultiWriter(f, h), body)
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		cleanup()
		return nil, "", 0, nil, err
	}
	return f, hex.EncodeToString(h.Sum(nil)), n, cleanup, nil
}

// maxVersions bounds how many versions of one key Delete removes.
const maxVersions = 100

// Delete removes an object permanently; a missing one is not an error. The
// bucket is versioned, so a plain DeleteObject would only add a delete
// marker and the bucket could never be emptied. Instead Delete asks
// HeadObject for the current version (or delete marker) and deletes it by
// id, until the key is plainly absent. It never lists. A deleted object
// can't be restored from S3; versioning still keeps what an overwrite
// replaces, until Delete or NoncurrentDays.
func (p *Provider) Delete(ctx context.Context, b, key string) error {
	if err := store.ValidKey(key); err != nil {
		return err
	}
	for range maxVersions {
		vid, ok, err := p.currentVersion(ctx, b, key)
		if err != nil {
			return fmt.Errorf("s3: delete %s/%s: %w", b, key, err)
		}
		if !ok {
			return nil
		}
		in := &awss3.DeleteObjectInput{Bucket: aws.String(b), Key: aws.String(key), VersionId: vid}
		if _, err := p.api.DeleteObject(ctx, in); err != nil {
			if notFound(err) {
				return nil
			}
			return fmt.Errorf("s3: delete %s/%s: %w", b, key, err)
		}
		if vid == nil {
			// Unversioned: the plain delete removed it.
			return nil
		}
	}
	return fmt.Errorf("s3: delete %s/%s: more than %d versions", b, key, maxVersions)
}

// currentVersion returns the id of key's current version or delete marker
// (nil when the bucket is unversioned), and false when nothing is there. A
// 403 without a delete marker counts as absent, as in Get (see denied).
func (p *Provider) currentVersion(ctx context.Context, b, key string) (*string, bool, error) {
	out, err := p.api.HeadObject(ctx, &awss3.HeadObjectInput{Bucket: aws.String(b), Key: aws.String(key)})
	if err == nil {
		vid := out.VersionId
		if aws.ToString(vid) == "" {
			vid = nil
		}
		return vid, true, nil
	}
	var re *awshttp.ResponseError
	if errors.As(err, &re) && re.Response != nil && re.Response.Header.Get("x-amz-delete-marker") == "true" {
		if vid := re.Response.Header.Get("x-amz-version-id"); vid != "" {
			return aws.String(vid), true, nil
		}
	}
	if notFound(err) {
		return nil, false, nil
	}
	if denied(err) {
		// The answer to a HEAD has no body, so a missing key and refused
		// credentials look the same. A GET of one byte says which: Delete must
		// not report success while the object may still be there.
		out, gerr := p.api.GetObject(ctx, &awss3.GetObjectInput{Bucket: aws.String(b), Key: aws.String(key), Range: aws.String("bytes=0-0")})
		if gerr == nil {
			out.Body.Close()
			return nil, false, err
		}
		if notFound(gerr) || denied(gerr) {
			return nil, false, nil
		}
		return nil, false, gerr
	}
	return nil, false, err
}

func notFound(err error) bool {
	var ae smithy.APIError
	if errors.As(err, &ae) {
		switch ae.ErrorCode() {
		case "NoSuchKey", "NotFound", "NoSuchBucket":
			return true
		}
	}
	var re *awshttp.ResponseError
	return errors.As(err, &re) && re.HTTPStatusCode() == 404
}

// preconditionFailed reports a 412: a conditional write found the key.
func preconditionFailed(err error) bool {
	var ae smithy.APIError
	if errors.As(err, &ae) && ae.ErrorCode() == "PreconditionFailed" {
		return true
	}
	var re *awshttp.ResponseError
	return errors.As(err, &re) && re.HTTPStatusCode() == 412
}

// conflict reports a 409 ConditionalRequestConflict: another conditional
// write to the key was in flight.
func conflict(err error) bool {
	var ae smithy.APIError
	if errors.As(err, &ae) && ae.ErrorCode() == "ConditionalRequestConflict" {
		return true
	}
	var re *awshttp.ResponseError
	return errors.As(err, &re) && re.HTTPStatusCode() == 409
}

// badDigest reports that the server's checksum of the body did not match
// the one sent (BadDigest on AWS; MinIO also answers
// XAmzContentChecksumMismatch).
func badDigest(err error) bool {
	var ae smithy.APIError
	if errors.As(err, &ae) {
		switch ae.ErrorCode() {
		case "BadDigest", "XAmzContentChecksumMismatch":
			return true
		}
	}
	return false
}

func noBucket(err error) bool {
	var ae smithy.APIError
	return errors.As(err, &ae) && ae.ErrorCode() == "NoSuchBucket"
}

// denied reports a 403 AccessDenied. Get treats it as not found: the
// runtime role has no s3:ListBucket (README rule 4), and without it S3
// cannot reveal that a key is absent, so it answers a missing key with 403
// instead of 404. A real permission problem still surfaces, as an error,
// on Put and EnsureBucket. A 403 that names another reason, such as
// InvalidAccessKeyId, ExpiredToken or RequestTimeTooSkewed, says nothing
// about the key and is an error.
func denied(err error) bool {
	var ae smithy.APIError
	if errors.As(err, &ae) {
		switch ae.ErrorCode() {
		case "AccessDenied":
			return true
		case "", "Forbidden": // no body to read a code from, as for HEAD
		default:
			return false
		}
	}
	var re *awshttp.ResponseError
	return errors.As(err, &re) && re.HTTPStatusCode() == 403
}

// PublicURL returns PublicBaseURL + "/" + key, for a key under one of
// Options.PublicPrefixes; any other key returns store.ErrNotPublic. The
// bucket's policy, not this check, is what makes the object readable.
func (p *Provider) PublicURL(b, key string) (string, error) {
	if err := bucket.ValidateName(b); err != nil {
		return "", err
	}
	if err := store.ValidKey(key); err != nil {
		return "", err
	}
	if !(bucket.Template{PublicPrefixes: p.opts.PublicPrefixes}).IsPublicKey(key) {
		return "", fmt.Errorf("s3: public url %s/%s: %w", b, key, store.ErrNotPublic)
	}
	base := p.opts.PublicBaseURL
	if base == "" {
		region := p.opts.Region
		if region == "" {
			region = "us-east-1"
		}
		base = "https://{bucket}.s3." + region + ".amazonaws.com"
	}
	segs := strings.Split(key, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.TrimRight(strings.ReplaceAll(base, "{bucket}", b), "/") + "/" + strings.Join(segs, "/"), nil
}
