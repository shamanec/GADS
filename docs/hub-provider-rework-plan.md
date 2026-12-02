# Hub ↔ provider communication rework — implementation plan

Status: **Phases 1, 2 and 3 implemented on `feature/agnostic-provider-comms`** (Phase 1 committed as `ce417b448`, Phase 2 as `3df478881`, Phase 3 as `39e241544`). **Phase 4 dropped on 2026-12-02, see §7.** Written against commit `21b16f0a5` (`develop`). The `file:line` references in §3–§6 describe the code before the work started and no longer match.

See §4.7, §5.8 and §6.7 for what each phase actually shipped and where it deviates from the plan.

## 1. Goal

- A provider only makes **outbound** connections, all to the hub URL. The hub never needs a route to a provider.
- A provider has no database access. The hub is the only process that touches storage.
- The hub stores everything in embedded SQLite. A GADS deployment is the binary and a data directory.

## 2. Decisions

| Topic | Decision |
|---|---|
| Transport | Provider dials a WebSocket to the hub, yamux multiplexes it, and the hub's existing HTTP calls to the provider run through yamux streams |
| Direct mode | Removed completely, no fallback |
| Appium | Ordinary HTTP through the control tunnel. No WebSocket per Appium server; a session pool per provider is the escape hatch if interference is measured |
| MJPEG video | Second, stream-only tunnel. JPEG over a WebRTC data channel is Phase 4 |
| WebRTC | Media only. Not used for hub ↔ provider control |
| Provider secret | Per-provider, accepted as `--provider-secret` flag or `GADS_PROVIDER_SECRET` environment variable; the flag wins |
| Device updates | Stay a one-second HTTPS `POST /provider-update`, now authenticated. It is already a separate TCP connection from the tunnels, so it is isolated from tunnel traffic. Not moved onto a WebSocket (see §9.1) |
| Config changes reaching a provider | The `/provider-update` response carries a `config_version`; the provider re-fetches its config when the number changes (see §4.4) |
| Database | Plain SQLite via `modernc.org/sqlite` (pure Go, keeps `CGO_ENABLED=0`). Not PocketBase (see §9.2) |
| Live events | In-process event bus in the hub store layer |
| Mongo migration | Single cut-over release with a `GADS migrate-mongo` command. Migrates configuration and files, **not logs** |
| Hub instances | One |
| Order | Phase 1 → 2 → 3 → 4. Each phase is a separate release |

## 3. Current state

### 3.1 Hub → provider

| Call site | Purpose | How the address is built |
|---|---|---|
| `hub/router/proxy.go:46` `DeviceProxyHandler` | All `/device/:udid/*`: control, MJPEG, WebRTC signalling websockets | `device.Host` in the `Director` (`proxy.go:127`) |
| `hub/router/proxy.go:185` `ProviderProxyHandler` | `/provider/:name/*` | `provider.HostAddress:provider.Port` (`proxy.go:193`) |
| `hub/router/appiumgrid.go:319` | Grid session delete | `device.Host` (`:295`) |
| `hub/router/appiumgrid.go:511` | Grid session create, via `gridSessionClient` | `foundDevice.Host` (`:506`) |
| `hub/router/appiumgrid.go:750` `proxyGridSessionRequest` | Grid per-command proxy | `foundDevice.Host` (`:746`) |
| `hub/router/adb_tunnel.go:66` | `ws.DefaultDialer.Dial` to the provider ADB tunnel | `device.Host` (`:56`) |

- Everything except the ADB tunnel uses `proxyTransport` (`hub/router/proxy.go:29`); `gridSessionClient` and `gridCommandClient` (`appiumgrid.go:46`–`47`) wrap the same transport.
- `LocalHubDevice.Host` (`hub/devices/hub_device.go:31`) is copied from the provider's update payload (`hub/router/routes.go:1589`, `:1522`).
- The provider sets that value at `provider/devices/common.go:277` from `ProviderConfig.HostAddress` and `Port`. Those two fields come from the provider's database record, not from flags.

### 3.2 Provider → hub

- `provider/devices/common.go:150` `updateProviderHub` POSTs `models.ProviderData` to `/provider-update` every second and calls `log.Fatalf` after 30 failures.
- The hub handler is `ProviderUpdate` (`hub/router/routes.go:1556`), registered in the **unauthenticated** block (`hub/router/handler.go:108`). It trusts the nickname in the body and does not check that a device belongs to the sending provider.
- Staleness: the UI treats a device as offline after 3 s without an update (`hub/router/routes.go:634`); the grid reads `LastUpdatedTimestamp` at `appiumgrid.go:839` and `:901`.

### 3.3 Provider → MongoDB

| Call site | What it does | Replacement |
|---|---|---|
| `provider/provider.go:62`–`63` | `db.InitMongo`, `Close` | Removed |
| `provider/provider.go:78`–`86` | Reads / creates the default workspace | Removed; the hub already does this at startup (`hub/hub.go:170`–`187`) |
| `provider/provider.go:234`–`243` | `updateProviderInDB`: `UpdateProviderTimestamp` every second | Hub stamps the provider when it receives `/provider-update` |
| `provider/config/config.go:23` | `GetProvider(nickname)` | `GET /provider-api/config` |
| `provider/config/config.go:40` | `DownloadFile("supervision.p12")` | `GET /provider-api/files/by-name/supervision.p12` |
| `provider/config/config.go:49`, `:51` | WebDriverAgent IPA by id, or legacy by name | `GET /provider-api/files/:id` or by name |
| `provider/config/config.go:61` | Broadcast IPA by id | `GET /provider-api/files/:id` |
| `provider/devices/db.go:23` | `GetProviderDevices`; called at startup (`common.go:284`) and **every second** from `syncDevicesToDB` (`common.go:74`, `:369`) | Device list from the cached config, refreshed on `config_version` change |
| `provider/devices/db.go:32`, `:38`–`:41` | Normalises devices: removed GetStream stream type → GADS H264; empty workspace → default workspace; writes back | Hub does this before returning the config |
| `provider/devices/android_emulator.go:143` | Default workspace lookup for ephemeral devices | `default_workspace_id` in the config payload |
| `provider/devices/ios.go:869`, `android.go:676` | `UpdateDeviceScreenSize` | `POST /provider-api/devices/:udid/screen-size` |
| `provider/devices/common.go:224`–`251` | Creates the capped per-device Appium log collection and its index | Hub creates it lazily on first log for a device |
| `provider/devices/common.go:489`, `:512` | Global and per-device stream settings | In the config payload |
| `provider/logger/logger.go:162`, `:214`–`290` | `mongoHandler`: an slog handler with an async queue that inserts into the `logs` database | Same handler shape, batched `POST /provider-api/logs` |
| `provider/router/appium_plugin.go:32` | `AddAppiumLog(udid, log)` | Same batched log endpoint |
| `provider/router/routes.go:183` | `DownloadFileByID` for stored app install | `GET /provider-api/files/:id` |
| `provider/router/routes.go:632` | `UpdateDeviceStreamSettings` after applying them on the device | `POST /provider-api/devices/:udid/stream-settings` |

How a provider learns about changes today: device configuration is polled from Mongo every second; the provider's own record is read once at startup, so changing it needs a restart.

### 3.4 Hub ↔ MongoDB

- `common/db/`: about 2,400 lines, roughly 90 methods on `MongoStore`, plus generic helpers (`generic.go`) and collection helpers (`collection.go`).
- Collections: `users`, `workspaces`, `providers`, `new_devices`, `device_stream_settings`, `global_settings`, `client_credentials`, `custom_actions`, user favourite actions, tenants; GridFS for files; separate databases `logs` and `appium_logs_new` holding capped collections (`CreateCappedCollectionWithDB(..., 30000, 30)`).
- The Mongo driver leaks outside `common/db`:
  - `hub/auth/secretstore.go`, `secretaudit.go`, `secretcache.go`, `secretaudit_http.go` talk to `*mongo.Database` directly (secret keys and their audit log).
  - `hub/auth/clientcredentials/clientcredentials.go`, `hub/router/secrets.go`, `custom_actions.go` (`:242` uses `GetCollection`), `routes.go`, `workspace.go`, `hub.go` (`mongo.ErrNoDocuments` at `:226`) import the driver.
  - Method signatures take `bson.M` (`UpdateClientCredential`, `UploadFileWithMetadata*`).
  - `common/models/models.go:186`, `:202` use `primitive.DateTime` and `primitive.ObjectID`.
- `hub/hub.go:112`–`256` runs startup migrations and seeding against Mongo (admin user, default tenant and workspace, indexes, stream type backfill).
- `hub/devices/devices.go:162` polls Mongo every second to reconcile devices into `HubDeviceStore`.
- MinIO (`common/minio/client.go`) is optional and independent of Mongo apart from its config record.

### 3.5 Other facts

- The Appium plugin calls the provider at `ProviderUrl`, set in `provider/devices/appium.go:81` from `HostAddress:Port`. These calls are on the provider host.
- `--mongo-db` is a persistent flag on the root command (`main.go:31`), so both hub and provider have it.
- Dependencies already present: `gobwas/ws`, `pion/webrtc/v3`. Go 1.26.
- heliofleet reference code: `provider/ws/client.go` (`ConnectWithRetry`, `reconnectBackoff`, read/write pumps, heartbeat). Its yamux design exists only as a spec in `docs/appium-grid-spec.md`.

## 4. Phase 1 — provider off MongoDB

The hub stays on Mongo and still dials providers directly in this phase. Hub and providers must be upgraded together, because unauthenticated updates stop being accepted.

### 4.1 Provider secret

- **Format:** `gadsp_` + 32 random bytes, base64url. High entropy, so store `sha256(secret)` hex, not bcrypt.
- **Storage:** new field `SecretHash string` (`json:"-" bson:"secret_hash"`) on `models.Provider`.
- **Issuing:** generated in `AddProvider`; returned once in the response. New endpoint `POST /admin/providers/:nickname/regenerate-secret` for existing providers and rotation. The admin UI shows the secret once with a copy button.
- **Provider side:** `--provider-secret` flag and `GADS_PROVIDER_SECRET`; flag wins; fatal at startup if neither is set.
- **Wire format:** `Authorization: Bearer <secret>` and `X-GADS-Provider: <nickname>`.
- **Hub middleware:** `ProviderAuthMiddleware` in `hub/auth/` looks up the provider by nickname, compares hashes with `subtle.ConstantTimeCompare`, and stores the nickname in the gin context. Handlers use the authenticated nickname and ignore any nickname in the body. It applies whether or not `--auth` is enabled.
- **`AddOrUpdateProvider` callers** must preserve `SecretHash` on update, since the admin form will not send it.

### 4.2 Hub endpoints

New group in `hub/router/handler.go`, outside the user-auth block, behind `ProviderAuthMiddleware`. New file `hub/router/provider_api.go`.

| Endpoint | Body / response | Notes |
|---|---|---|
| `GET /provider-api/config` | Response: `ProviderBootstrap` (below) | Runs the normalisation now in `provider/devices/db.go` before answering |
| `POST /provider-update` (moved here) | Body: `models.ProviderData`. Response adds `config_version` | Also calls `UpdateProviderTimestamp`. Rejects device entries whose DB record names another provider |
| `POST /provider-api/devices/:udid/screen-size` | `{ "screen_width": "...", "screen_height": "..." }` | 403 if the device is not this provider's |
| `POST /provider-api/devices/:udid/stream-settings` | `models.DeviceStreamSettings` | Same ownership check |
| `POST /provider-api/logs` | `ProviderLogBatch` (below) | Creates the capped Appium collection and index on first use per UDID; keep an in-memory set of known UDIDs |
| `GET /provider-api/files/:id` | File bytes, `Content-Disposition` with the stored name | Needs a new store method returning an `io.ReadCloser` |
| `GET /provider-api/files/by-name/:name` | File bytes | Same |

```go
// common/models
type ProviderBootstrap struct {
	Provider             Provider                        `json:"provider"`
	Devices              []DBDevice                      `json:"devices"`
	DefaultWorkspaceID   string                          `json:"default_workspace_id"`
	GlobalStreamSettings StreamSettings                  `json:"global_stream_settings"`
	DeviceStreamSettings map[string]DeviceStreamSettings `json:"device_stream_settings"` // keyed by UDID, only devices with overrides
	ConfigVersion        int64                           `json:"config_version"`
}

type ProviderLogBatch struct {
	// Keyed by the collection name the provider logger was created with
	ProviderLogs map[string][]ProviderLog     `json:"provider_logs"`
	// Keyed by device UDID
	AppiumLogs   map[string][]AppiumPluginLog `json:"appium_logs"`
}
```

Store additions in `common/db/file.go`: `OpenFileByID(fileID string) (io.ReadCloser, models.DBFile, error)` and `OpenFileByName(name string) (io.ReadCloser, models.DBFile, error)`. A provider-side insert method for provider logs on the hub (`AddProviderLog(collection, entry)`), since today only the provider writes them.

### 4.3 Provider changes

New package `provider/hubclient`:

```go
type Client struct { /* base URL, nickname, secret, *http.Client */ }

func New(hubAddress, nickname, secret string) *Client
func (c *Client) FetchConfig(ctx context.Context) (models.ProviderBootstrap, error)
func (c *Client) SendUpdate(ctx context.Context, data models.ProviderData) (configVersion int64, err error)
func (c *Client) UpdateScreenSize(ctx context.Context, udid, width, height string) error
func (c *Client) SaveStreamSettings(ctx context.Context, settings models.DeviceStreamSettings) error
func (c *Client) SendLogs(ctx context.Context, batch models.ProviderLogBatch) error
func (c *Client) DownloadFileByID(ctx context.Context, fileID, destDir, localName string) error
func (c *Client) DownloadFileByName(ctx context.Context, name, destDir string) error
```

Downloads write to a temporary file in `destDir` and rename on success. Use a client without a global timeout for downloads (context-controlled), and a 5 s timeout client for the rest.

Per-file changes:

| File | Change |
|---|---|
| `main.go` | Move `--mongo-db` from the root command to the hub command; add `--provider-secret` |
| `provider/provider.go` | Create the hub client first, then config, then logging. Remove `InitMongo`, the default workspace block (`:78`–`:90`) and `updateProviderInDB` |
| `provider/config/config.go` | `SetupConfig` takes the bootstrap payload; the three file helpers call `hubclient`. Keep a package-level `Bootstrap` guarded by a mutex for later refreshes |
| `provider/devices/db.go` | `getDBProviderDevices` returns devices from the cached bootstrap; delete the normalisation and write-backs |
| `provider/devices/common.go` | `syncDevicesToDB` → `syncDevicesFromHub`; runs only when a new bootstrap arrives, not every tick. Remove the Appium log collection block (`:222`–`:252`). `:489`, `:512` read stream settings from the bootstrap. `updateProviderHub` uses `hubclient.SendUpdate`, compares `config_version`, and triggers a refresh; replace `log.Fatalf` with unlimited retry and a log line that is rate-limited |
| `provider/devices/android_emulator.go:143` | Use `Bootstrap.DefaultWorkspaceID` |
| `provider/devices/ios.go:869`, `android.go:676` | `hubclient.UpdateScreenSize` |
| `provider/logger/logger.go` | `mongoHandler` → `hubLogHandler`. Keep the queue, `drain` and `flush`; `flush` sends one `ProviderLogBatch` per flush. Cap the queue (for example 10,000 entries, drop oldest) so an unreachable hub cannot grow memory. Send failures must not log through the same logger |
| `provider/router/appium_plugin.go:32` | Enqueue into the same log sender |
| `provider/router/routes.go:183` | `hubclient.DownloadFileByID` |
| `provider/router/routes.go:632` | `hubclient.SaveStreamSettings` |

After this phase nothing under `provider/` imports `GADS/common/db` or the Mongo driver directly. The driver stays linked into the binary through `common/models` until Phase 3.

### 4.4 Config change propagation

- The hub keeps an `atomic.Int64` config version, initialised from the clock at startup so a hub restart always changes it.
- Bump it in every hub handler that writes devices, providers, workspaces assignment of devices, or global / device stream settings. (In Phase 3 the event bus does this.)
- The version is global, not per provider. An unnecessary re-fetch is cheap; a missed one is a bug.
- The provider re-fetches `GET /provider-api/config` when the number in an update response differs from the last one it applied, then runs `syncDevicesFromHub`.
- Device configuration therefore propagates within about a second, as it does today. Changes to the provider's own record still require a provider restart, as today; the provider logs a warning when it sees its record changed.

### 4.5 Tests and verification

- Unit: middleware (missing header, wrong secret, wrong nickname, correct); ownership checks; `hubclient` against `httptest.Server`; log handler batching, queue cap and behaviour while the hub is down.
- Manual:
  1. Provider host with no route to MongoDB starts and brings devices live.
  2. Provider and Appium logs appear in the hub UI.
  3. WDA and broadcast IPA download; supervision profile download; stored app install.
  4. Changing a device's stream type in the admin UI reprovisions it within seconds.
  5. Stream settings changed from the device page persist across a provider restart.
  6. Stopping the hub for five minutes does not kill the provider; it resumes when the hub returns.
  7. A request to `/provider-update` without a secret gets 401.

### 4.6 Docs

`docs/provider.md`, the three service docs, `README.md`: remove MongoDB from provider setup, add the secret.

### 4.7 As implemented

Where the code differs from §4.1–4.4:

| Planned | Implemented |
|---|---|
| Secret generated in `AddProvider` and by a regenerate endpoint | One path only: `POST /admin/providers/:nickname/secret` (`RegenerateProviderSecret`). The UI offers it in the provider edit dialog. `AddProvider` is unchanged |
| `POST /provider-api/devices` | Not needed. The provider never creates device records; the hub normalises them in `GetProviderBootstrap` |
| `GET /provider-api/files/:id`, `/files/by-name/:name` | `GET /provider-api/files/id/:id`, `GET /provider-api/files/name/:name` |
| Config version bumped in each admin handler | `providerConfigVersionMiddleware` bumps it after any successful non-GET request under `/admin/` |
| `syncDevicesFromHub` runs only when a new bootstrap arrives | Still runs every tick, but only against the cached bootstrap (no I/O). Simpler, and the same goroutine as before |
| `--mongo-db` removed from the provider | Accepted and ignored, marked deprecated, so existing service files keep starting |

Where things live:

- Hub: `hub/auth/provider_auth.go` (secret generation, middleware), `hub/router/provider_api.go` (endpoints, config version), `ProviderUpdate` in `hub/router/routes.go`, route group in `hub/router/handler.go`.
- Store: `SetProviderSecretHash`, `OpenFileByID`, `OpenFileByName`, `AddProviderLogs`, `AddAppiumLogs`, `EnsureAppiumLogCollection`.
- Provider: `provider/hubclient/`, bootstrap cache and accessors in `provider/config/config.go`, `provider/logger/hub_shipper.go` (one shared shipper, 10,000-entry buffer, batches of 500, failed batches re-queued in order).
- UI: `hub-ui/src/components/Admin/Providers/ProviderSecretSection.js`.

Details worth knowing before Phase 2:

- `Provider.SecretHash` has `bson:"secret_hash,omitempty"`. That is what stops the admin form's provider update (a `$set` of the whole struct) from wiping the hash.
- Screen size and stream settings saved by the provider are also written into the provider's cached bootstrap (`CacheDeviceScreenSize`, `CacheDeviceStreamSettings`), because the sync loop copies device fields from that cache every tick.
- Log collection ownership: a provider may write under its own nickname and under UDIDs of its devices. Unknown names are accepted (a device in its first second), names belonging to another provider or its devices are dropped.

Verified live against a throwaway MongoDB: provider start with an unreachable `--mongo-db`, auth rejections, bootstrap, config re-fetch within the same second as an admin device edit, screen size and stream settings persistence, provider and Appium log storage (capped collection and index created by the hub), 3 MB file download by id and by name with identical bytes, and a 40 s hub outage with recovery and delivery of buffered logs.

Not done in Phase 1:

- Swagger files under `docs/` were not regenerated for the new endpoints.
- No run with real devices (Android or iOS setup, WDA download during real provisioning, stored app install on a device).
- The UI change was tested with Jest only, not looked at in a browser.

Unrelated issues noticed along the way (not fixed):

- `GET /device/:udid/info` on the provider panics with `nil Context` for an Android device that was never set up (`GetInstalledAppBundleIDs` calls `exec.CommandContext` with the device's nil context).
- The hub `AuthMiddleware` skips authentication for any path containing `appium`, which includes `/appium-logs`.

## 5. Phase 2 — tunnel, remove direct mode

### 5.1 Shape

```
Provider host                                              Hub (public)

 gin router (full)   ◄─ yamux streams ─ wss /provider-tunnel?class=control   control, Appium, signalling, ADB
 gin router (full)   ◄─ yamux streams ─ wss /provider-tunnel?class=stream    MJPEG and raw device streams
 hubclient           ── HTTPS ────────► /provider-api/*, /provider-update
 127.0.0.1 listener  ◄─ Appium plugin callbacks only
```

- The provider is the yamux **server** on both tunnels: `http.Server{Handler: router}.Serve(session)`. `*yamux.Session` implements `net.Listener`.
- The hub is the yamux **client**: one `session.Open()` per connection the transport asks for.
- Requests arriving through a tunnel are from the hub by construction, so the provider needs no per-request auth on them.

### 5.2 New code

`common/tunnel/wsconn.go` — adapts a `gobwas/ws` connection to a byte-stream `net.Conn` for yamux:

- `Read` pulls the next binary frame with a `wsutil.Reader`, answers pings and handles close frames, and serves bytes from the current frame until it is exhausted.
- `Write` sends one binary frame per call.
- Deadlines and addresses delegate to the underlying connection. Client side masks frames, server side does not (`ws.StateClientSide` / `ws.StateServerSide`).

`common/tunnel/config.go` — shared yamux config: keepalive on at 10 s, `ConnectionWriteTimeout` 10 s, `LogOutput` routed to the GADS logger; larger `MaxStreamWindowSize` (for example 1 MiB) for the `stream` class.

`hub/tunnel/registry.go`:

```go
type Class string

const (
	ClassControl Class = "control"
	ClassStream  Class = "stream"
)

type Registry struct { /* mutex, map[nickname+class]*yamux.Session */ }

// Register stores the session and closes any session it replaces.
func (r *Registry) Register(nickname string, class Class, session *yamux.Session)
// Remove deletes the entry only if it still points at this session.
func (r *Registry) Remove(nickname string, class Class, session *yamux.Session)
func (r *Registry) Connected(nickname string) bool

// HostFor returns the synthetic host the transport dials, e.g.
// "<hex(nickname)>.control.gads-tunnel:80". Hex keeps arbitrary nicknames valid in a URL host.
func HostFor(nickname string, class Class) string
// ClassForPath picks the stream tunnel for android-stream, android-stream-mjpeg,
// ios-stream and ios-stream-mjpeg; everything else is control.
func ClassForPath(path string) Class
// DialContext parses a HostFor address and opens a stream on that session.
// It has the signature http.Transport.DialContext and ws.Dialer.NetDial expect.
func (r *Registry) DialContext(ctx context.Context, network, addr string) (net.Conn, error)
```

The class has to be encoded in the host because `DialContext` only sees the address, and because `http.Transport` pools idle connections per host: control and stream streams must not share a pool.

`hub/router/provider_tunnel.go` — `ProviderTunnelHandler`, registered behind `ProviderAuthMiddleware`:

1. Validate `class`.
2. `ws.UpgradeHTTP`, wrap in `tunnel.Conn`, `yamux.Client(conn, cfg)`.
3. `Register`; block on `<-session.CloseChan()`.
4. On exit `Remove`; if the class is control and no replacement is registered, call `devices.MarkProviderDisconnected(nickname)`.

`provider/tunnel/client.go` — one goroutine per class:

1. Build the URL from the hub address (`http` → `ws`, `https` → `wss`), add the auth headers through `ws.Dialer.Header`.
2. Dial, wrap, `yamux.Server(conn, cfg)`, serve the router on the session until it returns.
3. Reconnect with exponential backoff and jitter, 1 s up to a 30 s cap, reset after a connection that lasted more than a minute. Never exit the process.

### 5.3 Hub changes

| File | Change |
|---|---|
| `hub/router/proxy.go:29` | `proxyTransport.DialContext = tunnelRegistry.DialContext` |
| `hub/router/proxy.go:127` | `req.URL.Host = tunnel.HostFor(device.Device.Provider, tunnel.ClassForPath(path))` |
| `hub/router/proxy.go:186`–`:199` | Check the provider exists, then `HostFor(name, ClassControl)`; drop the address building |
| `hub/router/appiumgrid.go:295`, `:319`, `:506`, `:511`, `:746`, `:754` | Replace `device.Host` with `HostFor(provider, ClassControl)` |
| `hub/router/adb_tunnel.go:56`–`:66` | `ws.Dialer{NetDial: tunnelRegistry.DialContext}` with a `ws://` URL on the synthetic host |
| `hub/router/routes.go:1589`, `:1522` | Stop copying `Host` from the provider payload |
| `hub/devices/hub_device.go:31` | Remove `Host`. Check the hub UI does not read `host` from the device JSON before deleting the field |
| `hub/devices/` | New `MarkProviderDisconnected(nickname)`: for every device of that provider set `Connected=false`, call `ReleaseFromAutomation()` and set `IsAvailableForAutomation=false`, the same steps `ProviderUpdate` takes for a disconnected device (`routes.go:1586`–`:1596`) |
| `hub/router/routes.go:348`, `:404` | Remove `HostAddress` and `Port` validation |
| `common/models/config.go:15`–`16`, `:44` | Remove `Provider.HostAddress`, `Provider.Port`, `ProviderDeviceSync.Host` |
| `hub-ui/src/components/Admin/Providers/useProviderForm.js`, `ProvidersAdministration.js` | Remove the host and port fields; show tunnel status (connected / disconnected) from `Registry.Connected` |

Behaviour to keep in mind:

- `ReverseProxy` handles WebSocket upgrades by taking over the transport connection, which is now a yamux stream. WebRTC signalling and device stream sockets need no code change.
- When a request context is cancelled the transport closes the stream and the provider sees the connection close, as with TCP.
- If no session is registered, `DialContext` returns an error and the existing `ErrorHandler` paths produce the same 5xx responses as an unreachable provider does today.

### 5.4 Provider changes

| File | Change |
|---|---|
| `provider/provider.go:222`–`232` | Replace `r.Run(address)` with: start the two tunnel clients; start a `127.0.0.1:0` listener serving a second router that registers only the `/device/:udid/appium-plugin/*` group (and pprof); store the chosen port |
| `provider/router/handler.go` | Split route registration so the plugin group can be mounted on the local router and the full set on the tunnel router |
| `provider/devices/appium.go:81` | `ProviderUrl` = `http://127.0.0.1:<local port>` |
| `provider/devices/common.go:277`, `runtime.go:108`, `:187` | Remove `SetHost` / `Host` |
| `provider/provider.go:75` | Log the hub URL and tunnel state, not a port |

The provider no longer listens on any non-loopback address.

### 5.5 Deployment notes to document

- TLS terminates at the hub or its reverse proxy; providers use `https://` hub URLs in public deployments.
- The reverse proxy must pass WebSocket upgrades on `/provider-tunnel` and must not buffer. Update `nginx.conf.example`. The 10 s yamux keepalive keeps idle tunnels alive past typical 60 s proxy timeouts.
- Remote users still need TURN for WebRTC video (`docs/webrtc-turn-server-guide.md`).

### 5.6 Risks

- **Head-of-line blocking** on the control tunnel between large Appium responses and other control traffic. Measure with parallel sessions on a lossy link. The fix is several control sessions per provider with devices hashed across them; only `Registry` changes.
- **Hub bandwidth:** MJPEG passes through the hub, as today.
- **Transport pool and dead sessions:** idle pooled streams of a dead session fail on next use. `http.Transport` retries idempotent requests on a fresh connection, but a POST may surface one error. On `Register`, call `proxyTransport.CloseIdleConnections()`.
- **Hub restart** drops every tunnel and in-flight Appium session. This matches today's behaviour, since grid session state is in hub memory.

### 5.7 Tests and verification

- Unit: `wsconn` round trip including frames larger than the read buffer and a ping in the middle; `Registry` replace-and-close and `Remove` not deleting a newer session; `HostFor` / `DialContext` parsing; `ClassForPath`.
- Integration (Go test, no devices): hub mux with the tunnel handler under `httptest`, provider tunnel client serving a stub router. Assert: GET and POST through `proxyTransport`; 100 MB upload and download without buffering (watch memory); WebSocket echo through `ReverseProxy`; 50 concurrent requests; cut the connection and confirm reconnect and that a later request succeeds; a slow reader on the stream tunnel does not delay requests on the control tunnel.
- Manual, with the provider on a different network and no inbound ports:
  1. Remote control with WebRTC video (with TURN) and with MJPEG, Android and iOS.
  2. ADB tunnel.
  3. Appium grid session and direct `/device/:udid/appium` session, including a long test run.
  4. Stored app install and file push / pull.
  5. Pull the provider's network cable: devices go offline in the hub within about 10 s and recover without restarting anything.
  6. Restart the hub: providers reconnect on their own.
  7. Appium run on one device while another device on the same provider streams MJPEG: compare command latency with and without the stream.
  8. `nmap` the provider host: no GADS port is reachable from the LAN.

### 5.8 As implemented

Where the code differs from §5.1–5.4:

| Planned | Implemented |
|---|---|
| `devices.MarkProviderDisconnected` called when the control tunnel drops | Not added. `ProviderUpdate` treats every device of a provider as disconnected while `tunnel.Providers.Reachable(nickname)` is false, which takes effect on the next one-second update. A provider that stops sending updates is covered by the existing staleness checks |
| Tunnel loss marks devices offline immediately | `Reachable` allows a 5 s grace period (`ReconnectGracePeriod`) after the control tunnel is lost, so a network blip does not throw away running automation sessions, which survive on the provider |
| Tunnel status shown from `Registry.Connected` | `models.Provider.Connected` (`json:"connected"`, not persisted) is filled in by `GetProviders`; the provider card shows it. The page loads the list once, so the status is a snapshot |
| Local router keeps pprof | The loopback router serves only `/device/:udid/appium-plugin/*`. pprof stays on the full router, reachable through the hub at `/provider/:name/debug/pprof/` |
| 30 s reconnect cap, reset after one minute up | As planned, plus jitter of up to half the delay |
| Two tunnels: control and stream | Three since 2026-12-02: a `bulk` tunnel carries `/files/push`, `/files/pull` and `/adb-tunnel`, so a large transfer cannot delay device control or Appium traffic. App installs never used the tunnel: the provider downloads the app from the hub over its own HTTPS connection |

Where things live:

- Shared: `common/tunnel/wsconn.go` (`Conn`, the WebSocket-to-byte-stream adapter), `common/tunnel/tunnel.go` (classes, `ClassForPath`, `YamuxConfig`: 10 s keep-alive, 10 s write timeout, 1 MiB window on the stream class).
- Hub: `hub/tunnel/registry.go` (`Providers`, `HostFor`, `DialContext`, `Reachable`), `hub/router/provider_tunnel.go` (`ProviderTunnelHandler`, `providerControlHost`). `proxyTransport.DialContext` is the registry, so the hub cannot dial anything that is not a tunnel address.
- Provider: `provider/tunnel/client.go`; `provider/provider.go` binds `127.0.0.1:0` before devices are set up and stores it with `config.SetLocalAPIURL`; `router.HandleLocalRequests` is the loopback router.
- Removed: `Provider.HostAddress`, `Provider.Port`, `ProviderDeviceSync.Host`, `LocalHubDevice.Host`, the provider's `GetHost`/`SetHost`, and the two form fields in the UI. Old MongoDB provider records still carry `host_address` and `port`; they are ignored on read.

Tests added:

- `common/tunnel/wsconn_test.go`: byte stream across message boundaries (3 MB), no mutation of the writer's buffer, ping answered and text skipped, close frame, yamux with 8 concurrent streams over a real WebSocket.
- `hub/tunnel/registry_test.go`: `HostFor` round trip with free-text nicknames, refusal of non-tunnel addresses, replace-and-close on reconnect, late `Remove` of a replaced session, grace period.
- `hub/router/provider_tunnel_test.go`: the real hub endpoint against the real provider client — GET/POST, 40 MB upload and download with hashes, 60 concurrent requests, WebSocket through `ReverseProxy`, direct WebSocket dial as the ADB handler does it, a stalled video stream not delaying control requests, reconnect after the hub side closes the tunnel.
- Existing hub tests that pointed devices at fake provider servers by host now go through a real in-memory tunnel (`hub/router/fake_provider_tunnel_test.go`).

Verified live with real binaries and a throwaway MongoDB: a provider with a space in its nickname connected both tunnels; `/provider/:name/info` and `/devices` worked through the tunnel; the provider's only listening socket was `127.0.0.1:<port>`, serving the plugin endpoints and 404 for everything else; the tunnel endpoint returned 401 without credentials; the provider reconnected about 3 s after a hub restart; killing the provider was logged by the hub and reflected in `connected`.

Not done in Phase 2:

- No run with real devices. Remote control, WebRTC signalling, MJPEG video, the ADB tunnel and Appium sessions have only been exercised through the tunnel with stub handlers in tests.
- No test from a genuinely different network or through a TLS reverse proxy. The `nginx.conf.example` location block is untested.
- No measurement of Appium latency while a video stream runs (§5.6 head-of-line risk).
- Swagger files not regenerated.
- The UI changes were checked with Jest and ESLint only, not in a browser.

Known gaps:

- Two provider processes started with the same nickname and secret replace each other's tunnels in a loop. Nothing detects or reports this.
- `ProviderProxyHandler` flushes a 200 before proxying, so a request to a disconnected provider returns 200 with an empty body. This predates the rework.

## 6. Phase 3 — hub from MongoDB to SQLite

### 6.1 Step 3a — remove driver leakage (still on Mongo, shippable alone)

1. Add `db.ErrNotFound`; return it from store methods and replace `mongo.ErrNoDocuments` checks in `hub/`.
2. Move secret keys and their audit log behind store methods; `auth.NewSecretStore` takes the store, not `*mongo.Database`.
3. Replace `bson.M` parameters with typed structs (`UpdateClientCredential`, `UploadFileWithMetadata*`).
4. Replace `hub/router/custom_actions.go:242` `GetCollection` use with a store method.
5. Replace `primitive.DateTime` and `primitive.ObjectID` in `common/models/models.go` with `time.Time` and `string`, keeping the JSON shape the UI expects.
6. Delete the public generic and collection helpers from the store's surface (`GetCollection*`, `Create*Collection*`, `AddCollectionIndex*`); they become private to the Mongo implementation.

Done when `grep -rl go.mongodb.org hub provider common` lists only files under `common/db/`.

### 6.2 Step 3b — store interface and SQLite implementation

- Define `db.Store` as an interface from the cleaned method set; rename `GlobalMongoStore` to `GlobalStore`.
- Move the Mongo code to `common/db/mongostore/`; write `common/db/sqlitestore/`.
- Port the existing tests (for example `client_credentials_test.go`) into a suite that runs against both implementations.

Storage layout under `--data-dir` (new hub flag, default `./gads-data`):

| Path | Content |
|---|---|
| `gads.db` | Configuration tables |
| `gads-logs.db` | Provider and Appium logs |
| `files/<id>` | Uploaded file contents; written to a temporary name and renamed |

Connection settings: `journal_mode=WAL`, `busy_timeout=5000`, `synchronous=NORMAL`, `foreign_keys=ON`. One write handle with `SetMaxOpenConns(1)` and a separate read pool. Schema changes through a `schema_migrations` table and embedded, ordered SQL files; this replaces the ad-hoc startup migrations in `hub/hub.go:112`–`256`, whose seeding steps (admin user, default tenant and workspace) stay.

Table pattern: columns for anything filtered, joined or unique; the full struct as JSON in `data`.

```sql
CREATE TABLE devices (
  udid         TEXT PRIMARY KEY,
  provider     TEXT NOT NULL,
  workspace_id TEXT NOT NULL,
  data         TEXT NOT NULL
);
CREATE INDEX devices_provider  ON devices(provider);
CREATE INDEX devices_workspace ON devices(workspace_id);

CREATE TABLE providers (
  nickname     TEXT PRIMARY KEY,
  secret_hash  TEXT NOT NULL DEFAULT '',
  last_updated INTEGER NOT NULL DEFAULT 0,
  data         TEXT NOT NULL
);

CREATE TABLE files (
  id          TEXT PRIMARY KEY,
  name        TEXT NOT NULL,
  type        TEXT NOT NULL DEFAULT '',
  tenant      TEXT NOT NULL DEFAULT '',
  upload_date INTEGER NOT NULL,
  size        INTEGER NOT NULL,
  data        TEXT NOT NULL            -- DBFileMetadata as JSON
);
CREATE INDEX files_name ON files(name);

-- gads-logs.db
CREATE TABLE appium_logs (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  udid       TEXT NOT NULL,
  session_id TEXT NOT NULL DEFAULT '',
  ts         INTEGER NOT NULL,
  seq        INTEGER NOT NULL DEFAULT 0,
  data       TEXT NOT NULL
);
CREATE INDEX appium_logs_lookup ON appium_logs(udid, ts, session_id, seq);

CREATE TABLE provider_logs (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  collection TEXT NOT NULL,
  ts         INTEGER NOT NULL,
  data       TEXT NOT NULL
);
CREATE INDEX provider_logs_lookup ON provider_logs(collection, id);
```

Remaining tables follow the same pattern: `users`, `tenants`, `workspaces`, `device_stream_settings`, `global_settings` (keyed by `type`; holds stream, TURN and MinIO settings), `client_credentials` (indexed on client id, user, tenant and the secret lookup hash), `custom_actions`, `user_favorite_actions`, `secret_keys`, `secret_key_audit_logs`.

Specific mappings:

- **Capped collections:** a trimmer goroutine runs every minute and keeps the newest 30,000 rows per UDID / collection, matching today's document cap.
- **Aggregations** (`GetWorkspacesWithDeviceCount` and the other one): `LEFT JOIN` with `COUNT`.
- **Paginated search:** `LIKE` with `LIMIT` / `OFFSET`.
- **IDs:** new records get a random 24-character hex string, so imported Mongo ObjectIDs and new ids have the same shape.
- **File `force` semantics** (replace by name) are preserved in the store method.

### 6.3 Step 3c — event bus

`common/db/events.go`:

```go
type Event struct {
	Topic string // "devices", "providers", "workspaces", "settings", "users", "files"
	Key   string // primary key of the changed record, may be empty
}

// Subscribe returns a buffered channel and a cancel function. Publishing never blocks:
// if a subscriber's buffer is full the event is dropped, so subscribers must treat an
// event as "this topic changed, re-read" and not as a complete change log.
func (s *Store) Subscribe(topics ...string) (<-chan Event, func())
```

The store publishes after each committed write. Consumers:

- `hub/devices/devices.go:162`: wait for a `devices` or `providers` event (with a 30 s safety tick) instead of sleeping one second.
- The config version from §4.4: bump on `devices`, `providers`, `settings` events and remove the manual bumps from handlers.
- SSE endpoints for database-backed lists can subscribe later; live device state still comes from `HubDeviceStore`.

### 6.4 Step 3d — import command and cut-over

`GADS migrate-mongo --mongo-db <addr> --data-dir <dir> [--dry-run] [--force]`

1. Refuse to run if `gads.db` already has data, unless `--force`.
2. Copy collections in dependency order: tenants, workspaces, users, providers (including `secret_hash`), devices, device stream settings, global settings, client credentials, custom actions, favourites, secret keys and their audit log.
3. Stream every GridFS file to `files/<id>` and write its metadata row.
4. Skip the `logs` and `appium_logs_new` databases.
5. Print per-table source and destination counts; exit non-zero on mismatch.

Cut-over release: the hub runs on SQLite only and `--mongo-db` is removed from the hub command. The Mongo driver remains a dependency only of the `migrate-mongo` command; delete the command and the dependency a few releases later.

### 6.5 Tests and verification

- The shared store suite passes on SQLite.
- Import test against a Mongo fixture (docker in CI or a recorded dump): counts match, a user can log in, a provider secret still authenticates, a WDA IPA downloads with the same bytes.
- Concurrency test: 50 providers' worth of log batches while the UI reads, no `SQLITE_BUSY`.
- Trimmer keeps the row cap.
- Manual: fresh install with no MongoDB on the machine; upgrade of a real deployment through the import command; device edit in the admin UI shows up in the device list immediately.

### 6.6 Docs

`README.md`, `docs/hub.md`, service docs: remove MongoDB setup, document `--data-dir`, backup (stop the hub and copy the directory, or `VACUUM INTO`), and the migration steps.

### 6.7 As implemented

Implemented 2026-12-02. The hub runs on SQLite only; MongoDB is read once by `GADS migrate-mongo`.

**Deviation from §6.1–§6.2, agreed before starting:** no Mongo-side refactor, no `db.Store` interface and no second (Mongo) implementation. `common/db` was rewritten in place as a concrete SQLite `*db.Store` (`db.GlobalStore`), and the importer reads the old collections with the raw driver. The Mongo driver is now imported only by `hub/mongoimport`; the provider links neither MongoDB nor SQLite.

What exists:

- `common/db/store.go` — `Open(dataDir)`, `InitStore`, `Exists`, `ErrNotFound`, `ErrAlreadyExists`, `NewID` (24 hex characters), `SQL()`, `Done()`.
- `common/db/schema.go` — ordered migration scripts for `gads.db` and `gads-logs.db`, recorded in `schema_migrations`. Append new scripts, never edit a released one.
- `common/db/records.go` — records are stored as JSON using the `json` tags. A field tagged `bson:"-"` is treated as runtime state and zeroed before writing; the `bson` tags stay on the models for that and for the importer.
- Fields hidden from JSON (`json:"-"`) get their own columns: provider `secret_hash`, client credential `client_secret` and `secret_lookup`, audit log `previous_key` and `new_key`.
- `common/db/events.go` — the event bus of §6.3. Consumers: `hub/devices.GetLatestDBDevices` (wakes on `devices`/`providers` events, still ticks every second because ephemeral device expiry depends on time) and `router.WatchProviderConfigChanges` (bumps the provider config version on `devices`, `providers`, `settings`, `workspaces` events). The admin-request middleware that used to bump the version is removed.
- `common/db/log.go` — a trimmer runs every minute and keeps the newest 30,000 entries per provider-log collection and per device's Appium logs.
- `common/db/file.go` — file contents in `<data-dir>/files/<id>`, written to a temporary name and renamed; ids are validated before being used in a path.
- `hub/auth/secretstore.go`, `secretaudit.go` — JWT secret keys and their audit log on `*sql.DB` (`db.GlobalStore.SQL()`); ids are strings.
- `hub/mongoimport` and the `migrate-mongo` command (`--mongo-db`, `--data-dir`, `--dry-run`, `--force`). `--force` deletes `gads.db` and `files/` in the data folder and keeps `gads-logs.db`.
- Hub flag `--data-dir` (default `./gads-data`). `--mongo-db` is still accepted: with an empty data folder the hub refuses to start and points to `migrate-mongo`; otherwise it warns and ignores the flag. This settles open item 4.

Simplifications against §6.2:

- One connection pool per database with `_txlock=immediate` and `busy_timeout=5000`, instead of a single write handle plus a read pool. The concurrency test (50 writers, 8 readers, race detector) passes with it.
- Migration scripts are Go string constants, not embedded `.sql` files.
- `workspaces` has plain columns and no JSON `data` column.

Behaviour changes:

- `WorkspaceHasUsers` now really checks user assignments. The Mongo query filtered on a field users do not have and always returned false, so a workspace with users could be deleted.
- The secret key audit filter `user_id` now matches the stored username; before it matched nothing.
- Updating a custom action that does not exist returns 404 instead of 200.
- Startup migration `InitializeProviderSetupAppiumServers` is gone; the importer applies it (a provider document without `setup_appium_servers` is imported with `true`).
- Custom action parameters are always decoded as `float64` (JSON) instead of a mix of BSON integer and float types.

Verified:

- `common/db/store_test.go` covers every entity, events, log trimming, file handling and concurrent access; the secret key tests in `hub/auth` now run on SQLite instead of needing a MongoDB on localhost.
- Live: imported a real development MongoDB (22 workspaces, 7 devices, 21 files / 118 MB) — every table count and the total file size matched; a hub on the imported folder accepted the existing admin login and a provider secret, served every admin read endpoint, and a real provider process connected, tunnelled and shipped logs.

Not done / not verified:

- No automated test for `hub/mongoimport` (it needs a MongoDB); it was verified by the live run only.
- Generated Swagger files (`docs/docs.go` etc.) were not regenerated after the endpoint description edits.
- Not run with real devices or looked at in a browser on SQLite.
- The Mongo driver is still a module dependency because of `migrate-mongo`; remove the command and the dependency a few releases later.

## 7. Phase 4 — JPEG over a WebRTC data channel

**Dropped on 2026-12-02.** The design (data channel, chunked JPEGs, canvas rendering in the UI, a fallback to the hub path) was judged too complicated for what it gives. MJPEG keeps travelling through the stream tunnel and the hub. A possible later alternative is transcoding the MJPEG into H.264 with ffmpeg and sending it over the existing WebRTC video track. The notes below are kept for reference only.

- Provider: open a data channel on the existing peer connection; send each JPEG as chunks with a small header (frame id, chunk index, chunk count); watch `bufferedAmount` and skip frames when it grows; cap frame rate and quality.
- UI: reassemble chunks, decode with `createImageBitmap`, paint to the canvas.
- Decide reliable-ordered versus unreliable delivery by testing under packet loss.
- Required reading first: heliofleet `docs/runner-mjpeg-streaming-spec.md` (iOS MJPEG into WebRTC without a transcoder) and `docs/superpowers/plans/2026-05-14-control-datachannel.md`.
- Afterwards the stream tunnel may only be needed for raw device streams, or can be removed.

## 8. Suggested pull request breakdown

| # | Content | Phase |
|---|---|---|
| 1 | Provider secret: model field, middleware, admin endpoint and UI, flag and env | 1 |
| 2 | `/provider-api/*` endpoints and `provider/hubclient`; authenticated `/provider-update` with `config_version` | 1 |
| 3 | Provider switched to `hubclient` for config, devices, files; Mongo removed from provider startup | 1 |
| 4 | Log shipping; provider no longer imports `common/db` | 1 |
| 5 | `common/tunnel`, hub registry and handler, provider tunnel client, integration tests (not yet used for traffic) | 2 |
| 6 | Hub call sites switched to the tunnel; provider local listener; direct mode and `HostAddress` / `Port` removed; UI and docs | 2 |
| 7 | Driver leakage clean-up (§6.1) | 3 |
| 8 | Store interface, SQLite implementation, shared test suite | 3 |
| 9 | Event bus and its consumers | 3 |
| 10 | `migrate-mongo`, cut-over, docs | 3 |

## 9. Rationale for two contested choices

### 9.1 Why updates stay an HTTPS POST

- It is request/response, and the response is where `config_version` comes back.
- It is already its own TCP connection, so tunnel traffic cannot delay it.
- It exists in Phase 1, before any tunnel does.
- A dedicated WebSocket would add a third long-lived connection with its own reconnect handling. yamux on it would add nothing, since it carries a single message stream.
- Liveness has two signals already: the control tunnel dropping (immediate) and update staleness (3 s).

Swapping it for a WebSocket later is a contained change in `updateProviderHub` and `ProviderUpdate` if a reason appears.

### 9.2 Why not PocketBase, even as a Go library

- As a library it still brings its own users and auth model, admin dashboard, HTTP router and record API. GADS has its own JWT auth, tenants, client credentials, secret keys, gin router and UI, so most of that would be unused or would need to be kept out of the way.
- Its realtime subscriptions notify clients that talk to the PocketBase API under PocketBase auth rules. The GADS UI talks to GADS endpoints, and the data that changes every second (device state) lives in hub memory, not in the database.
- Records are dynamic (`core.Record`), so every model needs mapping code either way.
- It was still pre-1.0 (0.40.x) in late 2026, with breaking API changes between minor versions in its history.
- Underneath it is SQLite through the same pure-Go driver.

It would be the better choice if GADS wanted to replace its own auth and admin screens with PocketBase's. That is not planned.

## 10. Open items

1. Does the hub UI read `host` from the device JSON? (Decides whether `LocalHubDevice.Host` can be deleted or must be kept empty.)
2. Should a provider be able to download any file by id, or only files referenced by its own record and by install requests the hub has authorised? Today a provider has full database access, so "any file" is not a regression.
3. Default for `--data-dir`, and whether the provider folder convention should be mirrored.
4. Whether the hub should refuse to start in the cut-over release when it detects it was previously configured for Mongo and no `gads.db` exists, to prevent an accidental empty start.
