# Setup Guide for Provider Component

The provider component is responsible for setting up the Appium servers and managing dependencies for connected devices. It exposes these devices for testing or remote control.

## Table of Contents

- [Provider Configuration](#provider-configuration)
- [Networking](#networking)
- [Provider Data Folder](#provider-data-folder---optional)
- [Provider Setup](#provider-setup)
  - [macOS](#macos)
  - [Linux](#linux)
  - [Windows](#windows)
- [Dependencies Notes](#dependencies-notes)
- [Device Notes](#device-notes)
  - [Device registration](#device-registration)
  - [iOS Phones](#ios-phones)
  - [Android](#android-phone)
  - [Android Emulators](#android-emulators)
  - [Android TV](#android-tv)
  - [Tizen TV](#tizen-tv)
  - [WebOS TV](#webos-tv)
  - [Roku TV](#roku-tv)
- [Starting Provider Instance](#starting-a-provider-instance)
- [Logging](#logging)

## Provider Configuration

**Provider configuration is added through the GADS UI:**

1. Log in to the hub UI with an admin user.
2. Navigate to the `Admin` section.
3. Open `Providers`.
4. On the `New provider` tab, fill in all necessary data and save.
5. You should see a new provider component with the configuration you provided.
6. Open the provider for editing and click `Generate secret`. Copy the secret - it is shown only once. The provider instance uses it to authenticate to the hub.
7. You can now start up a provider instance using this configuration and secret.

Generating a new secret replaces the previous one. A provider instance still running with the old secret is rejected by the hub until it is restarted with the new one.

## Networking

The provider connects to the hub - the hub never connects to the provider.

- The provider host only needs **outbound** access to the hub address given with `--hub`. No inbound port has to be opened on it, so it can sit behind NAT or a firewall, on a different network than the hub.
- The provider opens three long-lived WebSocket connections (tunnels) to the hub and the hub sends everything through them: one for device control and Appium traffic, one for video streams, one for large transfers (device files, the adb tunnel). They are separate so a video stream or a file transfer cannot slow down device control. If a tunnel drops the provider reconnects on its own.
- The provider does not listen on the network at all. Its only listener is bound to `127.0.0.1` on a port picked at startup, used by the GADS Appium plugin running on the same host.
- The provider configuration has no host address or port. The `Admin > Providers` page shows whether each provider is currently connected to the hub.
- For a hub reachable over the internet use an `https://` hub address so the tunnels are encrypted (`wss://`). A reverse proxy in front of the hub must allow WebSocket upgrades - see [nginx.conf.example](../nginx.conf.example).
- WebRTC video goes directly between the browser and the provider, not through the hub. When they are on different networks a TURN server is usually needed - see the [TURN server guide](./webrtc-turn-server-guide.md). MJPEG video goes through the hub and works without one.

A device is shown as offline in the hub while its provider is not connected, even if the provider process itself is running.

## Provider Data Folder - Optional

The provider requires a persistent folder to store logs, apps, and other files.

You can skip this step, and the provider will create a folder named after the provider instance nickname relative to where the provider binary is located. For example, if you run the provider in `/Users/shamanec/GADS` with the nickname `Provider1`, it will create `/Users/shamanec/GADS/Provider1` to store all related data.

To specify a folder, create it on your machine and provide it at startup using the `--provider-folder` flag.

## Provider Setup

### macOS

#### Common

- **Install** [Appium](#appium)

#### Android

- **Install** [ADB (Android Debug Bridge)](#adb---android-debug-bridge) if providing Android devices.
- **Enable** [USB Debugging](#usb-debugging) on each Android device.

#### Android TV

- **Install** [ADB (Android Debug Bridge)](#adb---android-debug-bridge) if providing Android TV devices.
- **Enable** [Developer Mode and network ADB debugging](#android-tv) on each Android TV.

#### iOS

- **Prepare** [WebDriverAgent](#build-webdriveragent-ipa-file-manually-using-xcode) - [not always needed](#when-is-webdriveragent-needed) on a provider without Appium servers.
- (Optional) **Supervise** [your iOS devices](#supervise-devices).

#### Tizen

- **Install** [SDB (Smart Development Bridge)](#sdb---tizen-only)
- **Enable** [Developer Mode](#developer-mode-tizen) on each Tizen TV

#### WebOS

- **Install** [WebOS CLI](#webos-cli---webos-only)
- **Enable** [Developer Mode](#developer-mode---webos) on each WebOS TV

<br>

---

### Linux

#### Common

- **Install** [Appium](#appium)

#### Android

- **Install** [ADB (Android Debug Bridge)](#adb---android-debug-bridge) if providing Android devices.
- **Enable** [USB Debugging](#usb-debugging) on each Android device.

#### Android TV

- **Install** [ADB (Android Debug Bridge)](#adb---android-debug-bridge) if providing Android TV devices.
- **Enable** [Developer Mode and network ADB debugging](#android-tv) on each Android TV.

#### iOS

- **Install** [usbmuxd](#usbmuxd) if providing iOS devices.
- **Prepare** [WebDriverAgent](#prebuilt-custom-webdriveragent) - [not always needed](#when-is-webdriveragent-needed) on a provider without Appium servers.
- (Optional) **Supervise** [your iOS devices](#supervise-devices).

#### Tizen

- **Install** [SDB (Smart Development Bridge)](#sdb---tizen-only)
- **Enable** [Developer Mode](#developer-mode-tizen) on each Tizen TV

#### WebOS

- **Install** [WebOS CLI](#webos-cli---webos-only)
- **Enable** [Developer Mode](#developer-mode---webos) on each WebOS TV

#### ⚠️ Known Limitations - Linux, iOS

1. The command **driver.executeScript("mobile: startPerfRecord")** cannot be executed due to the unavailability of Xcode tools.
2. Any functionality requiring Instruments or other Xcode/macOS-exclusive tools is limited.

<br>

---

### Windows

#### Common

- **Install** [Appium](#appium)

#### Android

- **Install** [ADB (Android Debug Bridge)](#adb---android-debug-bridge) if providing Android devices.
- **Enable** [USB Debugging](#usb-debugging) on each Android device.

#### Android TV

- **Install** [ADB (Android Debug Bridge)](#adb---android-debug-bridge) if providing Android TV devices.
- **Enable** [Developer Mode and network ADB debugging](#android-tv) on each Android TV.

#### iOS

- **Install** [iTunes](#itunes) if providing iOS devices.
- **Prepare** [WebDriverAgent](#prebuilt-custom-webdriveragent) - [not always needed](#when-is-webdriveragent-needed) on a provider without Appium servers.
- (Optional) **Supervise** [your iOS devices](#supervise-devices).

#### Tizen

- **Install** [SDB (Smart Development Bridge)](#sdb---tizen-only)
- **Enable** [Developer Mode](#developer-mode-tizen) on each Tizen TV

#### WebOS

- **Install** [WebOS CLI](#webos-cli---webos-only)
- **Enable** [Developer Mode](#developer-mode---webos) on each WebOS TV

#### ⚠️ Known Limitations - Windows, iOS

1. The command **driver.executeScript("mobile: startPerfRecord")** cannot be executed due to the unavailability of Xcode tools.
2. Any functionality requiring Instruments or other Xcode/macOS-exclusive tools is limited.

## Dependencies notes

### Appium - optional

If you want the configured devices to each have a respective Appium server set up registered in Selenium Grid or the GADS Appium grid for test execution you need to enable this in the provider configuration in the Admin UI!!!  
**NOTE** Appium has to be installed and set up on the provider host machine if you want to take advantage of this.  
Installation is pretty similar for all operating systems, you just have to find the proper steps for your setup.

- Install Node > 16
- Install Appium with `npm install -g appium`
- Install Appium drivers
  - iOS - `appium driver install xcuitest`
  - Android - `appium driver install uiautomator2`
  - Tizen TV - `appium driver install --source=npm appium-tizen-tv-driver`
  - WebOS TV - `appium driver install --source=npm appium-lg-webos-driver`
- Add any additional Appium dependencies like `ANDROID_HOME`(Android SDK) environment variable, Java, etc.
- Test with `appium driver doctor uiautomator2` and `appium driver doctor xcuitest` to check for errors with the setup.

<br>

---

### adb - Android Only

`adb` (Android Debug Bridge) is mandatory when providing Android devices. You can skip installing it if no Android devices will be provided.

- Install `adb` in a valid way for the provider OS. It should be available in PATH so it can be directly accessed via terminal. <br>
  Example installation on macOS - `brew install adb`

<br>

---

### usbmuxd - Linux -> iOS

`usbmuxd` is used only on **Linux** and only when providing **iOS devices**.  
Example installation command for Ubuntu - `sudo apt install usbmuxd`.

---

### iTunes - Windows -> iOS

`iTunes` is needed only on **Windows** and mandatory when providing **iOS devices**. Install it through an installation package or Microsoft Store, shouldn't really matter

### WebDriverAgent -> iOS

#### WebDriverAgent ipa

You need to prepare and upload a signed `WebDriverAgent` ipa file from the hub UI in `Admin > Files`  
GADS supports only WebDriverAgent from my [fork](https://github.com/shamanec/WebDriverAgent).  
The fork has optimizations for the mjpeg video stream and additional endpoints for faster tap/swipe interactions that are not available in the mainstream repo.  
Additionally those endpoints require different coordinates for interaction from mainstream WDA which forces separate handling for the remote control which is too much work.  
Fork is kept up to date with latest mainstream.

#### When is WebDriverAgent needed

After uploading the ipa, select it as `WebDriverAgent IPA` and fill in the `WDA bundle ID` in the provider configuration in `Admin > Providers`. Whether that is mandatory depends on the provider:

| Provider | WebDriverAgent IPA and bundle ID |
|---|---|
| Provides iOS devices and sets up Appium servers | Mandatory - the hub does not save the provider without them. Appium drives iOS through WebDriverAgent, so it is installed and run on every iOS device |
| Provides iOS devices without Appium servers | Optional |

On a provider without Appium servers:

- Devices on **iOS 18 or newer** follow their `Remote control method`:
  - `WebDriverAgent` (the default) - WebDriverAgent is installed and started and everything works as on a provider with Appium servers. When no ipa and bundle ID are assigned to the provider the device falls back to HID instead, with a warning in the provider log.
  - `HID (iOS 18+)` - WebDriverAgent is not installed or started, even when an ipa is assigned. The remote control goes through [HID](#remote-control-over-hid---optional) and `go-ios` only.
- Devices that run without WebDriverAgent:
  - They must use the `Broadcast Extension` [stream type](#prepare-broadcast-extension-for-webrtc-video---optional), because the MJPEG and FFmpeg WebRTC streams come from WebDriverAgent. Device setup fails with a message in the provider log when another stream type is selected.
  - The HID limitations apply: no pinch, no orientation change, and the orientation is always reported as portrait.
- Devices **below iOS 18** always get WebDriverAgent installed and use it for the remote control and the video stream. When no ipa and bundle ID are assigned to the provider, their setup fails with a message in the provider log.
- An assigned ipa is always downloaded by the provider on start.

#### Prebuilt custom WebDriverAgent

- Download the prebuilt `WebDriverAgent.ipa` from my fork of [WebDriverAgent](https://github.com/shamanec/WebDriverAgent)
- Use any tool to re-sign it with your developer account (or provisioning profile + certificate)
  - [zsign](https://github.com/zhlynn/zsign)
  - [fastlane-sigh](https://docs.fastlane.tools/actions/sigh/)
  - [codesign](https://developer.apple.com/library/archive/documentation/Security/Conceptual/CodeSigningGuide/Procedures/Procedures.html)
  - Re-sign from hub UI - TODO

#### Build WebDriverAgent IPA file manually using Xcode

- Download the code from the `main` branch of my fork of [WebDriverAgent](https://github.com/shamanec/WebDriverAgent).
- **macOS only**: ensure `xcode-select` points at the full Xcode app, not just Command Line Tools:
  ```bash
  sudo xcode-select -s /Applications/Xcode.app/Contents/Developer
  ```
- Open `WebDriverAgent.xcodeproj` in Xcode.
- Select the `WebDriverAgentRunner` target → `Signing & Capabilities` tab.
  - Enable **Automatically manage signing** and set your Team.
  - Set the Bundle Identifier to something unique, e.g. `com.yourname.WebDriverAgentRunner`. Note this value — you will need to enter it as the **WDA bundle ID** in the provider configuration.
- Plug in your iOS device and select it as the build destination in the Xcode toolbar (required for free Apple Developer accounts so the device UDID is included in the provisioning profile).
- Select `Build > Clean build folder` (just in case)
- Select `Product > Build For Testing`. This will create a `Products/Debug-iphoneos` folder under the DerivedData directory.  
   `Example`: **/Users/<username>/Library/Developer/Xcode/DerivedData/WebDriverAgent-<hash>/Build/Products/Debug-iphoneos**
- Navigate to that folder and package the IPA using `ditto` (macOS only). Using `cp`/`zip` will break the code signature:
  ```bash
  cd /Users/<username>/Library/Developer/Xcode/DerivedData/WebDriverAgent-<hash>/Build/Products/Debug-iphoneos
  mkdir Payload
  ditto WebDriverAgentRunner-Runner.app Payload/WebDriverAgentRunner-Runner.app
  ditto -c -k --sequesterRsrc --keepParent Payload ~/Downloads/WebDriverAgent-signed.ipa
  ```
- **NB** iOS 17-17.3 Windows/Linux WebDriverAgent additional step
  - Open the `.app` bundle, navigate to `Frameworks` and delete the `XC*.framework` folders before moving it to `Payload`
  - IPA has to be re-signed after that once again using any applicable tool

## Device Notes

### Device registration

Android phones and iOS devices connected over USB are found by the provider and registered in the hub automatically - there is nothing to add in the Admin UI first.

- Every second the provider lists the devices connected to its host (`adb devices` for Android, usbmuxd for iOS). A device it has no configuration for is reported to the hub together with its name and OS version.
- The hub registers it as **Disabled** in the default workspace. The provider does not touch the device until an admin enables it in `Admin > Devices` - see the [hub documentation](./hub.md#devices-administration).
- Only platforms enabled in the provider configuration are discovered: `Provide Android?` for Android, `Provide iOS?` for iOS.
- A device that is already registered and gets connected to this provider host moves to this provider and keeps its configuration.
- Run a single provider per host. Two providers seeing the same device would keep taking it from each other.
- Android: the device has to be authorized for USB debugging to be listed by adb. Until it is, nothing is registered.
- iOS: the device is registered even before it is paired with the host. In that case it can show up with only its UDID - the name, iOS version and screen size are filled in after it is enabled and paired.
- The OS version is read from the device every time it is provisioned, so it stays correct after an OS update.

Not discovered:

- Android emulators - they have their own flow, see [Android Emulators](#android-emulators).
- Devices connected to adb over the network (`IP:PORT` serials and wireless debugging).
- Android TV, Tizen, WebOS and Roku devices - the provider initiates the connection to them, so they are added in `Admin > Devices` with the provider selected. See their sections below.

### iOS Phones

#### Enable Developer mode - iOS 16+ only

Developer mode needs to be enabled on iOS 16+ devices to allow `go-ios` usage against the device

- Open `Settings > Privacy & Security > Developer Mode`
- Enable the toggle

#### Disable Auto-Lock

> **Required.** When the device screen locks, iOS drops the tunnel connection used by GADS, causing WebDriverAgent to crash and the provider to enter a setup loop.

- Open `Settings > Display & Brightness > Auto-Lock`
- Set to **Never**

#### Supervise devices

This is an optional but a preferable step - it can make devices setup more autonomous - it can allow trusted pairing with devices without interacting with Trust popup  
**NB** You need a Mac machine to do this!

- Install Apple Configurator 2 on your Mac.
- Attach your first device.
- Set it up for supervision using a new (or existing) supervision identity. You can do that for free without having a paid MDM account.
- Connect each consecutive device and supervise it using the same supervision identity.
- Export your supervision identity file and choose a password.
- Save your new supervision identity as `*.p12` file.
- Log in to the hub with admin and upload the `*.p12` file via `Admin > Files`.

**NB** Make sure to remember the supervision password, you need to set it up in the provider config for each provider that will use a supervision profile.  
**NB** Provider will fall back to manual pairing if something is wrong with the supervision profile, provided password or supervised pairing.  
**NB** You can skip supervising the devices and you should trust manually on first pair attempt by the provider but if devices are supervised in advance setup can be more autonomous.

#### Prepare Broadcast Extension for WebRTC video - optional

GADS supports iOS devices WebRTC video stream using the Broadcast Extension of the `GADS` iOS app to generate H264 frames from the device screen. The app is not installed by GADS - it has to be on the device beforehand.

- Install the `GADS` app from the App Store on your iOS devices
- Open the app once on each device and allow access to Photos
- Set the device stream type to `WebRTC - Broadcast Extension` in the Admin panel

When the device is provisioned the provider starts the broadcast automatically - it launches the app, brings up the system broadcast popup, taps `Start Broadcast`, waits for the stream and closes the app. The broadcast keeps running after the app is closed. If a broadcast is already running the provider just uses it.

The broadcast stops when the device is locked, rebooted or receives a phone call - re-provision the device to start it again. For that reason the `Lock` and `Unlock` buttons are not shown in the remote control UI for devices using this stream type.

If the automatic start fails you can start the broadcast manually and then re-provision the device:

- Open the `GADS` app, tap `Start Broadcast` and then `Start Broadcast` in the popup
- Or open the Control Center, tap & hold the `Screen Recording` button, select `GADS` and tap `Start Broadcast`

#### Remote control over HID - optional

By default the remote control actions of iOS devices go through WebDriverAgent. On iOS 18 and newer they can go through the CoreDevice HID services of the device instead, which inject real touch, keyboard and hardware button input.

- Set `Remote control method` to `HID (iOS 18+)` for the device in the Admin panel
- On a provider that sets up Appium servers WebDriverAgent is still installed and started on the device because Appium needs it, HID only replaces the remote control actions. The change applies right away, no re-provisioning is needed
- On a provider without Appium servers a device set to HID runs without WebDriverAgent at all, so changing the method there sets the device up again - see [When is WebDriverAgent needed](#when-is-webdriveragent-needed). A device set to `WebDriverAgent` on a provider that has none assigned uses HID as well
- A device below iOS 18 that is configured for HID keeps using WebDriverAgent, the provider logs a warning about it during device setup

What goes through HID:

- Tap, double tap, touch & hold and swipe
- Typing - printable US-ASCII text is typed key by key, anything else (or text longer than 48 characters) is put on the device clipboard and pasted, which replaces the clipboard content
- Home, lock/unlock and the app switcher
- Reading the device clipboard, without bringing any app to the foreground

Limitations:

- Lock and unlock are both a single press of the power button, so each of them toggles the screen
- Pinch is not supported
- Changing the device orientation from the remote control is not available

#### Uploading files to iOS devices - optional

Files can be uploaded to iOS devices from the `Files` tab of the device remote control. This also goes through the `GADS` iOS app, so the same preparation applies:

- Install the `GADS` app from the App Store on your iOS devices
- Open the app once on each device and allow access to Photos

How an upload works:

- One file is uploaded at a time
- The file is transferred to the provider host, the provider opens the `GADS` app on the device, sends the file to it and closes the app again
- The file is removed from the provider host as soon as the upload finishes or fails
- Photos and videos (`jpg`, `jpeg`, `png`, `gif`, `heic`, `heif`, `mp4`, `m4v`, `mov`) are saved to the Photos library, everything else to the Files app under `On My iPhone > GADS`
- Photos only takes media the device can decode - a photo or video it rejects (for example a video above the resolution the device can play) is saved to the Files app instead, and the UI says why

Limitations:

- It is upload only - files on the device cannot be listed, downloaded or deleted
- The device has to be unlocked, and whatever app is on screen is sent to the background while the `GADS` app is open
- Files up to 4 GB are accepted by the app

### Android Phones

#### USB Debugging

- On each device activate `Developer options`, open them and enable `Enable USB debugging`
- Connect each device to the host - a popup will appear on the device to pair - allow it.

#### Android WebRTC video - EXPERIMENTAL

GADS has experimental WebRTC video streaming for Android that can be used instead of MJPEG. The quality can be lower because it is controlled by WebRTC itself but it can potentially work better on external networks with lower bandwidth consumption. There are two different WebRTC options - GetStream and GADS H264. If you have issues with one of them you can try using the other.

##### WebRTC device setup

- Go to `Admin > Devices` in the hub UI
- Set `Use WebRTC video?` to `true` for the target device
- Select a preferred video [codec](#webrtc-video-codecs)

##### WebRTC video codecs

Many Android phones support hardware encoding for H264/VP8.  
Some devices like Huawei do not - for them software encoding is enforced.  
You can test the performance and select H264, VP8 or VP9 per device to achieve the best quality and performance of the video stream.  
Note that it is possible that on some devices it might not work at all, in this case you should disable WebRTC and use the MJPEG stream instead.

**NB** It is complex to handle both device encoder and browser decoder limitations, I would suggest using Chrome/Safari, but I assume that most of the time also Firefox should manage.  
**NB** WebRTC video has some initial delay/latency while calculating the bitrate and connection capabilities when you access the device control.

### Android Emulators

GADS can provide running Android emulators as **ephemeral devices** - enable the `Provide Android emulators?` option in the provider configuration. The only dependency is `adb`, same as regular Android phones.

- Emulators are discovered automatically from `adb devices` - **they are never registered in the database** and need no setup in `Admin > Devices`.
- GADS adopts emulators, it does not manage them - boot and stop AVDs with Android Studio or the `emulator` command line as usual. A booted emulator appears in the device list shortly after boot, a stopped one disappears within ~15 seconds. The same applies when the provider itself stops - its emulators leave the device list within ~15 seconds.
- Device identity is derived from the AVD name (`emu_<provider nickname>_<AVD name>`), not from the `emulator-5554` console serial - the same AVD keeps the same identity across reboots and port changes, on any number of ports.
- Emulator devices always live in the **default workspace**, are named after their AVD and are shown with an emulator badge in the device list.
- Because there is no database record, they cannot be edited in `Admin > Devices`. Usage is `enabled` (or `control` when the provider does not run Appium servers) and video streaming uses MJPEG.
- Only one running instance of a given AVD is provided - a second instance of the same AVD (possible with `emulator -read-only`) is ignored with a warning in the provider log.
- An emulator that was manually registered in the database under its raw `emulator-XXXX` serial (from before ephemeral support existed) keeps the regular database-device flow - delete the record to switch it to the ephemeral flow.

### Android TV

Android TV devices are provided over a network ADB connection and support **automated Appium testing only** - there is no remote control or video streaming, similar to Tizen and WebOS. They reuse the same `adb` dependency as Android phones, so no additional tooling is required.

#### Developer Mode and network ADB debugging

- On the Android TV open `Settings` and navigate to the `About`/`Device` section
- Select the build/version entry repeatedly until `Developer options` are unlocked
- Open `Developer options` and enable `USB debugging` and `Network debugging`/`ADB debugging` (the exact naming varies by manufacturer)

#### Device Connection

- Ensure the Android TV and the provider host machine are on the same local network
- Connect to the TV using ADB over the network:
  ```bash
  adb connect <tv-ip-address>:<port>
  ```
  - The default ADB port is `5555`
- The first connection will prompt an authorization dialog on the TV - accept it
- Verify the connection by running:
  ```bash
  adb devices
  ```
- The TV should appear in the list with status `device`

#### Device UDID Format

- Android TV devices use the format `IP:PORT` as their UDID (e.g., `192.168.1.100:5555`)
- This UDID must be registered in the GADS database before the device can be used and must match the address used with `adb connect`

#### Known Limitations

- Video streaming is not available for Android TV devices
- Remote control is not available - Android TV devices can only be used for automated Appium testing
- Android TV devices only support the `automation` usage type

## Starting a provider instance

- Execute `./GADS provider` providing the following flags:
  - `--nickname=` - mandatory, this is used to get the correct provider configuration from the hub
  - `--provider-secret=` - mandatory unless the `GADS_PROVIDER_SECRET` environment variable is set, the secret generated for this provider in the hub UI (see [Provider Configuration](#provider-configuration)). The flag takes precedence over the environment variable. Prefer the environment variable for services, so the secret does not show up in the process list
  - `--provider-folder=` - optional, folder where provider should store logs and apps and other needed files. Can be relative path to the folder where provider binary is located or full path on the host - `./test`, `.`, `./test/test1`, `/Users/shamanec/Desktop/test` are all valid. Default is the folder where the binary is currently located - `.`
  - `--log-level=` - optional, how verbose should the provider logs be (default is `info`, use `debug` for more log output)
  - `--hub=` - mandatory, the address of the hub instance so the provider can push data to it automatically, e.g `http://192.168.68.109:10000`
  - `--use-ios-pair-cache` - optional, cache iOS pair records on disk to skip the Trust dialog on reconnect for unsupervised devices (default is `false`)

The provider has no database and does not accept connections from the hub. It gets its configuration, devices and files from the hub, sends its logs to the hub, and serves the hub's requests through tunnels it opens itself, so the hub address is the only thing it needs to reach - see [Networking](#networking). The old `--mongo-db` flag is still accepted and ignored.

If the hub becomes unreachable the provider keeps running and keeps its devices set up. It retries until the hub is back and then picks up any configuration changes.

## Logging

Provider logs both to local files and to the hub.
Provider logs can be found in the `provider.log` file in the used provider folder - default or provided by the `--provider-folder` flag.  
They are also sent to the hub, which stores them under the provider nickname.
While the hub is unreachable up to 10000 of the most recent log entries are kept in memory and delivered once it is back; the local log files are always complete.

## Device logs

On start a log folder and file is created for each device relative to the used provider folder - default or provided by the `--provider-folder` flag.  
They are also sent to the hub, which stores them under the device UDID.

### SDB - Tizen Only

`sdb` (Smart Development Bridge) is mandatory when providing Tizen TV devices. You can skip installing it if no Tizen devices will be provided.

- Download and install [Tizen Studio CLI](https://developer.tizen.org/development/tizen-studio/download)
- Set up environment variables:
  ```bash
  # Add to your ~/.bashrc or equivalent
  export TIZEN_HOME=/path/to/tizen-studio
  export PATH=${PATH}:${TIZEN_HOME}/tools:${TIZEN_HOME}/tools/ide/bin
  ```
- Ensure `sdb` is available in PATH by running `sdb version` in terminal
- Restart your terminal or run `source ~/.bashrc` to apply changes

**Note**: Replace `/path/to/tizen-studio` with your actual Tizen Studio installation path. Common locations are:

- macOS: `/Users/<username>/tizen-studio`
- Linux: `/home/<username>/tizen-studio`
- Windows: `C:\tizen-studio`

## Tizen TV

### Developer Mode

- On each TV, navigate to Settings and enter the Apps menu
- Select the "Developer mode" option
- Enable Developer mode and enter the IP address of your development machine
- Accept any security prompts that appear
- The TV will restart to apply the changes

### Device Connection

- Ensure the TV and the Appium host machine are on the same local network
- After enabling developer mode, connect to the TV using SDB:
  ```bash
  sdb connect <tv-ip-address>
  ```
- Verify the connection by running:

  ```bash
  sdb devices
  ```

- The TV should appear in the list of connected devices with status "device"
- First connection will require accepting a pairing request on the TV
- For app testing:
  - Only correctly-signed debug versions of apps can be tested
  - Apps must be built with the appropriate Tizen TV SDK certificates

### Known Limitations

- Video streaming is not available for Tizen TV devices
- Some remote control features may be limited due to TV-specific interactions
- Screen dimensions are fixed based on TV resolution

### WebOS CLI - WebOS Only

`WebOS CLI` is mandatory when providing WebOS TV devices. You can skip installing it if no WebOS devices will be provided.

- Download the [WebOS TV CLI](https://webostv.developer.lge.com/develop/tools/webos-tv-cli-installation) (v1.12.4 recommended)
- Extract the downloaded CLI archive and place the extracted contents in `${LG_WEBOS_TV_SDK_HOME}/CLI`
- Set up environment variables:
  ```bash
  # Add to your ~/.bashrc or equivalent
  export LG_WEBOS_TV_SDK_HOME=/path/to/webOS_TV_SDK
  export WEBOS_CLI_TV=${LG_WEBOS_TV_SDK_HOME}/CLI
  export PATH=${PATH}:${WEBOS_CLI_TV}/bin
  ```
- Ensure `ares` commands are available in PATH by running `ares -V` in terminal
- Restart your terminal or run `source ~/.bashrc` to apply changes

**Note**: Replace `/path/to/webOS_TV_SDK` with your actual WebOS TV SDK installation path. Common locations are:

- macOS: `/Users/<username>/webOS_TV_SDK`
- Linux: `/home/<username>/webOS_TV_SDK`
- Windows: `C:\webOS_TV_SDK`

## WebOS TV

### Developer Mode - WebOS

- Install the Developer Mode app from LG Content Store
- Sign in with your LG Developer account (create one at https://webostv.developer.lge.com if needed)
- Enable Developer Mode by clicking the Dev Mode Status button
- The TV will reboot automatically

### Device Connection

- Ensure the TV and the provider host machine are on the same network
- Add the TV as a device using the WebOS CLI:

  ```bash
  ares-setup-device --add target -i "host=10.123.45.67" -i "port=9922" -i "username=prisoner" -i "default=true"
  ```

  > **⚠️ IMPORTANT**: The device name (e.g., `target` in the example above) must be:
  >
  > - Descriptive and meaningful for your setup
  > - **EXACTLY the same** as the device name registered in GADS
  > - If the names don't match, there will be configuration issues with the provisioned Appium server for the TV
  - Default port is 9922
  - Default username is "prisoner"
  - Leave password empty

- For first-time connections, you'll need to accept the pairing request on the TV
- Verify the connection by running:
  ```bash
  ares-setup-device --list
  ```
- The TV should appear in the list with its IP:PORT identifier

### Chromedriver Requirements

- WebOS TVs require Chromedriver 2.36 for compatibility
- GADS will manage the Chromedriver installation automatically
- The driver path will be configured in Appium capabilities

### Device UDID Format

- WebOS devices use the format `IP:PORT` as their UDID (e.g., `192.168.1.100:9922`)
- This UDID must be registered in the GADS database before the device can be used

### Known Limitations

- Video streaming is not available for WebOS TV devices
- Remote control features are limited compared to mobile devices
- Only web-based TV apps can be automated (native apps have limited support)
- Developer Mode has a 1000-hour time limit and needs periodic renewal

## Roku TV

Roku devices are standalone network devices controlled over the External Control Protocol (ECP)
and automated through the [`@headspinio/appium-roku-driver`](https://github.com/headspinio/appium-roku-driver).
Unlike Tizen/WebOS, Roku does not require an SDK CLI on the host — only a working Appium server
with the Roku driver installed.

### Requirements

- Enable `Setup Appium servers` on the provider (Roku only supports automation via Appium).
- Install the Roku driver on the Appium server:

  ```bash
  appium driver install --source=npm @headspinio/appium-roku-driver
  ```

- The provider host must be able to reach the TV over TCP on ports `8060` (ECP) and `80` (dev web installer).

### Developer Mode - Roku

- On the Roku remote press: **Home** ×3 → **Up** ×2 → **Right** → **Left** → **Right** → **Left** → **Right**
- Accept the SDK agreement and **set a developer password** (the username is always `rokudev`).
- The TV reboots and exposes the Development Application Installer at `http://<TV_IP>`.

### Device Connection

- Ensure the TV and the provider host machine are on the same network.
- Add the device in GADS using the **TV IP address** as the UDID (e.g. `10.30.50.112`). The ECP port
  (`8060`) is fixed and does not need to be included.
- A Roku device is considered connected when its ECP endpoint (`http://<TV_IP>:8060/query/device-info`)
  responds.

### Developer Credentials

- The developer-mode **username is always `rokudev`** (fixed by Roku), so only the **password** is needed.
- **Automation:** provide the password via the `appium:rokuPass` capability when creating the Appium
  session (the password you chose when enabling Developer Mode on that TV).
- **Install/uninstall:** the install and uninstall endpoints accept a `roku_dev_password` field; the
  provider uses it to sideload/remove the dev channel through the developer web installer (HTTP digest
  authentication on port `80`).
- The password is only required to sideload/remove dev channels; launching apps, listing apps and
  automation over ECP do not need it.

### Known Limitations

- Video streaming and remote control are not available for Roku devices (automation only).
- `KillApp` has no per-app equivalent on Roku; the Home key is sent to exit the active channel.
- Only the sideloaded dev channel (app id `dev`) can be uninstalled, through the dev web installer.
