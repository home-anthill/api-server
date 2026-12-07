# AGENTS.md

Use ASCII hyphen-minus (U+002D, `-`) for minus signs in project files. Replace Unicode minus signs (U+2212) with ASCII hyphen-minus when editing.

Assume the current design and data format in code changes and explanations. Omit legacy compatibility, fallbacks, and migration paths unless the user explicitly requests them.

## Project Overview

**home-anthill/api-server** is the central REST API backend for the home-anthill IoT/home automation platform. It manages homes, rooms, devices (sensors/controllers), user profiles, and real-time device status. Built with Go + Gin, backed by MongoDB, with gRPC for device communication.

## Tech Stack

- **Go 1.26** with Gin web framework
- **MongoDB** (driver v2) with replica set required for tests
- **gRPC/Protobuf** for device communication
- **GitHub OAuth2** for authentication (web + mobile variants)
- **JWT** for API session tokens
- **Zap** structured logging with lumberjack rotation
- **Ginkgo/Gomega** BDD-style integration tests

## Build & Run

```bash
make deps       # Install dev tools (staticcheck, air, shadow, go-cover-treemap)
make build      # Compile protobuf + vet + lint + build binary to ./build/api-server
make run        # Run with Air hot-reload (includes proto + vet + lint)
make test       # Run all tests with coverage (ENV=testing, needs MongoDB with replica set)
make proto      # Regenerate gRPC code from .proto files
make vet        # go vet + shadow analysis
make lint       # staticcheck
```

## Project Structure

```
main.go                    # Entry point
initialization/            # Startup: env loading, router setup, logger config, server construction
auth/                      # Auth middleware and shared OAuth/JWT login helpers
api/                       # HTTP handlers (one file per domain: homes, devices, OAuth flows, etc.)
api/grpc/device/           # gRPC/protobuf definitions for device communication
models/                    # MongoDB document models
db/                        # MongoDB initialization and collection access
utils/                     # Helpers: cookies, JWT, PKCE, random strings, session, HTTP, validation, gRPC, slices
customerrors/              # Custom error wrappers (RegisterError, GrpcSendError)
integration_tests/         # Ginkgo/Gomega integration tests (one per API domain)
testuutils/                # Shared test helpers
public/                    # SPA static assets (served in non-prod environments)
```

## Code Conventions

- **Handler pattern**: Each API domain is a struct with injected dependencies (logger, mongo client, validator) and a `New<Handler>()` constructor returning a pointer. Config values (e.g., JWT key, gRPC target URLs) are resolved at construction time where practical, not repeatedly per request
- **Startup pattern**: `initialization.Start()` returns `(logger, router, mongoClient, error)` for production startup. Integration tests use `initialization.MustStart()` to keep setup concise.
- **Validation**: `go-playground/validator` with struct tags (e.g., `validate:"required,min=1,max=50"`)
- **Error handling**: Custom `ErrorWrapper` in `customerrors/` preserves HTTP status + message + original error. All errors must be checked — never use `_` to discard errors
- **Type assertions**: Always use the two-value `val, ok := ...` form; handle the `!ok` case
- **Session/Auth**: The session stores primitive `profileID` and `githubID` values for web-authenticated browser flows. JWT-protected handlers read authenticated identity from validated claims via `utils.GetProfileFromContext()` or `utils.GetLoggedProfileFromContext()` and re-fetch profile data from DB when fresh profile state is required. Mobile app login, protected API calls, and logout do not establish, require, clear, or renew browser session identity.
- **Logging**: Zap `SugaredLogger` throughout; file logging disabled in test mode
- **Indentation**: Tabs for Go files (see `.editorconfig`)
- **JWT security**: Access tokens are signed with `JWT_PASSWORD`, fixed to HS512, and carry `iss`, `aud`, `sub`, `iat`, `nbf`, `exp`, `profileId`, GitHub ID, `clientType`, and `tokenType=access`. The middleware validates issuer/audience, signing method, bearer prefix, and token type. Validated claims are stored in Gin context under key `"jwt_claims"`. Web tokens additionally require session/JWT identity match; mobile tokens are bearer-only and do not depend on browser session state.
- **Refresh tokens**: Refresh tokens are opaque random strings, not JWTs. Only HMAC-SHA-256 hashes are stored in MongoDB. Refresh-token records include profile, family, client type, creation, expiry, revocation, replacement, and last-use metadata. Rotation is enforced; reuse revokes the token family. `User-Agent` is intentionally not stored or checked.
- **Refresh token cookie — `Path` and Chrome DevTools visibility**: The web `refresh_token` cookie is set with `Path=/api/oauth`, `HttpOnly=true`, and `SameSite=Lax`. This means:
  - The browser sends the cookie to OAuth endpoints, including `POST /api/oauth/refresh` and `POST /api/oauth/logout`; it is never sent to `/api/homes` or `/api/devices`.
  - Chrome DevTools **Application → Cookies** only displays cookies whose `Path` is a prefix of the currently open browser URL. When on `/main` or `/postlogin`, the `refresh_token` cookie is **not visible** in that panel even though it is correctly stored. To see it, navigate the browser to `http://localhost:8082/api/oauth/refresh` — it will then appear.
  - This is a DevTools display-filtering behaviour, **not a bug**. The cookie is present and works correctly.
- **Refresh token cookie — `SameSite=Lax` vs `Strict`**: `SameSite=Strict` causes Chrome to silently drop the cookie during the GitHub OAuth2 callback redirect (a cross-site top-level navigation from `github.com`). `SameSite=Lax` is the correct value: it still blocks the cookie from being sent in cross-site sub-resource requests (CSRF protection), while allowing it to be stored during top-level cross-site navigations such as the OAuth2 redirect.
- **OAuth routes**: OAuth endpoints are grouped under `/api/oauth`: web uses `GET /login`, `GET /callback`, `POST /refresh`, `POST /logout`; mobile uses `GET /app/login`, `GET /app/callback`, `POST /app/exchange-code`, `POST /app/refresh`, `POST /app/logout`.
- **OAuth web login redirect**: `GitHubCallback` redirects to `/postlogin` with the access token as a URL fragment (`#token=...`) so the token is never sent to the server in subsequent requests and does not appear in access logs.
- **Login email allowlist**: `LIMIT_TO_USER_EMAILS` is an optional comma-separated GitHub email allowlist. Empty means unrestricted login; non-empty requires the GitHub email to match one of the trimmed case-insensitive entries.
- **OAuth state values**: Web and mobile GitHub OAuth `state` values are generated with `utils.NewPKCEVerifier()` (128 URL-safe characters from 96 random bytes) and validated with constant-time comparison.
- **OAuth mobile login**: Mobile login uses a separate GitHub OAuth client and a one-time app code. `GET /api/oauth/app/login` requires app PKCE parameters plus an `app_state` value that satisfies PKCE verifier syntax. The browser/OS callback returns `/app/postlogin?code=...&state=...`; the app must verify the returned state and redeem the code with its original PKCE verifier through `/api/oauth/app/exchange-code` before local JWTs and mobile refresh tokens are issued.
- **Mobile app login codes**: App login codes are opaque 128-character base64url strings generated from 96 random bytes. `/api/oauth/app/exchange-code` rejects malformed codes before database lookup.
- **PKCE**: Web login uses a server-generated GitHub PKCE verifier/challenge. Mobile login uses that same server-generated GitHub PKCE pair plus an app-generated PKCE challenge that binds the later app-code exchange to the app instance that started login.
- **Internal HTTP calls**: Use the shared helpers in `utils/http.go` for calls to register/alarm-api services. They apply a bounded timeout, return non-2xx responses as errors, and centralize response-body handling.
- **Internal service URLs**: Device UUIDs, feature UUIDs, and feature names must be escaped with `url.PathEscape` before being appended as path segments for register/alarm-api service URLs.
- **Device deletion cleanup**: `DELETE /api/devices/:id` must clean downstream state before removing api-server's own device/profile/home references: sensor features in `register`, controller features in `api-devices`, and online state plus every feature’s alarm preferences/pending events in `alarm-api`/Redis. There is no true distributed transaction across MongoDB, HTTP, gRPC, and Redis. If downstream cleanup succeeds but the final api-server MongoDB transaction fails, the API returns an error and the client can retry; downstream deletes are idempotent, so retrying is safe.
- **Device value authorization**: `POST /api/devices/:id/values` validates each requested feature against the owned device's enabled controller features before forwarding to gRPC. Do not trust caller-provided feature UUID/name/type alone.
- **Notification device enrichment authorization**: `GET /api/notifications` proxies notification history from the `alarm-api` service, then replaces each notification's `devices` entries with full device documents from api-server's MongoDB `devices` collection. The lookup must filter by both the UUIDs returned by `alarm-api` and the authenticated profile's owned device IDs (`profile.Devices`) so a downstream response cannot cause api-server to expose devices outside the logged-in profile.
- **API token storage**: Profile API tokens are never stored plaintext. `apiTokenHash` is an HMAC-SHA-256 lookup value using `API_TOKEN_HASH_SECRET`; `apiTokenEncrypted` is AES-GCM encrypted using `API_TOKEN_ENCRYPTION_KEY`. Both env vars are mandatory and have no fallback to JWT/refresh secrets.
- **API token rotation**: `POST /api/profiles/:id/tokens` updates the profile, registered sensors, and registered controllers with the new token hash/encrypted token, then calls the `alarm-api` service `PUT /api-token` endpoint with the profile's device/feature UUIDs so Redis online hashes and the FCM lookup move to the new plaintext token even if Redis still contains a stale older token.

## Testing

- Integration tests in `integration_tests/` using Ginkgo/Gomega
- Tests require a running MongoDB instance with replica set
- Test database: `api-server-test` (separate from dev/prod)
- Run with: `make test` (sets `ENV=testing`)
- Test setup uses `initialization.MustStart()`
- Tests run with `-race` (race detector) and `-count=1` (no caching)
- Coverage reports generated in `./coverage/`

## Environment

Copy `.env_template` to `.env` and fill in GitHub OAuth credentials. Key variables:
- `MONGODB_URL` - MongoDB connection string
- `JWT_PASSWORD` - JWT signing secret for access tokens (mandatory)
- `JWT_REFRESH_PASSWORD` - server secret used by refresh-token hashing fallback (mandatory, distinct from `JWT_PASSWORD`)
- `REFRESH_TOKEN_HASH_SECRET` - preferred HMAC secret/pepper for stored refresh-token hashes (optional but recommended)
- `COOKIE_SECRET` - Session cookie signing secret
- `OAUTH2_CLIENTID/SECRETID` - GitHub OAuth for web
- `OAUTH2_APP_CLIENTID/SECRETID` - GitHub OAuth for mobile app
- `OAUTH2_CALLBACK` / `OAUTH2_APP_CALLBACK` - OAuth redirect URLs
- `GRPC_URL` - gRPC target for device service
- `GRPC_TLS` / `CERT_FOLDER_PATH` - gRPC TLS toggle and certificate path
- `HTTP_SERVER` / `HTTP_PORT` / `HTTP_CORS` - Server bind config
- `HTTP_SENSOR_*` / `HTTP_ALARM_*` - External service endpoints
- `HTTP_ALARM_APITOKEN_API` - Internal alarm-api endpoint used when api-server asks alarm-api to update API-token-backed state
- `LIMIT_TO_USER_EMAILS` - Optional comma-separated GitHub email allowlist for login
- `API_TOKEN_HASH_SECRET` - Mandatory HMAC secret/pepper for profile/device API token lookup hashes; startup rejects values shorter than 32 characters
- `API_TOKEN_ENCRYPTION_KEY` - Mandatory 32-byte raw or base64/base64url AES-GCM key for encrypted API token storage
- `INTERNAL_CLUSTER_PATH` - Kubernetes internal service address
- `LOG_FOLDER` - Log file directory

## CI/CD

GitHub Actions (`.github/workflows/docker-image.yml`):
- **Test job**: Go 1.26, MongoDB 8.0 replica set, runs `deps` + `vet` + `lint` + `test`
- **Build job**: Multi-stage Docker build (hardened `alpine-base` runtime image, runs as UID 65534), pushes to `ks89/api-server` on Docker Hub
- Triggers on push to `master`, `develop`, `ft*` branches and semver tags, PRs to `master`/`develop`, and manual `workflow_dispatch`

## Controller command values

Controller gRPC reads and writes use five-second timeouts derived from the HTTP
request context, matching api-devices' command budget. Propagate cancellation;
a timeout cannot prove that an already-submitted MQTT command was not delivered.

Controller command requests require an explicit non-null numeric `value`; zero is
valid. Validate every command against the owned feature's stored specification
(bool 0/1, integer whole values, numeric bounds/step, or list membership) before
forwarding any commands to api-devices. Keep response models and protobuf unchanged.

## Profile device limit and online fan-out

Admission enforces at most 100 devices per profile, including a transaction-local
recheck for concurrent registration. `GET /api/online` therefore sends at most
100 enabled online-feature pairs in its single alarm-api `POST /online/bulk`
request. Keep admission's `MaxDevicesPerProfile`, alarm-api's bulk cap, and this
flow aligned if changing the limit. Legacy over-limit profiles are out of scope.

## Credential rotation boundary

Profile API-token rotation updates backend credentials, not the compiled `API_TOKEN` in deployed firmware. Updating `secrets.h` and reflashing all affected devices after regeneration is expected operator behavior, not a missing feature. MongoDB rotation commits before the alarm-api migration; a later migration failure can return an error after credentials have changed.

## Alarm deletion cleanup

Device deletion calls `DELETE /alarms/{deviceUuid}/features/{featureUuid}` for every feature through the existing `HTTP_ALARM_ALARMS_API` base URL, in addition to sensor/controller and online cleanup. Any downstream error preserves the main device/profile/home references for retry. Alarm preferences, pending-event hashes, and pending-index entries are removed; notification history remains unchanged.

## Redis notification preference contract

Redis DB 3 alarm-settings hashes are the sole source of truth for per-feature
`notificationSilenced`. Do not persist or deserialize a preference from MongoDB
device metadata. Public `GET /api/devices/:id/notification-preferences` returns
an array of `{featureUuid, notificationSilenced}` for all registered features.
Internal `GET /alarms/:deviceUuid/notification-preferences` returns stored Redis
settings; api-server supplies false for absent settings. Writes keep the existing
per-feature PUT routes and require an explicit boolean. Redis errors must remain
errors, never enabled defaults. GUI and Android load preferences in device details
and refresh after writes, including failed writes with an uncertain outcome.
No bulk API, migration, or compatibility fallback is required. Keep device deletion
alarm cleanup and notification-history APIs unchanged.
