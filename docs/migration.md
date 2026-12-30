# Migration Guide

How to upgrade an existing GADS installation from one release to the next. Each section covers one upgrade. If you skip releases, apply the sections in order.

This guide only lists what you have to do and what changes for you. How the features work now is described in the [hub](./hub.md) and [provider](./provider.md) docs.

## Table of Contents

- [Upgrading from 6.1.0 to 7.0.0](#upgrading-from-610-to-700)
  - [Before you start](#before-you-start)
  - [Hub - import the data from MongoDB](#hub---import-the-data-from-mongodb)
  - [Providers - secret and tunnels](#providers---secret-and-tunnels)
  - [Reverse proxy](#reverse-proxy)
  - [iOS devices](#ios-devices)
  - [Device registration](#device-registration)
  - [Removed features](#removed-features)
  - [API changes](#api-changes)

## Upgrading from 6.1.0 to 7.0.0

The main changes in this release:

- The hub stores its data in a folder on disk instead of MongoDB. Existing data is imported once with a new command.
- Providers no longer connect to MongoDB and are no longer reached by the hub. They connect to the hub themselves and authenticate with a per-provider secret.
- iOS devices need iOS 18 or newer. Their video comes from the `GADS` App Store app and their remote control goes through HID instead of WebDriverAgent.
- Devices connected to a provider register themselves in the hub.
- Tenants and per-origin JWT secret keys were removed.

### Before you start

- **Upgrade the hub and all providers at the same time.** A 6.1.0 provider cannot talk to a 7.0.0 hub and the other way round.
- Back up MongoDB. The import below only reads from it, but a backup costs nothing.
- Keep MongoDB running until the hub data is imported. After that GADS does not need it anymore.
- The Appium plugin did not change - no plugin update is needed.

### Hub - import the data from MongoDB

The hub keeps everything in the folder given with `--data-dir` (default `./gads-data`) - see [Data storage](./hub.md#data-storage). It no longer connects to MongoDB, so the existing data has to be imported once:

1. Stop the hub. Keep MongoDB running.
2. Optionally check what will be imported: `./GADS migrate-mongo --mongo-db=localhost:27017 --data-dir=./gads-data --dry-run`
3. Run the import: `./GADS migrate-mongo --mongo-db=localhost:27017 --data-dir=./gads-data`
4. Start the hub with the same `--data-dir` and **without** the `--mongo-db` flag.

What is imported:

- Devices, providers and their secrets, users, workspaces, the global stream, TURN and MinIO settings, device stream settings, client credentials
- All uploaded files - WebDriverAgent IPAs, the supervision profile, apps

Record and file ids are kept, so nothing has to be configured again.

What is **not** imported:

- **Logs**
- **JWT secret keys** - the hub now signs its tokens with a key it generates at startup, see [Removed features](#removed-features)
- **Tenants** - removed, see [Removed features](#removed-features)
- **Custom actions and their favorites** - removed, see [Removed features](#removed-features)

At the end the command prints how many records it found in MongoDB and how many it imported for each table, and fails if they differ.

- The import refuses to run when the data folder already holds data. `--force` replaces the configuration and files in the folder with the MongoDB data (existing logs are kept).
- A hub started with the old `--mongo-db` flag and an empty data folder refuses to start and points to the import command, so an upgrade cannot silently start with no data. With data in the folder, the flag is ignored with a warning.
- iOS devices that used the removed `WebRTC - FFMpeg` stream type are switched to `MJPEG` automatically when the hub starts.

If you run the hub as a service, replace `--mongo-db` with `--data-dir` in the service definition - see the [Linux](./linux-service.md), [macOS](./macos-service.md) and [Windows](./windows-service.md) service docs.

### Providers - secret and tunnels

Every provider now authenticates to the hub with its own secret. A provider without one does not start.

For each provider:

1. In the hub UI open `Admin > Providers`, edit the provider and click `Generate secret`. Copy it - it is shown only once.
2. Start the provider with `--provider-secret=<secret>`, or set the `GADS_PROVIDER_SECRET` environment variable. The flag wins when both are set.
3. Remove `--mongo-db` from the provider command. It is still accepted and ignored, but prints a deprecation warning.

Networking changes:

- The hub no longer connects to providers. Each provider opens WebSocket tunnels to the hub address given with `--hub`, and all traffic goes through them - see [Networking](./provider.md#networking).
- Providers need **outbound** access to the hub only. Inbound ports opened on provider hosts for the hub can be closed.
- The `Host address` and `Port` fields of the provider configuration are gone.
- `Admin > Providers` shows whether each provider is connected. A device shows as offline while its provider is not connected.

### Reverse proxy

If the hub is behind a reverse proxy, it must pass WebSocket upgrades on `/provider-tunnel` and must not buffer them. See the `/provider-tunnel` block in [nginx.conf.example](../nginx.conf.example).

### iOS devices

- **iOS 18 or newer is required.** The setup of a device on an older version fails with a message in the provider log.
- **Install the `GADS` app from the App Store** on every iOS device and open it once to allow access to Photos. Both iOS stream types (`WebRTC - Broadcast Extension` and `MJPEG`) now come from its broadcast extension, and the provider starts the broadcast on its own - see [Prepare the GADS app Broadcast Extension](./provider.md#prepare-the-gads-app-broadcast-extension).
- The sideloaded `gads-broadcast.ipa` is no longer used and can be removed from the devices. Its upload in `Admin > Files` was removed.
- Remote control goes through HID. WebDriverAgent is only needed on providers that run Appium servers - see [When is WebDriverAgent needed](./provider.md#when-is-webdriveragent-needed).

### Device registration

Android phones and iOS devices connected over USB now register themselves in the hub - see [Device registration](./provider.md#device-registration).

- Devices that are already configured keep their configuration.
- A new device shows up in `Admin > Devices` as **Disabled** in the default workspace. Enable it there before the provider sets it up.
- Run a single provider per host. Two providers seeing the same device keep taking it from each other.
- Android TV, Tizen, WebOS and Roku devices are still added by hand in `Admin > Devices`.

### Removed features

#### Tenants

Tenants were removed. If you did not use them, nothing changes for you.

- Workspace access depends only on the user: admins see every workspace, other users see the workspaces assigned to them in `Admin > Users`.
- Client credentials act as the GADS user who created them. Credentials whose user no longer exists are rejected by the Appium grid.
- The app library is shared by all users.
- The `Tenant` fields are gone from the workspace form and the client credentials dialog.

#### Per-origin JWT secret keys

The `Admin > Secret Keys` page and its API were removed, together with their audit history.

- The hub signs its tokens with a random key it generates at startup and keeps in memory.
- **The hub accepts only tokens it issued itself.** JWTs issued by other systems and signed with a shared secret key no longer work. Sign in to GADS with a user, or use [client credentials](./client-credentials-management.md) for scripts.
- A hub restart still logs everyone out, as before - sessions were already kept only in memory.

#### Custom actions

The `Custom Actions` page and the `Quick actions` panel in device control were removed. Saved actions and favorites are not imported from MongoDB.

### API changes

Only relevant if you call the hub API from your own scripts.

Removed endpoints:

- `/admin/secret-keys` (`GET`, `POST`), `/admin/secret-keys/:id` (`PUT`, `DELETE`), `/admin/secret-keys/history`, `/admin/secret-keys/history/:id`
- `POST /admin/files/broadcast`, `POST /admin/files/broadcast/sign`
- `/custom-actions` (`GET`, `POST`), `/custom-actions/:id` (`PUT`, `DELETE`), `/custom-actions/favorites` (`GET`), `/custom-actions/favorites/:id` (`POST`, `DELETE`)
- `POST /device/:udid/custom-action`

New endpoints:

- `POST /admin/providers/:nickname/secret` - generates a new secret for a provider
- `/provider-tunnel`, `/provider-update` and `/provider-api/*` - used by providers, authenticated with the provider secret

Removed fields:

| Where | Field |
|---|---|
| Workspaces | `tenant` |
| Client credentials create response | `tenant` |
| `/user-info` | `tenant`, `user_identifier_claim` |
| Devices, device lock response, `/automation-sessions` | `in_use_by_tenant` |
| Providers | `host_address`, `port` |

Ignored parameters:

- `tenant` in `POST /oauth/token`
- `tenant` in `GET /admin/workspaces`
