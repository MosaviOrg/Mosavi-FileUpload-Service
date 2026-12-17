# Mosavi-FileUpload-Service

The file upload / download service of the Mosavi messaging app. It is a Go HTTP service (Gin + uber/fx) that:

- issues S3 presigned multipart-upload URLs, so clients upload file parts straight to an S3 bucket (`/api/v2/upload/*`);
- serves the uploaded files back from S3 (`/api/v2/download/*`) and serves legacy files that are registered in PostgreSQL (`/api/v1/download/*`);
- keeps the upload state of the presigned flow in a DynamoDB table.

Clients do not talk to this service directly. They go through the Mosavi gateway, which verifies the request
signature and passes the caller's public key in the `Pubkey` header. This service **trusts the `Pubkey` header as it is**
(it does not verify any signature itself), so it must only be reachable through such a gateway. Routes under
`/api/v2/internal` are additionally restricted to callers with private-network IP addresses.

Anyone who can connect to the listen address directly can act as any uploader and download without a signature. The
sample listens on `127.0.0.1:8300` (loopback only). To serve a gateway on another host, listen on a private interface
(e.g. `HttpAddress = "10.0.0.5:8300"`) and allow only the gateway's address to that port with a firewall or security
group; never expose the port to the internet.

## Requirements

| Component | Needed for |
|---|---|
| Go 1.26 or newer | building |
| AWS S3 bucket | storage of the presigned-upload flow (`[PresignedUpload] Bucket`) |
| DynamoDB table | upload state of the presigned-upload flow (`[PresignedUpload] DynamoDBTable`), see below |
| AWS credentials | access keys are read from the config file (`AwsAccessKey` / `AwsSecretAccessKey` keys in `[PresignedUpload]` and `[Aws]`) and passed to the AWS SDK as static credentials; the code does not read them from the environment or an instance role |
| AWS region | `[Aws] AwsRegion` (`[Remote] RemoteAwsS3Region` in api mode) and `[PresignedUpload] Region`; an empty value falls back to the AWS SDK's standard resolution (`AWS_REGION`, `AWS_DEFAULT_REGION`, shared config file). Start-up fails when the S3 clients end up with no region |
| PostgreSQL | legacy v1 downloads and file info (`[Sql]`); not used when `[Remote] Mode = "api"` |
| Redis | the `/api/v1/health` check and, optionally, shared counters of the download guard (`[DownloadGuard] Store = "redis"`) |

DynamoDB table (confirmed in `internal/repo/file_metadata.go` and `internal/model/entity/file_metadata.go`):

- partition key `file_id` (String), no sort key; items are read and written by this key only (the key is
  `<file_id>#<uploader tag>` for an uploader's private registration, or the client's `file_id` for a shared
  registration, see below);
- the item attributes are `file_id`, `s3_key`, `bucket`, `file_name`, `file_size`, `content_type`, `upload_id`, `status`
  (`uploading` / `completed`), `total_parts`, `created_at`, `updated_at`, `ttl` (epoch seconds, written while a file is
  `uploading`) and `uploader_pubkey`;
- the service needs `GetItem`, `PutItem` and `UpdateItem` on the table, and, on the bucket, the object and multipart
  operations it calls (get object, create / abort / complete multipart upload, list parts, upload part through presigned URLs).

## Configuration

The service reads `env.toml` from the working directory (viper, TOML). Copy the sample and fill in your values:

```bash
cp env.example.toml env.toml
```

`env.example.toml` lists every key of the configuration structs in `internal/config/config.go` with one line per key.
`env.toml` is ignored by git; never commit real credentials.

`[Basic] SigningKey` signs the legacy v1 download links: whoever knows it can forge a link to any legacy file. Start-up
stops when it is empty, still a `<...>` placeholder, or shorter than 32 characters; generate one with
`openssl rand -hex 32` and keep it (existing links stop working when it changes).

Logging: one line per event on stderr, JSON (`ts`, `level`, `caller`, `msg`; ERROR lines also `stacktrace`), or console
text when `[Basic] Env = "debug"`. The level is `[Basic] LogLevel` (`debug`, `info`, `warn`, `error`; default `info`);
the environment variable `LOG_LEVEL` overrides it. At `info` the service writes start-up / shutdown lines, one line per
created and per completed upload, refusals worth noticing and every server-side failure (ERROR, with the request id and
the file reference); per-request details, the access line of each request and client mistakes (bad input, unknown
files, clients that disconnect) are written at `debug`. Object keys, file names, presigned URLs, credentials and
client IP addresses are never logged; a `file_id` is shortened to its first 12 characters.

### Who owns an upload (`file_id`) and deduplication

The client chooses the `file_id`. Every registration (DynamoDB record) is bound to the uploader that created it (the
`Pubkey` header): only that uploader can see it, resume it (`/upload/init` returning part URLs) and complete it; nobody
can take it over, also not after it has been idle for a long time. `/upload/check`, `/upload/init` and
`/upload/complete` always use the requester's own registration of a `file_id` first.

**Default: deduplication per uploader only (`[PresignedUpload] CrossUserDedup = false`).** Every upload goes to the
uploader's private registration (record `<file_id>#<tag>`, object `files/<tag>/<file_id><ext>`, where `<tag>` is
derived from the uploader's public key). An uploader who sends the same file again gets its stored copy from
`/upload/check` and does not upload it again. A user never receives or reuses another user's upload: `/upload/check`
answers "does not exist" and `/upload/complete` "upload not found" for files that only other users stored, and
`/upload/init` starts the requester's own upload. Two users sending the same file therefore each upload and store it
(the second sender waits for a full upload instead of skipping it).

**Opt-in: cross-user deduplication (`CrossUserDedup = true`).** The first uploader of a `file_id` creates its shared
registration, stored at `files/<file_id><ext>`. Once it is completed, `/upload/check` and `/upload/complete` return
its path to everyone else who sends the same `file_id`, so they skip the upload and share the stored object. Another
uploader whose `file_id` has a shared registration that it does not get from `/upload/check` (unfinished, or
withheld by `CheckOwnerOnly`) is never refused: `/upload/init` gives it a private registration as above.
`CheckOwnerOnly = true` (only with `CrossUserDedup`) returns the path of a completed shared upload only to its
uploader; other users learn that it exists, upload their own copy and then get that one.

> **Risk of `CrossUserDedup = true`: content poisoning.** The server cannot check that the stored bytes belong to the
> `file_id` (encrypted files are opaque to it), and the Mosavi clients derive the `file_id` from the file content in
> open-source code. Anyone who has a file (or can predict it) can compute its `file_id`, upload other bytes under it
> first, and complete the upload. Every later sender of that file then gets the poisoned object instead of uploading
> their own: recipients cannot decrypt an encrypted file, and plain media is replaced. Enable it only when every
> user who can upload is trusted.

Switching modes does not move or delete objects, and messages already sent keep their download paths. After switching
to the default, a shared registration created by an uploader stays that uploader's own; records created before the
uploader was recorded (no `uploader_pubkey`) belong to nobody and are only handed out with `CrossUserDedup = true`.

Accepted `file_id` values are exactly the forms the Mosavi iOS client sends: 64 lower-case hex characters (the SHA-256
of a plain file, or the id derived from it for an encrypted file), optionally followed by `_thumb` (the thumbnail of a
photo or video), i.e. `^[0-9a-f]{64}(_thumb)?$`. Any other `file_id`, and `/upload/init` without a `Pubkey` header,
are refused with code 4700. A client of your own must use the same form.

### Upload size and clean-up of unfinished uploads

`/api/v2/upload/init` refuses a declared `file_size` above `[PresignedUpload] MaxFileSize` (code 4701). The presigned
part URLs cannot bind the length of a part, so `/api/v2/upload/complete` adds up the sizes of the uploaded parts (S3
`ListParts`, every page) and, when they exceed the declared size or `MaxFileSize`, aborts the multipart upload (S3
deletes its parts) and answers 4701. A completed file is therefore never larger than what was declared and allowed.
When the storage lists a part without its size, the stored size cannot be checked and `/api/v2/upload/complete`
refuses to complete the upload (code 4600; the upload is left for the lifecycle rule below).

Parts of an upload that is never completed stay in the bucket (and are billed) until the multipart upload is aborted.
The service aborts the uploads it refuses at complete, but not uploads that a client abandons. Add a lifecycle rule
to the bucket that aborts unfinished multipart uploads, for example after one day (S3 applies lifecycle rules once a
day; a client that resumes later just starts the upload again):

```bash
# Replaces the bucket's lifecycle configuration: merge this rule into an existing one instead if the bucket has rules.
aws s3api put-bucket-lifecycle-configuration --bucket <your-bucket> --lifecycle-configuration \
  '{"Rules":[{"ID":"abort-unfinished-uploads","Status":"Enabled","Filter":{"Prefix":"files/"},"AbortIncompleteMultipartUpload":{"DaysAfterInitiation":1}}]}'
```

Upload records in DynamoDB carry a `ttl` attribute while they are `uploading` (24 hours after the upload started; it
is removed when the upload completes). Enable time to live on that attribute so abandoned records are deleted too:

```bash
aws dynamodb update-time-to-live --table-name <your-dynamodb-table> \
  --time-to-live-specification "Enabled=true,AttributeName=ttl"
```

### Remote file-info API (`[Remote] Mode = "api"`)

In api mode the service does not use PostgreSQL. To serve a legacy v1 download it asks a remote HTTP API for the file info and then
reads the object from `[Remote] RemoteAwsS3BucketNm`. No separate service for this is included; the remote side must implement the
following (code: `internal/repo/download_file.go`, `internal/util/requestutil/request.go`).

1. Timestamp: `GET {MossApiBaseUrl}{MossApiTimeStampPath}` with header `pubkey: {MossApiRequestPubkey}`. Expected: HTTP 200 and
   `{"data": {"timestamp": <Unix seconds>}}` (the `timestampHandler` of Mosavi-Gateway-Service answers in this shape).
2. File info: `GET {FileInfoEndpoint}?{FileInfoQueryKey}={fileHash}` with headers `Pubkey`, `Timestamp`, `Sign`,
   `Content-Type: application/json` and `X-Request-ID` (trace id). `Sign` is computed as follows:
   - `Data` = the JSON object `{"<FileInfoQueryKey>": "<fileHash>"}`, `Path` = path and query of the request URL;
   - string `Data=<Data>&Method=GET&Path=<Path>&Pubkey=<MossApiRequestPubkey>&Timestamp=<timestamp>&Token=<MossApiRequestToken>`;
   - its hex MD5, hashed with SHA-256, signed with BIP-340 Schnorr using `MossApiRequestPrikey`, hex-encoded.

   Expected: HTTP 200 and `{"code": 0, "msg": "...", "data": {"aws": {"fileHash", "fileHashBeforeConvert", "fileKey", "bucketName",
   "ext", "size"}}}` - the same body as this service's own `GET /api/v1/download/info` in db mode. A missing `aws` object means
   "file not found" (counted by the download guard as a miss); a non-200 status or `code != 0` is a lookup failure. `bucketName` is
   ignored (the object is read from `RemoteAwsS3BucketNm`).

## Database

PostgreSQL tables (`ent` schemas in `internal/ent/schema`) are created automatically at start-up by the ent auto-migration
(`client.Schema.Create`). `[Sql] Path` is used as the `search_path` when it is not empty. The DynamoDB table is not created by the service.

## Build and run

```bash
go generate ./internal/ent   # only needed after changing internal/ent/schema (the generated code is committed)
go build ./...
go run .                      # reads ./env.toml, listens on [Basic] HttpAddress
```

Health checks:

- `GET /health` returns `ok` without touching any dependency;
- `GET /api/v1/health` also checks PostgreSQL (unless `[Remote] Mode = "api"`) and Redis.

Tests: `go test ./...`

## HTTP API

Routes registered in the code (`internal/controller`, `internal/server/http/router`):

| Method | Path | Description |
|---|---|---|
| GET | `/health` | liveness check, returns `ok` |
| GET | `/api/v1/health` | checks PostgreSQL and Redis |
| GET | `/api/v1/monitor` | CPU / memory usage of the host (read from `/proc`) |
| GET | `/api/v1/upload?filePath=&fileHash=` | look up the stored URL of a user's file (needs the `Pubkey` header) |
| GET, HEAD | `/api/v1/download/:pubkey/:secret/:fileHashWithExt` | legacy download by signed link; `secret` is the link signature derived with `[Basic] SigningKey` |
| GET | `/api/v1/download/info` | file info by hash |
| POST | `/api/v2/upload/check` | presigned upload: does the file already exist |
| POST | `/api/v2/upload/init` | presigned upload: start or resume a multipart upload and get part URLs |
| POST | `/api/v2/upload/complete` | presigned upload: complete the multipart upload |
| GET, HEAD | `/api/v2/download/*path` | download a presigned-upload file from S3 (Range requests supported) |
| GET, HEAD | `/api/v2/internal/download/*path` | same, only for callers in private IP ranges |

Download routes are protected by the optional download guard (`[DownloadGuard]`): rate limit per identity and a temporary ban after
repeated misses, answering HTTP 429 with `Retry-After`. There is no generated API document in this repository.

Content types and ranges:

- A new presigned upload (`/api/v2/upload/init`) is stored in S3 with a media type, which `/api/v2/download/*path` returns as
  `Content-Type`: the declared `content_type` when it is an allowed audio / video / image / PDF type, otherwise the type of the
  file name's extension when that is allowed, otherwise `application/octet-stream` (list in `internal/util/file/content_type.go`).
  Streaming players such as AVPlayer on iOS need a real media type to start playback. Objects uploaded before this rule keep
  the type they were stored with.
- Downloads accept a single `bytes` range (`bytes=a-b`, `bytes=a-`, `bytes=-n`) and answer `206` with `Content-Range`; the
  last position is clamped to the object size; an unsatisfiable range answers `416` with `Content-Range: bytes */<size>`;
  another range unit or several ranges are ignored and the whole object is sent with `200`.
- Downloads are streamed from S3: the service reads the object's metadata (S3 `HeadObject`) and then only the bytes it
  sends (a ranged `GetObject` with `If-Match` on the object's ETag), so memory use does not depend on the object size.
  `HEAD` requests read only the metadata. The S3 permissions needed are the same (`s3:GetObject` covers both calls).

## Trademarks

"Mosavi" and the Mosavi logo are trademarks and are not licensed under the AGPL. If you distribute a
modified version or run it as a public service, use your own name and logo so that it cannot be confused with the
official Mosavi service.

## License

Copyright (C) 2026 Mosavi

Mosavi-FileUpload-Service is licensed under the [GNU Affero General Public License v3.0](LICENSE).
