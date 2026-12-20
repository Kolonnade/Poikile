# Any file type and public assets

What changed in milestone 1 ([Any file type and public assets](https://github.com/Kolonnade/Poikile/milestone/1), issues #3–#9), why, and what is left. The README is the reference for how to use it; this note is the background for whoever picks the work up next.

## Summary

Poikile was built for private assets, with every byte served through the app after its resolver allows the request. This update adds two things:

1. **Any file type.** An upload can be signed without knowing its type, and the app sets its own limits on which types and sizes it stores.
2. **Direct from S3.** An opt-in public bucket that anyone with an asset's URL can read straight from S3 or a CDN. Private stays the default and private buckets are unchanged.

## Commits

All on `main`, one per issue:

- `98066ab` #3: Accept uploads of any content type, with app-set limits
- `a19067c` #4: Public buckets: a bucket policy scoped to public key prefixes
- `7ff6513` #5: Store Cache-Control and Content-Disposition with objects
- `04c3e9c` #6: Public URLs from the provider (Direct from S3)
- `1b35ef8` #7: serve: redirect public assets to their public URL
- `5ff2b70` #8: Move assets between private and public buckets; CDN purge
- `ba601e4` #9: README: public assets, amended rules 1, 2, 5 and 9, and IAM

## Any file type (#3)

- `upload.Limits.AnyContentType` is a third type rule beside `ContentTypePrefix` and `ContentType`. Exactly one is set; `MaxBytes` stays required.
- S3 signs it as the POST policy condition `starts-with $Content-Type ""`. The `fs` provider signs an `any` mode and refuses a missing or malformed type.
- A signature can carry one type rule, not a list, so a list of allowed types is enforced after the upload: `process.FileOptions.Allow func(File) error` runs in `StoreFile` after its own checks and before anything is copied. It sees the declared type, the sniffed type and the size, so it can hold a type list, a size per type, or require the bytes to match the declared type. A refusal returns `ErrFileNotAllowed` and deletes the upload.
- `process.AllowTypes(patterns...)` builds an `Allow` from exact types, `type/*` and `*/*`, ignoring case and parameters. It checks only the declared type, which is the client's claim.

## Public assets (#4–#8)

**Separate bucket.** Public assets live in their own bucket, one per owner like private ones (the app picks a kind such as `pub`). A bucket is never switched between private and public; assets are copied between the two.

**Bucket template.** `bucket.Template.PublicPrefixes` (such as `photos/`, `files/`) makes keys under those prefixes readable by anyone. On S3, `EnsureBucket` keeps ACLs blocked, turns off `BlockPublicPolicy` and `RestrictPublicBuckets` for that bucket only, and sets a policy granting anonymous `s3:GetObject` on `arn:aws:s3:::<bucket>/<prefix>*`. There is no `s3:ListBucket`, so rule 4 holds. `incoming/` can never be a public prefix, so an unprocessed upload, with its metadata, is never readable.

**Stored headers.** S3 sends only what is stored with an object, so `store.ObjectInfo` gained `CacheControl` and `ContentDisposition`, stored and returned by all three providers. `fs` writes a JSON header line only when an object has more than a content type, so objects written before this change still read. `StoreFile` stores every file as an attachment (with `FileOptions.Filename` if given); `Pipeline.CacheControl` covers image variants; `process.PublicCacheControl` is `public, max-age=31536000, immutable`, since a key never changes content. The filename helpers moved from `serve` to `store.Attachment` so both share them.

**URLs.** `store.PublicURLer` is an optional interface (`PublicURL(bucket, key)`), not part of `store.Provider`, so other providers keep compiling. The S3 provider takes `Options.PublicPrefixes` and `Options.PublicBaseURL` (a CDN, `http://localhost:9000/{bucket}` for MinIO, or the bucket's own AWS address when empty). `fs` records a public bucket's prefixes in a `.public` file when the bucket is ensured, and `PublicHandler()` serves them for local development. A key outside the prefixes returns `store.ErrNotPublic`.

**serve.** When the resolver returns `Asset{Public: true}`, the handler redirects to the public URL after authorizing, without reading or caching the object, so links handed out earlier keep working. `Config.PublicRedirect` sets the status (302 by default; 301 or 308 once an asset will never be private again). A provider without public URLs, or a key that isn't public, is the same NotFound (rule 3).

**Publishing and unpublishing.** `store.Copy` streams an object to another bucket or provider and lets the app set the copy's headers; it never deletes the source. `serve.DeletePublic` deletes like `serve.Delete`, then calls the app's `Purger` with the public URL so a CDN stops serving it.

## Decisions

- **One public bucket per owner**, not one shared public bucket per app, so an owner's assets can still be deleted together.
- **Public files are allowed**, but always stored as attachments, so they download rather than render.
- **Purge is a function, `serve.DeletePublic`**, not a `serve.Config` field as issue #8 first proposed, because `serve.Delete` takes no `Config`.
- **The S3 provider is told the public prefixes in its options.** S3 can't be asked which prefixes a bucket's policy opens without extra permissions, so the app passes the prefixes its public template uses. The bucket policy, not this check, is what makes an object readable.
- **Rules amended.** Rule 1 and 2 now hold for private assets; a public asset's URL is meant to reach clients and is read without the resolver. Rule 5: a filename never reaches a key, but a file's filename may be stored in its `Content-Disposition`. Rule 9: deleting a public asset also purges the CDN through the app's `Purger`.

## Verified

- `go vet ./...` and `go test ./...` pass on `main`.
- The live S3 tests passed against a local MinIO, first in Docker and again on 2026-12-19 in a Tart Ubuntu VM, including `TestPublicBucket`: an anonymous GET read a photo at its `PublicURL` with its stored `Cache-Control`; a key outside the public prefix, an `incoming/` key and a listing were refused. `TestConformance` covered any-type uploads and their size limit.

- On 2026-12-19 the live tests also passed against real AWS (us-east-1) with `TEST_S3_PROFILE=poikile-test`, a role limited to `poikile-test-*` buckets, in an account with no account-level Block Public Access. `TestConformance` checked the public access block, encryption, versioning, lifecycle and CORS that MinIO skips, and `TestPublicBucket` turned off its own bucket's block and read a photo anonymously at its `https://<bucket>.s3.us-east-1.amazonaws.com/` URL. Both buckets were deleted afterwards. `ListDenied` was skipped (no list check is set for these credentials) and `TestFilesEndToEnd` runs only against an endpoint.

To run them again, with Tart (no Docker needed):

```sh
scripts/minio-tart.sh up
TEST_S3_ENDPOINT=http://127.0.0.1:9000 TEST_S3_ACCESS_KEY=poikiletest \
  TEST_S3_SECRET_KEY=poikiletest-secret go test ./store/s3/ -count=1 -v
scripts/minio-tart.sh down
```

The script builds MinIO from source for linux/arm64, because MinIO no longer publishes free binaries, and reaches it through an ssh tunnel on `127.0.0.1:9000`, because macOS Local Network privacy stops a freshly built test binary from dialing the VM's own address.

## Not yet verified or done

- **AWS account setting.** AWS accounts block public bucket policies by default. If the account-level Block Public Access sets `BlockPublicPolicy` or `RestrictPublicBuckets`, a public bucket's `EnsureBucket` fails. Every private bucket still blocks them itself.
- **Fewer safety headers on public files.** Read straight from S3, a public file gets its stored `Content-Disposition: attachment` but not the `X-Content-Type-Options: nosniff` and `Content-Security-Policy: sandbox` that `serve` adds, because S3 can't store those. A CDN in front can add them.
- **No CDN purge implementation.** `Purger` is a hook; the app writes it for its CDN.
- **Unpublishing can't recall copies** already in browsers or other caches until their `Cache-Control` runs out.
- **Milestone 1 is still open** on GitHub with no open issues left; close it when the work is accepted.
- **Older issues #1 and #2** (files kind, `DeleteBucket`) are still open although both were implemented before this milestone.
