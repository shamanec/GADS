# Hub Setup

Unless you are building from source, running the hub does not require any additional dependencies - no database server is needed. The hub keeps everything it stores in a single folder on disk, see [Data storage](#data-storage).

## IMPORTANT

This is only hub/UI, to actually have devices available you need to have at least one [**provider**](./provider.md) instance running on the same host or on any other host that can reach the hub address - it does not have to be on the same network, because providers connect to the hub and not the other way around. The provider is what actually sets up and provisions devices.  
Follow the setup steps to create and run a provider instance.  
You can have multiple provider instances on different hosts providing devices.

## Starting hub instance

Run `./GADS hub` with the following flags:

- `--host-address=` - local IP address of the host machine, e.g. `192.168.1.6` (default is `localhost`, I would advise against using the default value)
- `--port=` - port on which the UI and backend service will be served
- `--auth=` - enable/disable authentication. When disabled you can access any UI page/hub endpoint without login token validation, note that this is **highly insecure** and should be used only for development - `true/false`
- `--data-dir=` - folder where the hub stores its data - configuration, logs and uploaded files (default is `./gads-data`, relative to the folder the hub is started from). The folder is created if it does not exist - see [Data storage](#data-storage)
- `--files-dir=` - directory where the UI static files will be unpacked and served from. By default the app tries to use a temporary folder available on the host automatically. **NB** Use this flag only if you have issues with the default behaviour.
- `--token-ttl=` - how long an authentication session survives without being used, e.g. `30m`, `2h` (default `1h`). Every request slides it forward, so this is an inactivity timeout - see [Authentication sessions](#authentication-sessions)
- `--max-session-age=` - maximum total lifetime of a user session no matter how much it is used (default `24h`, use `0` for no limit). Sessions from the OAuth2 client credentials flow are not affected

Then access the hub UI and API on `http://{host-address}:{port}`

## Data storage

The hub stores everything in the folder given with `--data-dir`:

| Path | Content |
|---|---|
| `gads.db` | Configuration - devices, providers, users, workspaces, settings, credentials (SQLite) |
| `gads-logs.db` | Provider and Appium logs (SQLite). The newest 30000 entries are kept per provider, per device and per device's Appium logs |
| `files/` | Uploaded files - WebDriverAgent IPAs, the supervision profile, apps |

Next to the two database files SQLite keeps `-wal` and `-shm` files while the hub is running. They belong to the databases - do not delete them.

Only one hub instance may use a data folder at a time.

### Backup

Stop the hub and copy the whole data folder. To restore, put the copy back and start the hub with `--data-dir` pointing to it.

If the hub has to keep running, copy the databases with SQLite itself instead of copying the files, for example `sqlite3 gads.db "VACUUM INTO 'backup/gads.db'"`, and then copy the `files` folder.

### Upgrading from a MongoDB based version

Older GADS versions stored the hub data in MongoDB. The hub no longer connects to MongoDB - import the existing data once:

1. Stop the hub. Keep MongoDB running.
2. Optionally check what will be imported: `./GADS migrate-mongo --mongo-db=localhost:27017 --data-dir=./gads-data --dry-run`
3. Run the import: `./GADS migrate-mongo --mongo-db=localhost:27017 --data-dir=./gads-data`
4. Start the hub with the same `--data-dir` and without the `--mongo-db` flag.

The import copies the configuration (devices, providers and their secrets, users, workspaces, settings, client credentials, custom actions) and all uploaded files. JWT secret keys are not imported - the hub now signs its tokens with a key it generates at startup. Record and file ids are kept, so nothing has to be configured again. **Logs are not imported.**

At the end the command prints how many records it found in MongoDB and how many it imported for each table, and fails if they differ. MongoDB is only read, never changed, so you can keep it as a backup until you are satisfied with the upgrade.

- The import refuses to run when the data folder already holds data. `--force` replaces the configuration and files in the folder with the MongoDB data (existing logs are kept).
- A hub started with the old `--mongo-db` flag and an empty data folder refuses to start and points to the import command, so an upgrade cannot silently start with no data.

## UI development

If you want to work on the React UI with hot reload you need to add a proxy in `package.json` to point to the Go backend

1. Open the `hub/gads-ui` folder.
2. Open the `package-json` file.
3. Add a new field `"proxy": "http://192.168.1.28:10000/"` providing the host and port of the Go backend service.
4. Run `npm start`

## Additional notes

### Authentication sessions

Both `POST /authenticate` (username/password) and `POST /oauth/token` (OAuth2 client credentials) start a session and return a token for it. The token is just a key to that session - the session is what decides whether it still works.

Every request made with the token slides its session forward, so a long running automation never loses its authentication mid-run. The token itself never changes, so clients need no special handling - keep sending the one you got.

A session ends when:

- it is **not used for `--token-ttl`** (default 1 hour). This is the only thing that expires an actively working client - keep making requests and the session stays alive indefinitely
- a **user session** reaches `--max-session-age` (default 24 hours) from the moment of login, no matter how much it is used. After that the user authenticates again. Set `--max-session-age=0` to remove this limit. **Client credentials sessions have no such limit** - the client holds a secret and could authenticate again at any time anyway
- the user logs out (`POST /logout`), which drops the session immediately - the token stops working even though it is still correctly signed
- **the hub restarts.** Sessions are held in memory only, so a restart ends all of them and everyone authenticates again. The key tokens are signed with is also generated in memory at startup, so tokens from before a restart are refused outright

The hub accepts only tokens it issued itself.

In the UI this means you stay logged in while you work, and holding a device open on the device control page keeps your session alive even though that page makes no requests of its own. The existing 30 minute device inactivity timeout still applies there.

Note that the Appium grid is **not** affected by any of this - `/grid/*` session requests authenticate with the `gads:clientSecret` capability, which does not expire. WebSocket and stream connections are authenticated when they are opened and are not interrupted if the session behind them later ends.

### Users administration

You can add/delete users and change their roles/passwords via the `Admin` panel.  
There are no limitations on usernames and passwords - only the default `admin` user cannot be deleted and its role changed(you can change its password though)

### Providers administration

For each provider instance you need to create a provider configuration via the `Admin` panel.  
All fields have tooltips to help you with the required information.

### Devices administration

Devices are managed in `Admin > Devices`. All fields have tooltips to help you with the required information.

#### Android and iOS devices

Android and iOS devices register themselves - you do not add them by hand and you do not assign them to a provider.

1. Connect the device over USB to a host that runs a provider providing its platform.
2. Within a couple of seconds the device shows up in `Admin > Devices` as **Disabled**, in the default workspace, with the MJPEG stream type. Nothing is installed on the device or set up for it yet.
3. Open the device for editing, set its name, workspace, stream type and the other options, change `Device usage` from `Disabled` and save.
4. The provider picks up the change and provisions the device.

Things to know:

- **Provider** - set by the hub to the provider the device is connected to. Plug the device into the host of another provider and it moves to that provider with its configuration. The same device must not be visible to two providers at once - run a single provider per host.
- **OS version and screen size** - read from the device by the provider and refreshed whenever the device is provisioned. They cannot be edited.
- **Name** - starts as the device model and is yours to change.
- **iOS devices that are not paired with the provider host yet** can show up with only their UDID. The rest is filled in when the device is enabled, which is when the provider pairs with it.
- **Deleting a device** removes its configuration. If it is still connected it registers again as a new, disabled device - to keep a connected device out of the farm set its usage to `Disabled` instead.
- **Deleting a provider** keeps its Android and iOS devices and their configuration. They have no provider until one reports them connected.
- You can still add an Android or iOS device with `Add device` before connecting it, to prepare its configuration. It gets its provider, OS version and screen size when it is connected.

Changes to a device apply without restarting the provider. Changing the stream type or the audio settings re-provisions the device.

#### TV devices

Android TV, Tizen, WebOS and Roku devices are reached over the network, so the provider has to be told about them. Add them with `Add device`, provide all the required information and select the provider that should connect to the device.

**Android emulators** are the exception - providers with `Provide Android emulators?` enabled discover and report running emulators automatically as ephemeral devices. They never appear in `Admin > Devices` (there is nothing to configure), show up in the device selection list with an emulator badge while running, and are removed within ~15 seconds after the emulator or its provider stops. See the [provider documentation](./provider.md#android-emulators) for details.

### Appium grid

Using Selenium Grid 4 is a bit of a hassle and some versions do not work properly with Appium relay nodes.  
For this reason the hub embeds its own grid implementation - no Selenium Grid required. Point your Appium/Selenium driver URL at the hub, e.g. `http://192.168.1.6:10000/grid`, and create sessions as you usually would with any Appium language client.

**Session requests**
- Requests must use the W3C `capabilities` format (`alwaysMatch`/`firstMatch`). Legacy `desiredCapabilities`-only requests are rejected with `400 invalid argument` - Appium 2+ does not accept them either
- Every session request must carry the `gads:clientSecret` capability for authentication - see [Appium client credentials](./appium-credentials.md). All `gads:*` capabilities are stripped before the request is forwarded, so the secret never appears in Appium logs

**Device targeting**
- By UDID via `appium:udid`
- By `platformName` (iOS or Android) or `appium:automationName` (XCUITest or UiAutomator2)
  - Additionally the grid allows filtering by `appium:platformVersion` capability which supports exact version e.g. `17.5.1` or a major version e.g. `17`, `11` etc
- Devices whose usage is set to `Control` or `Disabled`, and devices on a provider configured without Appium servers, are never dispatched - requests pinned to one by UDID fail immediately with the reason instead of queueing

**Queueing**
- When no matching device is free the request waits in a FIFO queue - first come, first served
- The default wait is 10 seconds; the `gads:queueTimeout` capability (seconds, clamped to 300) sets it per request, and `0` means fail immediately when nothing is free

**Session behavior**
- `appium:newCommandTimeout` is honored by the hub as well (default 60 seconds); an explicit `0` disables idle expiry entirely
- Only the exact `DELETE /grid/session/{id}` ends a session - DELETEs on subpaths (`/window`, `/cookie`, `/actions`) are proxied as ordinary commands
- BiDi is not supported: sessions requesting `webSocketUrl: true` still create fine, but the `webSocketUrl` capability is always removed from the response

**Response enrichment** - a successful session response includes extra `gads:*` capabilities telling you which device you actually got:
- `gads:deviceUdid`, `gads:deviceName`, `gads:provider`
- `gads:controlUrl` - a direct link to the hub's remote control UI for the device serving your test; the session owner can also attach from the device list via the `Use` button (after confirming) and watch the test live

**Observability**
- `GET /grid/status` reports overall grid readiness; without credentials that is all it reports. Send your client secret as `Authorization: Bearer <secret>` to also get the per-device availability list and a readiness flag scoped to the workspaces your credential's user can access (all workspaces for admins)
- `GET /automation-sessions` (authenticated) lists the currently active automation sessions

### Android devices remote control debugging

GADS allows you to create an adb tunnel to a remotely controlled Android device for local development and debugging - find more information on usage [here](./adb-tunnel.md)
