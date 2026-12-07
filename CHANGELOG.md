# Changelog

## 6.0.0

### Features

- Return command IDs from controller submissions and expose JWT-protected command status.
- Return registered feature display names in device metadata.
- Include optional LAN and public IP addresses and independent confirmation timestamps in authenticated device metadata.
- Extended the existing sensor device-values API test with `level`, negative fractional `altitude`, `co2`, and fractional `ph`, using explicit mock routes and checking feature UUIDs, values, ordering, and timestamps.
- Extend the existing all-sensors device fixture, explicit HTTP routes, and list-value assertions for `iaq`, `voc`, and `eco2`.
- Renamed the internal online-service connection settings from `HTTP_ONLINE_*` to `HTTP_ALARM_*` while preserving the public `/api/online` API and downstream `/online/` heartbeat route.
- Added `HTTP_ALARM_ALARMS_API` and routed feature notification preferences to the alarm-api service's `/alarms/.../notifications` endpoint while preserving `/online` for heartbeat operations.
- add device feature spec support
- add thermostat `mode` sensor feature
- Added authenticated notification history API `GET /api/notifications` to return the logged
  profile's Redis notification history through the `alarm-api` service without exposing the profile
  API token to clients.
- Added authenticated `PUT /api/devices/:id/features/:featureUuid/notifications` to persist a
  per-feature `notificationSilenced` flag and forward it to the `alarm-api` service for push-alert
  suppression.
- Added authenticated `GET /api/online` to return online statuses for all online-capable devices
  owned by the logged profile, including the matching device and feature metadata.
- Device deletion now cleans up registered sensor documents for each sensor feature and calls the
  alarm-api service using the correct per-feature delete path so Redis online state is removed for
  online sensors.
- Device deletion now calls `api-devices` `DeleteValue` for each controller feature so controller
  documents are cleaned up alongside sensor and online state.
- Device deletion now fails the API request before removing api-server state when downstream
  sensor, controller, or online cleanup cannot be completed.
- Profile API-token rotation now calls the alarm-api service with `PUT /api-token` via
  `HTTP_ALARM_APITOKEN_API`.

### Bug Fixes and Reliability

- Use Redis as the sole source of truth for feature notification preferences. Add device-specific preference reads, require explicit booleans on writes, and remove the MongoDB-backed feature field.
- Clean each feature’s alarm state before removing device/profile/home references using the existing alarm-api URL configuration. Cover multi-feature cleanup and failure/retry behavior; device-test mock servers use temporary ports to coexist with running services.
- Reject missing/null controller command values and validate the whole batch against stored bool, integer, float range/step, and list specifications before forwarding to api-devices. Explicit zero remains valid; add focused unit and HTTP regression tests.
- Align controller value gRPC reads/writes to five seconds and propagate HTTP request cancellation downstream; cover commands completing after one second and cancelled requests.

### Tests

- Added JWT middleware tests for malformed, expired, not-yet-valid, wrongly signed, wrong-issuer, refresh-token, session-mismatch, web-session, and mobile bearer-only access-token paths.
- Added OAuth helper tests for GitHub authorization URL construction, token exchange failures, user fetch validation, endpoint overrides, login-result error handling, and email allowlist rejection before database lookup.
- Added utility tests for PKCE verifier/challenge/app-code validation, refresh-token hashing secret precedence, API token hashing/encryption/decryption error handling, random string generation, validator error formatting, and session/JWT context identity extraction.
- Added startup environment tests for required secrets, OAuth callbacks, invalid/short auth config, `.env` discovery, and `InitEnv` error propagation.
- Added integration coverage for OAuth refresh/logout validation, OAuth callbacks missing code/state, missing profile records, missing owned devices, invalid device UUIDs, and profile API-token load failures across device values, FCM, and token rotation flows.
- Added integration coverage for proxying logged-profile notifications from the mocked `alarm-api`
  service.
- Added integration coverage for updating an owned feature's notification silence preference.
- Added integration coverage for logged-profile online status lookups, empty online-status
  responses, invalid UUID validation, downstream online errors, and invalid online JSON responses.
- Updated profile API-token rotation coverage to assert the alarm-api service receives
  `PUT /api-token`.

### Chores

- update dependencies


## 5.0.0

### OAuth, PKCE, And Login Flows

- **GitHub OAuth was split by client type**: Web and mobile app login now use separate handlers, routes, OAuth client configuration, session keys, and callback flows.
- **OAuth routes were simplified**: Login, callback, refresh, logout, and mobile app exchange endpoints are grouped under `/api/oauth`.
- **`golang.org/x/oauth2` was removed**: GitHub authorization URLs and token exchange are implemented explicitly while preserving standard OAuth2 authorization-code + PKCE semantics.
- **PKCE is enforced with S256**: Web login uses a server-generated GitHub PKCE verifier/challenge. Mobile login uses both a server-generated GitHub PKCE pair and an app-generated PKCE challenge for the app-code exchange.
- **OAuth state and PKCE values are stored in the session**: Callback handlers validate state with constant-time comparison and clear temporary OAuth session values after callback processing.
- **OAuth state entropy was increased**: Web and mobile GitHub OAuth `state` values now use the same 128-character high-entropy format as generated PKCE verifiers.
- **Mobile login uses a one-time app code**: The browser/OS callback returns only a short-lived app code. The app must redeem it with the original PKCE verifier before receiving local JWTs.
- **Mobile login now round-trips app state**: Mobile app login requires an app-provided `app_state`; the callback includes that value alongside the one-time code so the app can validate that the redirect belongs to the login it started.
- **Mobile app login code validation was tightened**: App-code exchange rejects malformed one-time codes before database lookup, and generated app codes use 128-character base64url entropy.
- **GitHub OAuth helpers were centralized**: Authorization URL building, GitHub token exchange, GitHub user fetching, profile creation, and login-result issuance were moved into shared auth utilities where appropriate.
- Hardened `api-server` startup validation to fail closed on missing or weak auth config: JWT secrets, refresh-token hash secret, cookie secret, OAuth client IDs/secrets, OAuth callback URLs, and production `HTTP_CORS=true`
- Startup validation now also requires `API_TOKEN_HASH_SECRET` / `API_TOKEN_ENCRYPTION_KEY`; `API_TOKEN_HASH_SECRET` must be at least 32 characters.

### JWT And Session Security

- **JWTs use standard validation claims**: Issuer, audience, subject, issued-at, not-before, and expiry are included and validated.
- **JWT signing is fixed to HS512**: Callers cannot choose weaker or inconsistent signing algorithms.
- **Access-token type is enforced**: Protected APIs reject tokens unless the JWT explicitly has `tokenType=access`.
- **JWT and session identity must match for web tokens**: Web protected APIs require the session `profileID` and `githubID` to match the validated JWT identity.
- **Session storage was simplified**: The session stores primitive `profileID` and `githubID` values instead of gob-encoded structs.
- **Mobile app auth avoids browser session identity**: Mobile callback, protected API calls, and logout flows do not create, require, clear, or renew browser session identity; mobile clients rely on app-code exchange, bearer JWTs, and explicit refresh-token JSON.
- **Session cookies are signed and encrypted**: Cookie sessions use an authentication key and derived block key so session contents are tamper-protected and not readable by the client.
- **Session lifetime is bounded**: Session `MaxAge` is aligned with the web access-token TTL to avoid accepting stale profile identity longer than the access token.

### Refresh Tokens

- **Refresh tokens are opaque random secrets**: Local refresh tokens are no longer JWTs and are never stored in plaintext.
- **Refresh-token hashes use HMAC-SHA-256**: Stored hashes are peppered with a server secret so a database leak alone is not enough to verify guessed tokens offline.
- **Refresh-token records are persisted**: Refresh tokens are stored with profile, family, client type, creation, expiry, revocation, replacement, and last-use metadata.
- **Refresh-token rotation is enforced**: Each refresh call revokes the old token and issues a new one.
- **Refresh-token reuse triggers family revocation**: Reusing an already-revoked token revokes the full token family.
- **Refresh-token rotation is transactional**: Old-token revocation and new-token insertion happen atomically with majority write concern.
- **Web and mobile refresh flows are separated**: Web uses an HttpOnly refresh cookie; mobile uses an explicit refresh token in JSON.
- **Refresh-token cookie path was corrected**: The web refresh cookie is scoped to `/api/oauth/refresh`.
- **User-Agent binding was removed**: Refresh tokens are no longer checked against or stored with `User-Agent`, because it is not a reliable security boundary and caused brittle client behaviour.
- **Refresh/logout endpoints revoke stored tokens**: Logout revokes the refresh-token family for the presented token and clears session state.

### Database And Indexes

- **Refresh-token indexes were added**: Unique token hash, family lookup, and expiry TTL indexes are ensured.
- **App login code indexes were added**: App login codes have a unique code index and TTL expiry index.
- **Profile uniqueness was hardened**: GitHub profile identity is protected with a unique index.
- **Profile API token storage was hardened**: Profiles store `apiTokenHash` plus AES-GCM `apiTokenEncrypted` instead of plaintext `apiToken`; lookup hashes require `API_TOKEN_HASH_SECRET`, and encryption requires `API_TOKEN_ENCRYPTION_KEY`.
- **Old refresh-token indexes are cleaned up**: Legacy refresh-token expiry index naming is handled during startup.
- **MongoDB startup uses explicit contexts**: Database connection validation and index setup use a startup context with timeout instead of `context.TODO`.
- **Test execution is isolated**: Tests run with `ENV=testing` and use the testing database name.

### API And Authorization Behavior

- **Protected API authorization was tightened**: Requests must provide a valid bearer access token; web requests also require a matching authenticated session.
- **Protected handlers now read validated JWT claims**: JWT-protected handlers use `utils.GetProfileFromContext()` / `utils.GetLoggedProfileFromContext()` instead of reading profile identity directly from the browser session, allowing mobile bearer-token requests to stay session-free.
- **Device value writes validate feature ownership and type**: `POST /api/devices/:id/values` now rejects feature states unless they match enabled controller features on the caller-owned device.
- **Audit logs were reduced**: `clientIP` was removed from audit logs.
- **Sensitive logs were cleaned up**: API tokens and other sensitive values are no longer logged in plaintext.
- **Request size limiting is configured**: The API enforces a maximum request body size.
- **Gin default request logging was avoided**: The router uses explicit middleware instead of Gin's default logger to avoid logging full request details.
- **GitHub login allowlist supports multiple emails**: `SINGLE_USER_LOGIN_EMAIL` was replaced by `LIMIT_TO_USER_EMAILS`, a comma-separated case-insensitive allowlist. Empty means unrestricted login.

### Bug Fixes And Reliability

- **Internal HTTP calls are bounded and status-aware**: Sensor/online helper calls now use a shared client timeout and treat non-2xx downstream responses as errors.
- **Internal service URL path segments are escaped**: Device UUIDs, feature UUIDs, and feature names are path-escaped before calls to sensor/online services.
- **Mobile refresh flow was fixed**: Mobile now uses `/api/oauth/app/refresh`, sends the raw refresh token in JSON, and receives rotated mobile tokens in JSON.
- **Web refresh cookie handling was fixed**: Cookie path and refresh endpoint now match.
- **OAuth callback session cleanup was made explicit**: Temporary OAuth state and PKCE values are cleared in callback handlers.
- **MongoDB transaction boundaries were improved**: External side effects are kept outside transactions where possible, and refresh-token rotation is atomic.
- **Context usage was corrected**: Per-request contexts are used for request-scoped database and network operations instead of stale stored contexts.
- **Startup error handling was made idiomatic**: Environment and database initialization now return errors through startup instead of mixing fatal logs and panics.
- **Timestamp handling was normalized**: Token and OAuth operations now capture `time.Now().UTC()` once per logical operation and derive related timestamps from it.
- **Common Go correctness issues were fixed**: Shadowed errors, unsafe type assertions, ignored errors, nil cursor cleanup, loop-variable pointer aliasing, and deferred resource accumulation were corrected.
- **Data shape issues were fixed**: New homes initialize rooms properly, internal online API fields are hidden, and FCM forwarding includes the required API token.
- **Profile token rotation now propagates credentials**: Regenerating a profile API token updates the profile, registered sensors, and registered controllers, then calls `online` `PUT /api-token` with the profile's device/feature UUIDs so Redis online state and `fcm_by_api_token` do not keep stale plaintext tokens, including cases where Redis was already stale from an earlier partial rotation.

### Code Organization

- **Auth middleware was moved out of `/api`**: Authentication middleware now lives in the auth module.
- **OAuth common behavior was separated**: Common refresh/logout code is separated from GitHub web and mobile login handlers.
- **Utilities were split by responsibility**: Cookie, JWT, PKCE, random string, and session helpers live in dedicated utility files.
- **GitHub OAuth files were renamed and split**: Web and mobile GitHub OAuth flows are in separate files with consistent naming.
- **Internal handler naming was simplified**: OAuth handler types and methods now use clearer names such as `GitHubWebHandler`, `GitHubAppHandler`, `OAuthHandler`, `RefreshMobileToken`, and `RotateAPIToken`.
- **Duplicate helper logic was removed**: Shared OAuth helpers were centralized; small session cleanup helpers were inlined where that made handlers clearer.
- **Duplicate response models were removed**: GitHub OAuth response structs are defined only in the models package.
- **Session helpers were made more idiomatic**: Session helpers accept the `sessions.Session` interface directly instead of a pointer to an interface.
- **ObjectID comparisons were simplified**: ObjectIDs are compared directly instead of converting both sides to hex strings.

### Testing, Tooling, And Infrastructure

- **Test target was hardened**: `make test` runs protobuf generation, vet, shadow checks, staticcheck, race-enabled tests, and coverage generation.
- **Go and MongoDB dependencies were updated**: The project was moved to newer Go and MongoDB driver versions.
- **Docker runtime was hardened**: The runtime image is minimal, runs without the Go toolchain, and uses an unprivileged user.
- **Configuration and logging were cleaned up**: Log folder configuration, logger flushing, explicit startup error propagation, unused imports, unused parameters, and obsolete Makefile targets were cleaned up.
- **Device and online features evolved**: Device assignment, device values, online status, protobuf naming, and feature naming were updated and consolidated.
- Added unit tests for the startup validator to cover valid config, missing OAuth secrets, short cookie secret, and production CORS refusal
