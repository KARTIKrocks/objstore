# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.1.9] - 2026-12-23

### Security

- **GCS** and **Azure**: `golang.org/x/net` v0.58.0 → v0.65.0, which includes the fixes for GO-2026-6603, 6610, 6611, 6612 and 6617 (fixed in v0.60.0)
- **Azure**: `github.com/klauspost/compress` v1.19.2 → v1.20.2, fixing GO-2026-6865 (a panic on two-block frames), pulled in through the Azure SDK

### Added

- `WithSignedContentLength(n)` restricts a `PUT` signed URL to a body of exactly `n` bytes, so whoever holds the URL can't upload more than you approved. S3 (and S3-compatible services) enforce it server-side. The local and memory backends carry it in the signature and return it as `SignedRequest.ContentLength`, which your upload handler must enforce. GCS and Azure can't enforce a size, so `SignedURL` returns `ErrNotImplemented` instead of issuing an unrestricted URL. Upgrade the `s3`, `gcs` and `azure` modules together with the root: an older backend module silently ignores the option

### Changed

- `VerifySignedURL` now rejects URLs whose method, path or content type contains a newline. URLs signed by earlier releases still verify
- **S3**: updated AWS SDK dependencies: `aws-sdk-go-v2` v1.47.0 → v1.51.1, `config` v1.33.5 → v1.34.2, `credentials` v1.20.5 → v1.22.2, `feature/s3/manager` v1.23.7 → v1.23.41, `service/s3` v1.113.1 → v1.119.2, `smithy-go` v1.28.2 → v1.31.2
- **GCS**: updated `cloud.google.com/go/storage` v1.68.0 → v1.72.0 and `google.golang.org/api` v0.298.0 → v0.319.0
- **Azure**: updated `azcore` v1.23.1 → v1.24.1, `azidentity` v1.14.1 → v1.15.0 and `storage/azblob` v1.8.1 → v1.8.4
- CI and `make` now take their tool versions (`golangci-lint`, `goimports`, `govulncheck`) from a shared `common.mk`, and CI fails if that file has drifted from its source

## [0.1.8] - 2026-09-23

### Added

- `WithIfMatch(etag)` Put option for optimistic concurrency: the write succeeds only if the object still has that ETag, otherwise it fails with the new `ErrPreconditionFailed` sentinel (which also matches `ErrNotFound` if the object is gone). Enforced natively on S3, GCS (via generation preconditions), and Azure
- The local and memory backends now populate `FileInfo.ETag` from `Put`, `Stat`, and `List`, and GCS and Azure now return it from `Put` too

### Fixed

- `WithOverwrite(false)` is now atomic on the local (`O_EXCL`), GCS (`DoesNotExist` precondition), and Azure (`If-None-Match: *`) backends. Previously they checked existence and then wrote, so concurrent writers could all succeed
- **Local**: an overwriting `Put` now writes to a temporary file and renames it into place, so a failed or cancelled upload leaves the previous version intact (it used to truncate the file first and then delete it on error) and readers never see a partially written file. The replacement keeps the previous file's permissions, and `List` hides only temp files of the exact generated form `.objstore-tmp-<uuid>`

## [0.1.7] - 2026-09-08

### Changed

- The root module and all backends (`s3`, `gcs`, `azure`) now require Go 1.27 (up from 1.26)
- Replaced the `github.com/google/uuid` dependency with Go 1.27's new standard-library `uuid` package — `uuid.New().String()` is a drop-in match, so `GenerateFileName`/`GenerateHashedPath` are unaffected. The root module now has zero third-party dependencies of its own; `google/uuid` remains an *indirect* dependency of the `s3`/`gcs`/`azure` submodules only, pulled in by their respective cloud SDKs
- Adopted the Go 1.27 idioms `go fix` rewrites automatically wherever they applied cleanly: `for i := range n` instead of `for i := 0; i < n; i++`, `sync.WaitGroup.Go` instead of manual `Add`/`Done` in a goroutine, `strings.SplitSeq`/`CutPrefix` instead of `Split`/`HasPrefix`+`TrimPrefix`, `maps.Copy` instead of a manual copy loop, and `errors.AsType` instead of `errors.As` with a pre-declared variable
- Bumped `golangci-lint` to v2.13.0 and `goimports` to v0.49.0

## [0.1.6] - 2026-08-25

### Added

- **S3**: `Put` now uploads through the AWS SDK's `manager.Uploader`, which transparently switches to a multipart upload once the body exceeds its part size (default 5MiB). Previously every upload went through a single `PutObject` call, capping object size at S3's 5GB limit. With default settings the new ceiling is 10,000 parts × 5MiB ≈ 48.8GB; raise it with `WithUploadPartSize` for larger objects, up to S3's actual 5TB max
- **S3**: new `Config.WithUploadPartSize(bytes)` and `WithUploadConcurrency(n)` to tune the multipart uploader's part size and parallelism independently — useful for lowering its default ~25MiB (5 parts × 5MiB) in-memory buffer on memory-constrained services, or raising the part size to reach larger objects. `New` rejects an `UploadPartSize` below S3's 5MiB minimum with `ErrInvalidConfig` rather than deferring to an opaque SDK error on the first large `Put`
- **S3**: a failed multipart upload is now actively aborted with a fresh, short-lived (10s) context as a fallback, on every failure path including a rejected conditional write. `manager.Uploader`'s own cleanup reuses the context that was passed to `Put`, so when that context is *why* the upload failed (a deadline or cancellation), its abort attempt fails too and the already-uploaded parts are left on S3 accruing storage cost; the fallback abort recovers that case. This runs synchronously — a failed large upload can take up to 10s longer to return — a deliberate trade-off to keep `Put`'s contract that no S3 interaction continues after it returns

### Changed

- **S3**: the temp-file spooling added in `v0.1.4` for unseekable request bodies over plain-HTTP endpoints (e.g. local MinIO) is no longer needed and has been removed — `manager.Uploader` already buffers each part in memory itself, so an unseekable reader works without ever touching disk
- **S3**: the plaintext-endpoint checksum relaxation from `v0.1.4` (needed so a streaming body doesn't get an unsupported trailing checksum over plain HTTP) now also applies to multipart uploads — `manager.Uploader` has its own, separate checksum setting that the client-level relaxation didn't reach, so a multipart upload against a plain-HTTP endpoint could attach a checksum header the endpoint doesn't expect
- **S3**: `FileInfo.ETag` for an object uploaded via multipart (>5MiB) is now S3's composite multipart ETag (`"<hex>-<partcount>"`) rather than a plain content MD5. Objects under 5MiB are unaffected — they still go through a direct `PutObject` and get a plain-MD5 `ETag`. Conditional writes (`WithOverwrite(false)`) are unaffected either way: verified against MinIO that `If-None-Match` is enforced correctly for both the single-`PutObject` and multipart-completion paths

## [0.1.5] - 2026-08-25

### Added

- `Get` now accepts `WithRange(offset, length)` to fetch a byte range instead of the whole object, implemented natively across all five backends (S3 `Range` header, GCS `NewRangeReader`, Azure `HTTPRange`, and direct seeking/slicing for local and memory). A `length <= 0` reads from `offset` through the end of the file. New sentinel error `ErrInvalidRange` for a negative offset or an offset at or beyond the file's end — consistent across backends with the unsatisfiable-range behavior (416/`InvalidRange`) cloud providers already return in that case
- `Get`'s signature grows a variadic `opts ...GetOption` parameter; existing `store.Get(ctx, path)` call sites are unaffected

## [0.1.4] - 2026-07-12

### Fixed

- **Local**: a `LocalConfig` built as a struct literal leaves `FilePermissions`/`DirPermissions` at the zero `os.FileMode`, which the filesystem takes literally as mode `0000`. `NewLocalStorage` now substitutes the defaults (`0644`/`0755`) for unset permissions, so `Put` no longer creates directories and files that nothing — not even the writing process — can open. Configs from `DefaultLocalConfig` were never affected
- **S3**: `Put` with a streaming (unseekable) body now works against a plain-HTTP endpoint such as a local MinIO. The SDK computed a trailing checksum it refuses to send without TLS, and SigV4 over plain HTTP needs a rewindable body to hash; uploads failed with `unseekable stream is not supported without TLS and trailing checksum` or `failed to seek body to start`. Such a body is now spooled to a temp file and checksums are computed only where the operation requires them. Both behaviors apply to `http://` endpoints only — TLS endpoints (AWS, DigitalOcean Spaces) keep streaming uploads and strict checksums unchanged

## [0.1.3] - 2026-06-17

### Added

- **Local & Memory**: `SignedURL` now produces real HMAC-signed URLs when a signing secret is configured (`LocalConfig.WithSigningSecret` / `MemoryStorage.WithSigningSecret`), honoring the `WithMethod`, `WithExpires`, and `WithSignedContentType` options — including `PUT` for uploads — so these backends match the `SignedURL` upload contract the cloud backends already implement
- `VerifySignedURL(rawURL, secret)` validates a local/memory signed URL and returns the authorized method, path, content type, and expiry for an application's own serving/upload handler to enforce
- New sentinel errors `ErrSignatureInvalid` and `ErrSignatureExpired`

### Changed

- **Local & Memory**: `SignedURL` previously returned the unsigned public URL regardless of method (ignoring `WithMethod`/`WithExpires`/`WithSignedContentType`). With no signing secret it still returns the unsigned public URL for `GET` (unchanged), but now returns `ErrNotImplemented` for non-GET methods rather than a misleading unsigned URL

## [0.1.2] - 2026-06-07

### Fixed

- **S3**: `Put` with `WithOverwrite(false)` now performs an atomic conditional write (`If-None-Match: *`) instead of a separate existence check, eliminating a check-then-write race condition (requires an S3-compatible backend that supports conditional writes)
- **S3**: `DeleteMultiple` now surfaces per-object errors returned by the batch delete API instead of silently ignoring them
- **GCS**: `List` now honors pagination (`WithMaxKeys`/`WithToken`) and reports `NextToken`/`IsTruncated` based on the iterator's continuation token rather than the buffered-item count; previously these options were ignored and truncation could be misreported
- **GCS**: sentinel comparisons use `errors.Is` for `storage.ErrObjectNotExist`, and `Put` no longer drops the writer's close error
- **Azure**: `List` no longer requests zero results when no `MaxKeys` limit is set
- **Azure**: `AccountName` is now derived from the connection string so `Copy`, `URL`, and `SignedURL` work with connection-string auth, and these methods return a clear error when the account name is unavailable
- **Local**: filesystem operations (`Get`, `Delete`, `Exists`, `Stat`, `List`, `Copy`, `Move`, `DeleteDir`, and `Put` streaming) now honor `context` cancellation, including an early check in `Put` and mid-stream cancellation in `Copy`/`Move`
- **Memory**: `Move` no longer mutates a stored entry in place, fixing a data race with lock-free `List` snapshots

### Changed

- **Memory**: `Put` reads the body before acquiring the write lock and `List` operates on a snapshot, reducing lock contention
- Config initialization errors across backends are now wrapped with `%w` to preserve the error chain
- **CI**: CodeQL now builds all modules (root, `s3`, `gcs`, `azure`) so every backend is analyzed, and the coverage job runs per-module
- `make coverage` now runs per-module; added a concurrency test for the local backend

## [0.1.1] - 2026-04-01

### Changed

- Bumped AWS SDK dependencies for the S3 backend (`aws-sdk-go-v2`, `config`, `credentials`, `service/s3`)
- Bumped `google.golang.org/api` for the GCS backend
- CI now runs on Go 1.26 only
- Bumped `codecov/codecov-action` from 5 to 6 and added `codecov.yml`

### Fixed

- Fixed Go version badge link in README

## [0.1.0] - 2026-03-16

### Added

- Unified `Storage` interface with `Put`, `Get`, `Delete`, `Exists`, `Stat`, `List`, `Copy`, `Move`, `URL`, `SignedURL`, and `Close` methods
- Local filesystem backend (`objstore.LocalStorage`) with path traversal protection
- AWS S3 backend (`s3.Storage`) with support for S3-compatible services (MinIO, DigitalOcean Spaces, Cloudflare R2, Backblaze B2, Wasabi)
- Google Cloud Storage backend (`gcs.Storage`)
- Azure Blob Storage backend (`azure.Storage`) with shared key, connection string, and default credential auth
- In-memory backend (`objstore.MemoryStorage`) for testing
- `BatchDeleter` interface with implementations for S3 and Azure
- Functional options for `Put`, `List`, and `SignedURL` operations
- Helper functions: `PutBytes`, `PutString`, `GetBytes`, `GetString`, `PutDataURI`, `CopyTo`, `MoveTo`, `DeletePrefix`, `SyncDir`
- Path generation utilities: `GenerateFileName`, `GeneratePath`, `GenerateHashedPath`
- File type detection: `DetectContentType`, `IsImage`, `IsVideo`, `IsAudio`, `IsDocument`
- `FormatSize` for human-readable file sizes
- `ParseDataURI` for data URI handling
- Sentinel errors: `ErrNotFound`, `ErrAlreadyExists`, `ErrInvalidPath`, `ErrPermission`, `ErrNotImplemented`, `ErrInvalidConfig`
- CI with GitHub Actions (test, lint, coverage, CodeQL)
- Dependabot configuration for automated dependency updates
