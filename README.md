# Poikile

Private photos and other files on S3-compatible storage, served by your own Go app from a tiered in-memory cache. Assets you choose to publish can be read straight from S3 or a CDN instead.

The painted colonnade of [Kolonnade](https://github.com/Kolonnade). The Stoa Poikile in Athens was a public walkway hung with paintings; this library is where your pictures hang, behind a door only your app opens.

Like [Portiko](https://github.com/Kolonnade/Portiko), the name carries a **K**. It makes the name unique, and the K stands for **key**, as in passkey. Paired with Portiko, the pictures here sit behind a sign-in that opens with a passkey.

> **Status: early.** The packages are here and tested. Releases are tagged from v0.1.0; while the version is 0.x, a minor release may change the API.

## What it does

- **Store** originals and their web and mobile sizes on S3-compatible storage, one bucket per owner, with keys your database chooses. Nothing lists a bucket.
- **Upload** through pre-signed uploads limited to a size and a type: any image, the one type the app declared for a file, or any type at all.
- **Process** the original into display sizes with private metadata removed, including a full-size original re-encoded without its metadata.
- **Keep files** (logs, diffs, JSON, PDFs, archives) as uploaded, after checking their size and sniffing their first bytes, and serve them only as downloads.
- **Serve** every private byte through your app after it authorizes the request, from two LRU caches (recent and older) so browsing old photos never evicts new ones.
- **Publish**, when you turn it on, from a separate public bucket that anyone with an asset's URL can read straight from S3 or a CDN. Private stays the default.
- **Sign in** with passkeys through an optional Portiko adapter (planned). The core doesn't depend on Portiko.

## What it does not do

Poikile never decides who may see an asset. Your app answers that through a resolver, and Poikile only serves what the resolver allows. Making an asset public is the app's decision too: Poikile only gives it a public bucket to copy it to.

## Packages

- `store` — the storage interface, with `s3`, `memory` and `fs` backends.
- `bucket` — one bucket per owner, created and named for you.
- `upload` — pre-signed uploads limited by type and size.
- `process` — the pipeline that turns an upload into its stored sizes, and `StoreFile` for files.
- `process/image` — display sizes with private metadata removed.
- `process/image/imagetest` — test images for the image package.
- `process/clean` — copies an original photo, video or recording without its location and other metadata, and without compressing it again.
- `cache` — the two-tier in-memory LRU cache.
- `serve` — an `http.Handler` that authorizes, caches and streams.
- `meter` — storage and transfer counters (planned).
- `assettest` — a conformance suite for `store` backends.

Import path: `github.com/Kolonnade/Poikile`.

Import these; don't copy them. If you need something that isn't exported, open an issue asking for a public API.

## Files

A file is any upload that isn't re-encoded. The app signs its upload for the exact type it declared (`upload.Limits{ContentType: "application/pdf", MaxBytes: n}`) and then calls `process.StoreFile`, which checks the size, sniffs the first 512 bytes and copies the bytes unchanged to `files/<assetID>/file`. It returns the declared and the sniffed type, so the app can record both and refuse the mismatches it cares about; it refuses a declared raster image whose bytes are not an image itself. The file is stored with `Content-Disposition: attachment` (with `FileOptions.Filename`, if the app passes one), so it downloads rather than renders even when read straight from a public bucket.

When the app doesn't know the type in advance, it signs with `upload.Limits{AnyContentType: true, MaxBytes: n}`. The provider then enforces only the size; the type is whatever the client sends. A signature can carry one type rule, not a list, so the app's own limits go in `FileOptions.Allow`, which `StoreFile` calls with the declared and sniffed types and the size before it copies anything. An error refuses the file with `ErrFileNotAllowed` and deletes the upload. `process.AllowTypes("application/pdf", "text/*")` builds one from a list; write your own to set a size per type or to hold the bytes to the declared type:

```go
f, err := process.StoreFile(ctx, p, bucket, uploadID, assetID, process.FileOptions{
	MaxBytes: 50 << 20,
	Allow: func(f process.File) error {
		if err := process.AllowTypes("application/pdf", "text/*", "application/zip")(f); err != nil {
			return err
		}
		if strings.HasPrefix(f.DeclaredType, "text/") && f.Size > 1<<20 {
			return errors.New("text files are limited to 1 MiB")
		}
		return nil
	},
})
```

Images keep their own path whichever limit signed them: run the image pipeline on an image upload, and `StoreFile` on everything else.

`serve` sends a file with its stored type, `Content-Disposition: attachment` and the filename the app's resolver supplies, `X-Content-Type-Options: nosniff` and `Content-Security-Policy: sandbox`. Only raster images (JPEG, PNG, GIF, WebP, AVIF) are ever inline; SVG and HTML are always attachments. Files larger than `StreamAbove` stream from storage instead of filling the cache.

To keep an image's exact bytes as well as its display sizes, call `StoreFile` with `KeepIncoming` and then run the image pipeline on the same upload.

S3 uploads are pre-signed POSTs, not PUTs: only a POST policy can bound the size. The `fs` provider signs PUTs. Send what `upload.Target.Method` says.

## Create-only writes and SHA-256

`Put` overwrites a key. `Create` writes it only if it holds no object; otherwise it returns `store.ErrExists` and leaves the object as it was. Of two `Create`s of one key at once, exactly one succeeds. On S3 it is a conditional write (`If-None-Match: *`), and a 409 from a racing write is sent again; `memory` checks and writes under one lock; `fs` hard-links the finished file into place, which fails if the key exists.

Every write stores the object's SHA-256, and `Get` returns it in `ObjectInfo.SHA256` as lowercase hex. Pass `SHA256` to `Put` or `Create` and the write fails with `store.ErrChecksumMismatch`, storing nothing, unless the bytes match. On S3 it is the object's own SHA-256 checksum (`x-amz-checksum-sha256`), checked by S3 on write and by the SDK on read. Without a `SHA256`, the S3 provider hashes a seekable body before sending it, and copies a stream to a temporary file to hash it. Objects written before v0.2.0, and uploads sent straight to S3 with a pre-signed POST, return an empty `SHA256`. `store.Copy` keeps the source's hash, so the copy is checked against it.

Together they store objects by content hash:

```go
sum := sha256.Sum256(card)
h := hex.EncodeToString(sum[:])
err := p.Create(ctx, bucket, "cards/"+h, bytes.NewReader(card), store.ObjectInfo{
	ContentType:  "application/json",
	CacheControl: process.PublicCacheControl,
	SHA256:       h,
})
if errors.Is(err, store.ErrExists) {
	// Already stored: the same key means the same bytes.
}
```

## Public assets

Public assets are opt-in, and they never share a bucket with private ones. The app ensures a second bucket per owner (its own kind, such as `pub`) with `PublicPrefixes`:

```go
tpl := bucket.Baseline("https://app.example")
tpl.PublicPrefixes = []string{"photos/", "files/"}
err := p.EnsureBucket(ctx, publicBucket, tpl)
```

On S3 that keeps ACLs blocked, allows a bucket policy, and grants anonymous `s3:GetObject` on those prefixes only. Nobody can list the bucket (rule 4), keys are random UUIDs, and `incoming/` can never be a public prefix, so an upload is never readable before it is processed. A private template blocks all public access as before. Never change a bucket between private and public: copy assets between the two.

AWS accounts block public bucket policies by default. Turn off the account-level Block Public Access settings for bucket policies (`BlockPublicPolicy` and `RestrictPublicBuckets`) before ensuring a public bucket; every private bucket still blocks them itself.

**Headers.** S3 sends only what is stored with an object, so set it when the object is written: `Pipeline.CacheControl` for image variants, `FileOptions.CacheControl` and `Filename` for files. A key never changes content, so `process.PublicCacheControl` (`public, max-age=31536000, immutable`) suits public objects. Image variants are re-encoded and stripped of metadata, so they are safe to show inline; files are always attachments (rule 6).

**URLs.** A provider that can serve a public bucket implements `store.PublicURLer`. The S3 provider takes `Options.PublicPrefixes` (the prefixes your public template uses) and `Options.PublicBaseURL`: a CDN such as `https://cdn.example.com`, a path-style endpoint such as `http://localhost:9000/{bucket}`, or, left empty, the bucket's own `https://{bucket}.s3.<region>.amazonaws.com`. The `fs` provider records a public bucket's prefixes when it is ensured and serves them with `PublicHandler`, for local development. A key outside the public prefixes returns `store.ErrNotPublic`.

**Links already handed out.** When the resolver returns `Asset{Public: true, ...}`, `serve` redirects to the asset's public URL after authorizing, instead of reading or caching it. `Config.PublicRedirect` sets the status: 302 by default, 301 or 308 once an asset will never be private again.

**Publishing and unpublishing.** `store.Copy` copies an object to the other bucket and lets the app set the copy's headers; then the app deletes the old key with `serve.Delete`. To unpublish, delete the public key with `serve.DeletePublic`, which also calls your `Purger` with the public URL so a CDN stops serving it. Nothing can recall a copy a browser or another cache already holds until its `Cache-Control` runs out, so only publish what may stay public.

## Deleting a bucket

`DeleteBucket` removes an empty bucket, for when its owner goes (a room, say). Nothing lists a bucket, so the app empties it first: it deletes every key its database knows, including the `incoming/` keys of uploads it signed, each with `serve.Delete`, which evicts it from the cache first (rule 9), and then calls `DeleteBucket`. A bucket that still holds anything returns `store.ErrBucketNotEmpty`. A missing bucket is not an error, so a deletion job can stop and resume.

Every bucket is versioned, so on S3 `Delete` removes a key for good: it asks `HeadObject` for the current version or delete marker and deletes it by id until the key is gone, without listing. Versioning still keeps what an overwrite replaces, until `Delete` or `NoncurrentDays`.

## IAM

The role that runs `EnsureBucket` needs `s3:CreateBucket`, `s3:PutBucketPublicAccessBlock`, `s3:PutEncryptionConfiguration`, `s3:PutBucketVersioning`, `s3:PutLifecycleConfiguration`, `s3:PutBucketCORS`, with a `LogBucket`, `s3:PutBucketLogging` and, for a public bucket, `s3:PutBucketPolicy`. `DeleteBucket` needs `s3:DeleteBucket`.

The runtime role needs `s3:PutObject` (which `Create`'s conditional write uses too) and `s3:GetObject` (which `HeadObject` uses too), and `s3:DeleteObject` and `s3:DeleteObjectVersion` for `Delete`. It never gets `s3:ListBucket` (rule 4).

## Rules

1. No storage URL for a private asset ever reaches a client, except an upload target. A public asset's URL is meant to.
2. Authorize before cache: every delivery through `serve` goes through the `Resolver`. A public asset's URL, once handed out, is read without it.
3. Every refusal is the same NotFound.
4. Nothing lists a bucket; the provider interface has no List.
5. Keys are server-chosen UUIDs; filenames never reach a key. A file's filename is stored only in its `Content-Disposition`, when the app passes one.
6. Re-encode everything that is displayed inline. Files are stored as uploaded and only ever served as attachments.
7. Never cache errors or NotFound.
8. Byte budgets, not counts.
9. Deletion evicts from every cache tier first, and a public asset's deletion purges the CDN through the app's `Purger`.

Rule 6 used to say "re-encode everything". Re-encoding is what makes inline display safe: the browser renders bytes Poikile wrote, with the metadata gone. Logs, archives and PDFs can't be re-encoded, so they are kept as uploaded, and what keeps them safe instead is that a browser never renders them: an attachment, with nosniff and a sandbox, is saved, not shown.

## Tests

`go test ./...` runs everything that needs no network. The S3 conformance test runs only when `TEST_S3_PROFILE` names an AWS profile, or when `TEST_S3_ENDPOINT`, `TEST_S3_ACCESS_KEY` and `TEST_S3_SECRET_KEY` name an S3-compatible server such as a local MinIO; `TEST_S3_REGION` (default `us-east-1`) and `TEST_S3_BUCKET_PREFIX` (default `poikile-test-`) set where it creates its temporary bucket.

```sh
TEST_S3_ENDPOINT=http://127.0.0.1:9000 TEST_S3_ACCESS_KEY=... TEST_S3_SECRET_KEY=... go test ./store/s3/
```

On a Mac, `scripts/minio-tart.sh up` runs MinIO in a [Tart](https://tart.run) VM at that address, with access key `poikiletest` and secret `poikiletest-secret`; `scripts/minio-tart.sh down` removes it.

Against an endpoint the test builds its provider with `s3.FromStatic(endpoint, accessKey, secretKey, s3.Options{AllowUnsupported: true})`, as a local dev setup should: MinIO doesn't implement the public access block, CORS, access logging, or encryption without a KMS, so `EnsureBucket` skips those steps there. Versioning and lifecycle are always applied. Leave `AllowUnsupported` off on AWS.

`TestPublicBucket` uses the same variables. It ensures a public bucket and reads it with anonymous HTTP requests: a key under a public prefix must be readable at its `PublicURL`, and other keys, `incoming/` and listing must be refused. Against MinIO, `PublicBaseURL` is the endpoint plus `/{bucket}`. On AWS it needs the account-level setting described in [Public assets](#public-assets).

HEIF decoding needs libheif and the `heif` build tag: `go test -tags heif ./...`. The HEIC test reads `process/image/testdata/sample.heic` and skips without it; make one with `heif-enc`.

## License

MIT. See [LICENSE](LICENSE).
