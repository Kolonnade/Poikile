package s3

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/Kolonnade/Poikile/bucket"
	"github.com/Kolonnade/Poikile/store"
	"github.com/Kolonnade/Poikile/upload"
)

const (
	testBucket = "acme-grp-0f8fad5b-d9cb-469f-a165-70867728950e"
	testUUID   = "0f8fad5b-d9cb-469f-a165-70867728950e"
)

type stubAPI struct {
	calls []string
	errs  map[string]error

	create    *awss3.CreateBucketInput
	lifecycle *awss3.PutBucketLifecycleConfigurationInput
	cors      *awss3.PutBucketCorsInput
	logging   *awss3.PutBucketLoggingInput
	block     *awss3.PutPublicAccessBlockInput
	policy    *awss3.PutBucketPolicyInput
	put       *awss3.PutObjectInput
	getOut    *awss3.GetObjectOutput
	getIn     *awss3.GetObjectInput
	putOpts   int
	// putBody is what the last PutObject read from its body; putSeq, when
	// not empty, gives the errors of the next PutObjects in turn, and
	// puts counts them.
	putBody []byte
	putSeq  []error
	puts    int
	// versions is the one key's version stack, current last; deleted
	// records the version ids DeleteObject was called with.
	versions []string
	deleted  []string
}

func (s *stubAPI) call(name string) error {
	s.calls = append(s.calls, name)
	return s.errs[name]
}

func (s *stubAPI) CreateBucket(_ context.Context, in *awss3.CreateBucketInput, _ ...func(*awss3.Options)) (*awss3.CreateBucketOutput, error) {
	s.create = in
	return &awss3.CreateBucketOutput{}, s.call("CreateBucket")
}
func (s *stubAPI) PutPublicAccessBlock(_ context.Context, in *awss3.PutPublicAccessBlockInput, _ ...func(*awss3.Options)) (*awss3.PutPublicAccessBlockOutput, error) {
	s.block = in
	return &awss3.PutPublicAccessBlockOutput{}, s.call("PutPublicAccessBlock")
}
func (s *stubAPI) PutBucketPolicy(_ context.Context, in *awss3.PutBucketPolicyInput, _ ...func(*awss3.Options)) (*awss3.PutBucketPolicyOutput, error) {
	s.policy = in
	return &awss3.PutBucketPolicyOutput{}, s.call("PutBucketPolicy")
}
func (s *stubAPI) PutBucketEncryption(_ context.Context, _ *awss3.PutBucketEncryptionInput, _ ...func(*awss3.Options)) (*awss3.PutBucketEncryptionOutput, error) {
	return &awss3.PutBucketEncryptionOutput{}, s.call("PutBucketEncryption")
}
func (s *stubAPI) PutBucketVersioning(_ context.Context, _ *awss3.PutBucketVersioningInput, _ ...func(*awss3.Options)) (*awss3.PutBucketVersioningOutput, error) {
	return &awss3.PutBucketVersioningOutput{}, s.call("PutBucketVersioning")
}
func (s *stubAPI) PutBucketLifecycleConfiguration(_ context.Context, in *awss3.PutBucketLifecycleConfigurationInput, _ ...func(*awss3.Options)) (*awss3.PutBucketLifecycleConfigurationOutput, error) {
	s.lifecycle = in
	return &awss3.PutBucketLifecycleConfigurationOutput{}, s.call("PutBucketLifecycleConfiguration")
}
func (s *stubAPI) PutBucketCors(_ context.Context, in *awss3.PutBucketCorsInput, _ ...func(*awss3.Options)) (*awss3.PutBucketCorsOutput, error) {
	s.cors = in
	return &awss3.PutBucketCorsOutput{}, s.call("PutBucketCors")
}
func (s *stubAPI) PutBucketLogging(_ context.Context, in *awss3.PutBucketLoggingInput, _ ...func(*awss3.Options)) (*awss3.PutBucketLoggingOutput, error) {
	s.logging = in
	return &awss3.PutBucketLoggingOutput{}, s.call("PutBucketLogging")
}
func (s *stubAPI) PutObject(_ context.Context, in *awss3.PutObjectInput, opts ...func(*awss3.Options)) (*awss3.PutObjectOutput, error) {
	s.put = in
	s.putOpts = len(opts)
	s.puts++
	if in.Body != nil {
		s.putBody, _ = io.ReadAll(in.Body)
	}
	if len(s.putSeq) > 0 {
		err := s.putSeq[0]
		s.putSeq = s.putSeq[1:]
		s.calls = append(s.calls, "PutObject")
		return &awss3.PutObjectOutput{}, err
	}
	return &awss3.PutObjectOutput{}, s.call("PutObject")
}
func (s *stubAPI) GetObject(_ context.Context, in *awss3.GetObjectInput, _ ...func(*awss3.Options)) (*awss3.GetObjectOutput, error) {
	s.getIn = in
	if err := s.call("GetObject"); err != nil {
		return nil, err
	}
	return s.getOut, nil
}
func (s *stubAPI) DeleteObject(_ context.Context, in *awss3.DeleteObjectInput, _ ...func(*awss3.Options)) (*awss3.DeleteObjectOutput, error) {
	if err := s.call("DeleteObject"); err != nil {
		return nil, err
	}
	s.deleted = append(s.deleted, aws.ToString(in.VersionId))
	if n := len(s.versions); n > 0 && s.versions[n-1] == aws.ToString(in.VersionId) {
		s.versions = s.versions[:n-1]
	}
	return &awss3.DeleteObjectOutput{}, nil
}

func (s *stubAPI) HeadObject(_ context.Context, in *awss3.HeadObjectInput, _ ...func(*awss3.Options)) (*awss3.HeadObjectOutput, error) {
	if err := s.call("HeadObject"); err != nil {
		return nil, err
	}
	if len(s.versions) == 0 {
		return nil, notFoundHTTP(404)
	}
	return &awss3.HeadObjectOutput{VersionId: aws.String(s.versions[len(s.versions)-1])}, nil
}
func (s *stubAPI) DeleteBucket(_ context.Context, _ *awss3.DeleteBucketInput, _ ...func(*awss3.Options)) (*awss3.DeleteBucketOutput, error) {
	return &awss3.DeleteBucketOutput{}, s.call("DeleteBucket")
}

type stubPresigner struct {
	calls int
	in    *awss3.PutObjectInput
	opts  awss3.PresignPostOptions
}

func (s *stubPresigner) PresignPostObject(_ context.Context, in *awss3.PutObjectInput, fns ...func(*awss3.PresignPostOptions)) (*awss3.PresignedPostRequest, error) {
	s.calls++
	s.in = in
	for _, f := range fns {
		f(&s.opts)
	}
	return &awss3.PresignedPostRequest{URL: "https://s3.example/" + testBucket, Values: map[string]string{"key": aws.ToString(in.Key), "policy": "p"}}, nil
}

var fixedNow = time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)

func newStub(region string) (*Provider, *stubAPI, *stubPresigner) {
	a := &stubAPI{errs: map[string]error{}}
	ps := &stubPresigner{}
	return newWithAPI(a, ps, Options{Region: region, Now: func() time.Time { return fixedNow }}), a, ps
}

var allSteps = []string{"CreateBucket", "PutPublicAccessBlock", "PutBucketEncryption", "PutBucketVersioning", "PutBucketLifecycleConfiguration", "PutBucketCors", "PutBucketLogging"}

func TestEnsureBucketOrder(t *testing.T) {
	p, a, _ := newStub("eu-west-1")
	tpl := bucket.Baseline("https://app.example")
	tpl.LogBucket = "acme-logs"
	if err := p.EnsureBucket(context.Background(), testBucket, tpl); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.calls, allSteps) {
		t.Fatalf("calls = %v", a.calls)
	}
	if a.create.CreateBucketConfiguration == nil || a.create.CreateBucketConfiguration.LocationConstraint != "eu-west-1" {
		t.Fatalf("location = %+v", a.create.CreateBucketConfiguration)
	}
	rules := a.lifecycle.LifecycleConfiguration.Rules
	if len(rules) != 2 || aws.ToInt32(rules[0].NoncurrentVersionExpiration.NoncurrentDays) != int32(tpl.NoncurrentDays) ||
		aws.ToString(rules[1].Filter.Prefix) != bucket.IncomingPrefix || aws.ToInt32(rules[1].Expiration.Days) != int32(tpl.IncomingDays) {
		t.Fatalf("lifecycle = %+v", rules)
	}
	r := a.cors.CORSConfiguration.CORSRules[0]
	if !reflect.DeepEqual(r.AllowedOrigins, []string{tpl.Origin}) || !reflect.DeepEqual(r.AllowedMethods, bucket.CORSMethods) {
		t.Fatalf("cors = %+v", r)
	}
	le := a.logging.BucketLoggingStatus.LoggingEnabled
	if aws.ToString(le.TargetBucket) != "acme-logs" || aws.ToString(le.TargetPrefix) != testBucket+"/" {
		t.Fatalf("logging = %+v", le)
	}
}

func TestEnsureBucketPrivateBlocksAll(t *testing.T) {
	p, a, _ := newStub("")
	if err := p.EnsureBucket(context.Background(), testBucket, bucket.Baseline("https://app.example")); err != nil {
		t.Fatal(err)
	}
	c := a.block.PublicAccessBlockConfiguration
	if !aws.ToBool(c.BlockPublicAcls) || !aws.ToBool(c.IgnorePublicAcls) || !aws.ToBool(c.BlockPublicPolicy) || !aws.ToBool(c.RestrictPublicBuckets) {
		t.Fatalf("block = %+v", c)
	}
	if a.policy != nil {
		t.Fatalf("private bucket got a policy: %s", aws.ToString(a.policy.Policy))
	}
}

func TestEnsureBucketPublic(t *testing.T) {
	p, a, _ := newStub("")
	tpl := bucket.Baseline("https://app.example")
	tpl.PublicPrefixes = []string{"photos/", "files/"}
	if err := p.EnsureBucket(context.Background(), testBucket, tpl); err != nil {
		t.Fatal(err)
	}
	want := []string{"CreateBucket", "PutPublicAccessBlock", "PutBucketPolicy", "PutBucketEncryption", "PutBucketVersioning", "PutBucketLifecycleConfiguration", "PutBucketCors"}
	if !reflect.DeepEqual(a.calls, want) {
		t.Fatalf("calls = %v", a.calls)
	}
	c := a.block.PublicAccessBlockConfiguration
	if !aws.ToBool(c.BlockPublicAcls) || !aws.ToBool(c.IgnorePublicAcls) || aws.ToBool(c.BlockPublicPolicy) || aws.ToBool(c.RestrictPublicBuckets) {
		t.Fatalf("block = %+v", c)
	}
	var pol struct {
		Statement []struct {
			Effect, Principal string
			Action            any
			Resource          []string
		}
	}
	if err := json.Unmarshal([]byte(aws.ToString(a.policy.Policy)), &pol); err != nil {
		t.Fatal(err)
	}
	st := pol.Statement
	if len(st) != 1 || st[0].Effect != "Allow" || st[0].Principal != "*" || st[0].Action != "s3:GetObject" ||
		!reflect.DeepEqual(st[0].Resource, []string{"arn:aws:s3:::" + testBucket + "/photos/*", "arn:aws:s3:::" + testBucket + "/files/*"}) {
		t.Fatalf("policy = %s", aws.ToString(a.policy.Policy))
	}
}

func TestEnsureBucketNoLogging(t *testing.T) {
	p, a, _ := newStub("us-east-1")
	if err := p.EnsureBucket(context.Background(), testBucket, bucket.Baseline("https://app.example")); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.calls, allSteps[:6]) {
		t.Fatalf("calls = %v", a.calls)
	}
	if a.create.CreateBucketConfiguration != nil {
		t.Fatalf("location = %+v", a.create.CreateBucketConfiguration)
	}
}

func TestEnsureBucketAlreadyOwned(t *testing.T) {
	p, a, _ := newStub("")
	a.errs["CreateBucket"] = &types.BucketAlreadyOwnedByYou{}
	tpl := bucket.Baseline("https://app.example")
	for i := 0; i < 2; i++ {
		if err := p.EnsureBucket(context.Background(), testBucket, tpl); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(a.calls, append(append([]string(nil), allSteps[:6]...), allSteps[:6]...)) {
		t.Fatalf("calls = %v", a.calls)
	}
}

func TestEnsureBucketAlreadyExistsIsError(t *testing.T) {
	p, a, _ := newStub("")
	a.errs["CreateBucket"] = &types.BucketAlreadyExists{}
	err := p.EnsureBucket(context.Background(), testBucket, bucket.Baseline("https://app.example"))
	var taken *types.BucketAlreadyExists
	if !errors.As(err, &taken) {
		t.Fatalf("err = %v; want BucketAlreadyExists", err)
	}
	if !reflect.DeepEqual(a.calls, allSteps[:1]) {
		t.Fatalf("calls = %v", a.calls)
	}
}

func TestEnsureBucketStopsOnError(t *testing.T) {
	p, a, _ := newStub("")
	boom := errors.New("boom")
	a.errs["PutBucketVersioning"] = boom
	tpl := bucket.Baseline("https://app.example")
	tpl.LogBucket = "acme-logs"
	err := p.EnsureBucket(context.Background(), testBucket, tpl)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if !reflect.DeepEqual(a.calls, allSteps[:4]) {
		t.Fatalf("calls = %v", a.calls)
	}
}

func TestEnsureBucketRejectsInvalid(t *testing.T) {
	p, a, _ := newStub("")
	if p.EnsureBucket(context.Background(), "Bad_Bucket", bucket.Baseline("https://app.example")) == nil {
		t.Error("bad name accepted")
	}
	if p.EnsureBucket(context.Background(), testBucket, bucket.Baseline("")) == nil {
		t.Error("empty origin accepted")
	}
	if len(a.calls) != 0 {
		t.Fatalf("calls = %v", a.calls)
	}
}

func TestSignUploadPolicy(t *testing.T) {
	p, _, ps := newStub("")
	key := "incoming/" + testUUID
	lim := upload.Limits{MaxBytes: 25 << 20, ContentTypePrefix: "image/"}
	tg, err := p.SignUpload(context.Background(), testBucket, key, lim)
	if err != nil {
		t.Fatal(err)
	}
	if aws.ToString(ps.in.Bucket) != testBucket || aws.ToString(ps.in.Key) != key {
		t.Fatalf("input = %+v", ps.in)
	}
	if ps.opts.Expires != 5*time.Minute {
		t.Fatalf("Expires = %v", ps.opts.Expires)
	}
	want := []any{
		[]any{"content-length-range", 1, int64(25 << 20)},
		[]any{"starts-with", "$Content-Type", "image/"},
	}
	if !reflect.DeepEqual(ps.opts.Conditions, want) {
		t.Fatalf("Conditions = %#v", ps.opts.Conditions)
	}
	if tg.Method != upload.MethodPost || tg.URL != "https://s3.example/"+testBucket || tg.Fields["key"] != key || tg.Fields["policy"] != "p" {
		t.Fatalf("target = %+v", tg)
	}
	if !tg.Expires.Equal(fixedNow.Add(5 * time.Minute)) {
		t.Fatalf("Expires = %v", tg.Expires)
	}
}

func TestSignUploadExactType(t *testing.T) {
	p, _, ps := newStub("")
	lim := upload.Limits{MaxBytes: 100, ContentType: "application/pdf"}
	if _, err := p.SignUpload(context.Background(), testBucket, "incoming/"+testUUID, lim); err != nil {
		t.Fatal(err)
	}
	want := []any{
		[]any{"content-length-range", 1, int64(100)},
		[]any{"eq", "$Content-Type", "application/pdf"},
	}
	if !reflect.DeepEqual(ps.opts.Conditions, want) {
		t.Fatalf("Conditions = %#v", ps.opts.Conditions)
	}
}

func TestSignUploadRejects(t *testing.T) {
	p, _, ps := newStub("")
	if _, err := p.SignUpload(context.Background(), testBucket, "photos/"+testUUID+"/thumb", upload.Limits{MaxBytes: 10, ContentTypePrefix: "image/"}); err == nil {
		t.Error("non-incoming key accepted")
	}
	if _, err := p.SignUpload(context.Background(), testBucket, "incoming/"+testUUID, upload.Limits{ContentTypePrefix: "image/"}); err == nil {
		t.Error("MaxBytes 0 accepted")
	}
	if ps.calls != 0 {
		t.Fatalf("presigner called %d times", ps.calls)
	}
}

func TestSignUploadRealPresigner(t *testing.T) {
	client := awss3.New(awss3.Options{
		Region: "us-east-1",
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "secret"}, nil
		}),
	})
	p := New(client, Options{Region: "us-east-1"})
	max := int64(25 << 20)
	tg, err := p.SignUpload(context.Background(), testBucket, "incoming/"+testUUID, upload.Limits{MaxBytes: max, ContentTypePrefix: "image/"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(tg.URL, "?") {
		t.Fatalf("URL has a query: %s", tg.URL)
	}
	raw, err := base64.StdEncoding.DecodeString(tg.Fields["policy"])
	if err != nil {
		t.Fatal(err)
	}
	var pol struct {
		Conditions []json.RawMessage `json:"conditions"`
	}
	if err := json.Unmarshal(raw, &pol); err != nil {
		t.Fatal(err)
	}
	var sawLen, sawCT, sawKey bool
	for _, c := range pol.Conditions {
		var m map[string]string
		if json.Unmarshal(c, &m) == nil && m["key"] == "incoming/"+testUUID {
			sawKey = true
		}
		var arr []any
		if json.Unmarshal(c, &arr) != nil || len(arr) != 3 {
			continue
		}
		if arr[0] == "content-length-range" && arr[1] == float64(1) && arr[2] == float64(max) {
			sawLen = true
		}
		if arr[0] == "starts-with" && arr[1] == "$Content-Type" && arr[2] == "image/" {
			sawCT = true
		}
	}
	if !sawLen || !sawCT || !sawKey {
		t.Fatalf("policy = %s", raw)
	}
}

func notFoundHTTP(code int) error {
	return &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: code}},
		Err:      errors.New("http"),
	}}
}

func TestGetNotFound(t *testing.T) {
	tests := []struct {
		name string
		err  error
		nf   bool
	}{
		{"NoSuchKey", &smithy.GenericAPIError{Code: "NoSuchKey"}, true},
		{"NotFound", &smithy.GenericAPIError{Code: "NotFound"}, true},
		{"NoSuchBucket", &smithy.GenericAPIError{Code: "NoSuchBucket"}, true},
		{"404", notFoundHTTP(404), true},
		{"AccessDenied", &smithy.GenericAPIError{Code: "AccessDenied"}, true},
		{"403", notFoundHTTP(403), true},
		{"500", notFoundHTTP(500), false},
		{"other", errors.New("other"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, a, _ := newStub("")
			a.errs["GetObject"] = tt.err
			_, _, err := p.Get(context.Background(), testBucket, "photos/"+testUUID+"/thumb")
			if err == nil || errors.Is(err, store.ErrNotFound) != tt.nf {
				t.Fatalf("err = %v, want notFound=%v", err, tt.nf)
			}
		})
	}
}

func TestGetReturnsInfo(t *testing.T) {
	p, a, _ := newStub("")
	a.getOut = &awss3.GetObjectOutput{Body: io.NopCloser(strings.NewReader("x")), ContentType: aws.String("image/jpeg"), ContentLength: aws.Int64(1)}
	rc, info, err := p.Get(context.Background(), testBucket, "photos/"+testUUID+"/thumb")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if info != (store.ObjectInfo{ContentType: "image/jpeg", Size: 1}) {
		t.Fatalf("info = %+v", info)
	}
}

func TestPutNoBucket(t *testing.T) {
	p, a, _ := newStub("")
	a.errs["PutObject"] = &smithy.GenericAPIError{Code: "NoSuchBucket"}
	err := p.Put(context.Background(), testBucket, "photos/"+testUUID+"/thumb", strings.NewReader("x"), store.ObjectInfo{ContentType: "image/jpeg", Size: 1})
	if !errors.Is(err, store.ErrNoBucket) {
		t.Fatalf("err = %v", err)
	}
	if aws.ToString(a.put.ContentType) != "image/jpeg" || aws.ToInt64(a.put.ContentLength) != 1 {
		t.Fatalf("put = %+v", a.put)
	}
}

func TestDeleteMissingIsNil(t *testing.T) {
	for name, tt := range map[string]struct {
		head, get error
		calls     []string
	}{
		"404":          {notFoundHTTP(404), nil, []string{"HeadObject"}},
		"NoSuchBucket": {&smithy.GenericAPIError{Code: "NoSuchBucket"}, nil, []string{"HeadObject"}},
		"403":          {notFoundHTTP(403), &smithy.GenericAPIError{Code: "AccessDenied"}, []string{"HeadObject", "GetObject"}},
		"403 then 404": {notFoundHTTP(403), notFoundHTTP(404), []string{"HeadObject", "GetObject"}},
	} {
		t.Run(name, func(t *testing.T) {
			p, a, _ := newStub("")
			a.errs["HeadObject"] = tt.head
			if tt.get != nil {
				a.errs["GetObject"] = tt.get
			}
			if err := p.Delete(context.Background(), testBucket, "photos/"+testUUID+"/thumb"); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(a.calls, tt.calls) {
				t.Fatalf("calls = %v", a.calls)
			}
		})
	}
}

// A HEAD refused because of the credentials must not pass for a missing
// object: the app would drop its record and leave the file behind.
func TestDeleteRefusedCredentials(t *testing.T) {
	for _, code := range []string{"InvalidAccessKeyId", "ExpiredToken", "SignatureDoesNotMatch", "RequestTimeTooSkewed"} {
		p, a, _ := newStub("")
		a.errs["HeadObject"] = notFoundHTTP(403)
		a.errs["GetObject"] = &smithy.GenericAPIError{Code: code}
		if err := p.Delete(context.Background(), testBucket, "photos/"+testUUID+"/thumb"); err == nil {
			t.Errorf("%s: Delete reported success", code)
		}
		if _, _, err := p.Get(context.Background(), testBucket, "photos/"+testUUID+"/thumb"); err == nil || errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s: Get = %v, want an error that isn't ErrNotFound", code, err)
		}
	}
	// HEAD refused but the object is readable: it is there, so not deleted.
	p, a, _ := newStub("")
	a.errs["HeadObject"] = notFoundHTTP(403)
	a.getOut = &awss3.GetObjectOutput{Body: io.NopCloser(strings.NewReader("x"))}
	if err := p.Delete(context.Background(), testBucket, "photos/"+testUUID+"/thumb"); err == nil {
		t.Error("Delete reported success for an object it can read")
	}
}

func TestDeleteRemovesEveryVersion(t *testing.T) {
	p, a, _ := newStub("")
	a.versions = []string{"v1", "v2", "v3"}
	if err := p.Delete(context.Background(), testBucket, "photos/"+testUUID+"/thumb"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.deleted, []string{"v3", "v2", "v1"}) || len(a.versions) != 0 {
		t.Fatalf("deleted = %v, left = %v", a.deleted, a.versions)
	}
}

func TestDeleteRemovesDeleteMarker(t *testing.T) {
	p, a, _ := newStub("")
	marker := notFoundHTTP(404).(*awshttp.ResponseError)
	marker.Response.Header = http.Header{"X-Amz-Delete-Marker": {"true"}, "X-Amz-Version-Id": {"m1"}}
	a.errs["HeadObject"] = marker
	a.versions = []string{"v1"}
	var calls int
	// HeadObject reports the marker once; after it is deleted, v1 is current.
	p.api = &markerOnce{stubAPI: a, marker: marker, calls: &calls}
	if err := p.Delete(context.Background(), testBucket, "photos/"+testUUID+"/thumb"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.deleted, []string{"m1", "v1"}) {
		t.Fatalf("deleted = %v", a.deleted)
	}
}

type markerOnce struct {
	*stubAPI
	marker error
	calls  *int
}

func (m *markerOnce) HeadObject(ctx context.Context, in *awss3.HeadObjectInput, o ...func(*awss3.Options)) (*awss3.HeadObjectOutput, error) {
	*m.calls++
	if *m.calls == 1 {
		return nil, m.marker
	}
	delete(m.errs, "HeadObject")
	return m.stubAPI.HeadObject(ctx, in, o...)
}

func TestDeleteUnversioned(t *testing.T) {
	p, a, _ := newStub("")
	a.versions = []string{""}
	if err := p.Delete(context.Background(), testBucket, "photos/"+testUUID+"/thumb"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.calls, []string{"HeadObject", "DeleteObject"}) || !reflect.DeepEqual(a.deleted, []string{""}) {
		t.Fatalf("calls = %v, deleted = %v", a.calls, a.deleted)
	}
}

func TestDeleteTooManyVersions(t *testing.T) {
	p, a, _ := newStub("")
	p.api = &stuckVersion{a}
	if err := p.Delete(context.Background(), testBucket, "photos/"+testUUID+"/thumb"); err == nil {
		t.Fatal("no error for a version that never goes away")
	}
}

type stuckVersion struct{ *stubAPI }

func (s *stuckVersion) HeadObject(context.Context, *awss3.HeadObjectInput, ...func(*awss3.Options)) (*awss3.HeadObjectOutput, error) {
	return &awss3.HeadObjectOutput{VersionId: aws.String("v")}, nil
}

func TestDeleteBucket(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		notEmpty bool
		fails    bool
	}{
		{"deleted", nil, false, false},
		{"missing", &smithy.GenericAPIError{Code: "NoSuchBucket"}, false, false},
		{"404", notFoundHTTP(404), false, false},
		{"not empty", &smithy.GenericAPIError{Code: "BucketNotEmpty"}, true, true},
		{"denied", &smithy.GenericAPIError{Code: "AccessDenied"}, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, a, _ := newStub("")
			a.errs["DeleteBucket"] = tt.err
			err := p.DeleteBucket(context.Background(), testBucket)
			if (err != nil) != tt.fails || errors.Is(err, store.ErrBucketNotEmpty) != tt.notEmpty {
				t.Fatalf("err = %v", err)
			}
		})
	}
	p, a, _ := newStub("")
	if p.DeleteBucket(context.Background(), "Bad_Bucket") == nil || len(a.calls) != 0 {
		t.Fatalf("bad name: calls = %v", a.calls)
	}
}

func TestEnsureBucketAllowUnsupported(t *testing.T) {
	notImpl := &smithy.GenericAPIError{Code: "NotImplemented"}
	malformed := &smithy.GenericAPIError{Code: "MalformedXML"}
	tpl := bucket.Baseline("https://app.example")
	tpl.LogBucket = "acme-logs"
	set := func(a *stubAPI) {
		a.errs["PutPublicAccessBlock"] = malformed
		a.errs["PutBucketEncryption"] = notImpl
		a.errs["PutBucketCors"] = notImpl
		a.errs["PutBucketLogging"] = malformed
	}

	p, a, _ := newStub("")
	set(a)
	if err := p.EnsureBucket(context.Background(), testBucket, tpl); err == nil {
		t.Fatal("strict: unsupported step accepted")
	}

	p, a, _ = newStub("")
	p.opts.AllowUnsupported = true
	set(a)
	if err := p.EnsureBucket(context.Background(), testBucket, tpl); err != nil {
		t.Fatalf("allowed: %v", err)
	}
	if !reflect.DeepEqual(a.calls, allSteps) {
		t.Fatalf("calls = %v", a.calls)
	}

	for _, step := range []string{"PutBucketVersioning", "PutBucketLifecycleConfiguration"} {
		p, a, _ = newStub("")
		p.opts.AllowUnsupported = true
		a.errs[step] = notImpl
		if err := p.EnsureBucket(context.Background(), testBucket, tpl); err == nil {
			t.Fatalf("%s skipped; it never may be", step)
		}
	}
	p, a, _ = newStub("")
	p.opts.AllowUnsupported = true
	a.errs["PutBucketCors"] = errors.New("boom")
	if err := p.EnsureBucket(context.Background(), testBucket, tpl); err == nil {
		t.Fatal("a real error was skipped")
	}
}

// xSum is the base64 SHA-256 of "x", as S3 takes it.
const (
	xHex = "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881"
	xB64 = "LXEWQrcmsEQBYnyp+6wy9chTD7GQPMTbAiWHF5IaSIE="
)

func TestPutStreamIsUnsigned(t *testing.T) {
	p, a, _ := newStub("")
	ctx := context.Background()
	key := "files/" + testUUID + "/file"
	if err := p.Put(ctx, testBucket, key, strings.NewReader("x"), store.ObjectInfo{Size: 1}); err != nil {
		t.Fatal(err)
	}
	if a.putOpts != 0 {
		t.Fatalf("seekable body: %d options", a.putOpts)
	}
	if err := p.Put(ctx, testBucket, key, io.MultiReader(strings.NewReader("x")), store.ObjectInfo{Size: 1, SHA256: xHex}); err != nil {
		t.Fatal(err)
	}
	if a.putOpts != 1 {
		t.Fatalf("stream with its SHA256: %d options", a.putOpts)
	}
}

func TestPutSendsSHA256(t *testing.T) {
	ctx := context.Background()
	key := "files/" + testUUID + "/file"
	for name, tc := range map[string]struct {
		body io.Reader
		info store.ObjectInfo
	}{
		"seekable":         {strings.NewReader("x"), store.ObjectInfo{}},
		"seekable, given":  {strings.NewReader("x"), store.ObjectInfo{SHA256: xHex}},
		"stream":           {io.MultiReader(strings.NewReader("x")), store.ObjectInfo{}},
		"stream, given":    {io.MultiReader(strings.NewReader("x")), store.ObjectInfo{SHA256: xHex}},
		"seekable, offset": {func() io.Reader { r := strings.NewReader("yx"); r.Seek(1, io.SeekStart); return r }(), store.ObjectInfo{}},
	} {
		p, a, _ := newStub("")
		if err := p.Put(ctx, testBucket, key, tc.body, tc.info); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := aws.ToString(a.put.ChecksumSHA256); got != xB64 {
			t.Errorf("%s: ChecksumSHA256 = %q, want %q", name, got, xB64)
		}
		if string(a.putBody) != "x" {
			t.Errorf("%s: sent %q, want x", name, a.putBody)
		}
		if tc.info.SHA256 == "" && aws.ToInt64(a.put.ContentLength) != 1 {
			t.Errorf("%s: ContentLength = %d, want 1", name, aws.ToInt64(a.put.ContentLength))
		}
		if a.put.IfNoneMatch != nil {
			t.Errorf("%s: Put sent If-None-Match", name)
		}
	}
}

func TestPutChecksumMismatch(t *testing.T) {
	p, a, _ := newStub("")
	a.errs["PutObject"] = &smithy.GenericAPIError{Code: "BadDigest"}
	err := p.Put(context.Background(), testBucket, "files/"+testUUID+"/file", strings.NewReader("y"), store.ObjectInfo{SHA256: xHex})
	if !errors.Is(err, store.ErrChecksumMismatch) {
		t.Fatalf("err = %v", err)
	}
}

func TestCreate(t *testing.T) {
	ctx := context.Background()
	key := "cards/" + xHex
	p, a, _ := newStub("")
	if err := p.Create(ctx, testBucket, key, strings.NewReader("x"), store.ObjectInfo{ContentType: "application/json"}); err != nil {
		t.Fatal(err)
	}
	if aws.ToString(a.put.IfNoneMatch) != "*" || aws.ToString(a.put.ChecksumSHA256) != xB64 {
		t.Fatalf("put = %+v", a.put)
	}

	a.errs["PutObject"] = &smithy.GenericAPIError{Code: "PreconditionFailed"}
	if err := p.Create(ctx, testBucket, key, strings.NewReader("x"), store.ObjectInfo{}); !errors.Is(err, store.ErrExists) {
		t.Fatalf("412: %v", err)
	}
	if err := p.Put(ctx, testBucket, key, strings.NewReader("x"), store.ObjectInfo{}); errors.Is(err, store.ErrExists) {
		t.Fatalf("Put mapped a 412 to ErrExists")
	}
	a.errs["PutObject"] = notFoundHTTP(412)
	if err := p.Create(ctx, testBucket, key, strings.NewReader("x"), store.ObjectInfo{}); !errors.Is(err, store.ErrExists) {
		t.Fatalf("bare 412: %v", err)
	}
	delete(a.errs, "PutObject")

	t.Log("a 409 conflict is sent again from the start of the body")
	conflict := &smithy.GenericAPIError{Code: "ConditionalRequestConflict"}
	a.puts, a.putSeq = 0, []error{conflict, conflict, &smithy.GenericAPIError{Code: "PreconditionFailed"}}
	if err := p.Create(ctx, testBucket, key, io.MultiReader(strings.NewReader("x")), store.ObjectInfo{}); !errors.Is(err, store.ErrExists) {
		t.Fatalf("409, 409, 412: %v", err)
	}
	if a.puts != 3 || string(a.putBody) != "x" {
		t.Fatalf("%d puts, last body %q", a.puts, a.putBody)
	}
	a.puts, a.putSeq = 0, []error{conflict, nil}
	if err := p.Create(ctx, testBucket, key, strings.NewReader("x"), store.ObjectInfo{}); err != nil || a.puts != 2 {
		t.Fatalf("409 then ok: %v after %d puts", err, a.puts)
	}
	a.puts, a.putSeq = 0, []error{conflict, conflict, conflict, conflict, conflict, conflict}
	if err := p.Create(ctx, testBucket, key, strings.NewReader("x"), store.ObjectInfo{}); err == nil || errors.Is(err, store.ErrExists) || a.puts != createAttempts {
		t.Fatalf("409s: %v after %d puts", err, a.puts)
	}
	a.puts, a.putSeq = 0, []error{conflict, nil}
	if err := p.Create(ctx, testBucket, key, io.MultiReader(strings.NewReader("x")), store.ObjectInfo{SHA256: xHex}); err == nil || a.puts != 1 {
		t.Fatalf("a stream with its SHA256 was resent: %v after %d puts", err, a.puts)
	}
}

func TestGetSHA256(t *testing.T) {
	for name, tc := range map[string]struct {
		b64  *string
		typ  types.ChecksumType
		want string
	}{
		"full object": {aws.String(xB64), types.ChecksumTypeFullObject, xHex},
		"untyped":     {aws.String(xB64), "", xHex},
		"composite":   {aws.String(xB64), types.ChecksumTypeComposite, ""},
		"none":        {nil, "", ""},
		"malformed":   {aws.String("abc"), "", ""},
	} {
		p, a, _ := newStub("")
		a.getOut = &awss3.GetObjectOutput{Body: io.NopCloser(strings.NewReader("x")), ChecksumSHA256: tc.b64, ChecksumType: tc.typ}
		_, info, err := p.Get(context.Background(), testBucket, "cards/"+xHex)
		if err != nil {
			t.Fatal(err)
		}
		if info.SHA256 != tc.want {
			t.Errorf("%s: SHA256 = %q, want %q", name, info.SHA256, tc.want)
		}
		if a.getIn.ChecksumMode != types.ChecksumModeEnabled {
			t.Errorf("%s: Get did not ask for checksums", name)
		}
	}
}

func TestInvalidKeyNoCall(t *testing.T) {
	p, a, _ := newStub("")
	ctx := context.Background()
	if _, _, err := p.Get(ctx, testBucket, "../x"); err == nil {
		t.Error("Get accepted ../x")
	}
	if err := p.Put(ctx, testBucket, "../x", strings.NewReader(""), store.ObjectInfo{}); err == nil {
		t.Error("Put accepted ../x")
	}
	if err := p.Delete(ctx, testBucket, "../x"); err == nil {
		t.Error("Delete accepted ../x")
	}
	if len(a.calls) != 0 {
		t.Fatalf("calls = %v", a.calls)
	}
}

func TestPublicURL(t *testing.T) {
	key := "photos/" + testUUID + "/web"
	for _, tt := range []struct {
		o    Options
		want string
	}{
		{Options{Region: "eu-west-1", PublicPrefixes: []string{"photos/"}}, "https://" + testBucket + ".s3.eu-west-1.amazonaws.com/" + key},
		{Options{PublicPrefixes: []string{"photos/"}}, "https://" + testBucket + ".s3.us-east-1.amazonaws.com/" + key},
		{Options{PublicPrefixes: []string{"photos/"}, PublicBaseURL: "https://cdn.example.com/"}, "https://cdn.example.com/" + key},
		{Options{PublicPrefixes: []string{"photos/"}, PublicBaseURL: "http://localhost:9000/{bucket}"}, "http://localhost:9000/" + testBucket + "/" + key},
	} {
		p := newWithAPI(&stubAPI{}, &stubPresigner{}, tt.o)
		if got, err := p.PublicURL(testBucket, key); err != nil || got != tt.want {
			t.Errorf("%+v: PublicURL = %q, %v; want %q", tt.o, got, err, tt.want)
		}
	}
	p := newWithAPI(&stubAPI{}, &stubPresigner{}, Options{PublicPrefixes: []string{"photos/"}})
	for _, k := range []string{"files/" + testUUID + "/file", "incoming/" + testUUID, "photosx/a"} {
		if _, err := p.PublicURL(testBucket, k); !errors.Is(err, store.ErrNotPublic) {
			t.Errorf("%s: %v", k, err)
		}
	}
	if _, err := p.PublicURL(testBucket, "photos/../x"); err == nil {
		t.Error("unclean key accepted")
	}
	if _, err := newWithAPI(&stubAPI{}, &stubPresigner{}, Options{}).PublicURL(testBucket, key); !errors.Is(err, store.ErrNotPublic) {
		t.Errorf("no prefixes: %v", err)
	}
}
