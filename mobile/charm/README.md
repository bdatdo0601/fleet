# Fleet Charm (Wear OS)

Standalone Wear OS voice-first avatar app for Pixel Watch 3 LTE. Connects natively to your Fleet mesh using `mobile/nebulanet` (`nebulanet.aar`) over userspace `gvisor/netstack` with no root and no `VpnService`.

## 1. Build `nebulanet.aar`

```sh
./scripts/build-aar.sh
```

## 2. Build and Sideload APK

```sh
./gradlew assembleDebug
adb install -r app/build/outputs/apk/debug/app-debug.apk
adb shell pm grant com.fleet.charm android.permission.RECORD_AUDIO
adb shell am start -n com.fleet.charm/.MainActivity
```

## 3. Onboard the Watch into Fleet

1. Grab the watch's generated Nebula X25519 public key from `logcat`:
   ```sh
   adb logcat -d -s FleetCharm:I
   ```
2. On a Fleet admin Mac, approve the device:
   ```sh
   fleet approve-mobile pw3-charm
   ```
3. Paste the `BEGIN NEBULA X25519 PUBLIC KEY` block when prompted.
4. Create `charm_config.json` with your Fleet URL (`https://fleet.<your-domain>` — resolved automatically via the lighthouse's private mesh DNS on port 53) and Nebula YAML (`key: __PRIVATE_KEY__` lets the watch inject its local private key):
   ```json
   {
     "device_name": "pw3-charm",
     "base_url": "https://fleet.<your-domain>",
     "channel": "general",
     "tls_ca_pem": "",
     "nebula_config_yaml": "pki:\n  ca: |\n    ...\n  cert: |\n    ...\n  key: __PRIVATE_KEY__\nstatic_host_map:\n  \"10.213.0.1\": [\"<lan-ip>:443\", \"<lighthouse-host>:443\"]\nlighthouse:\n  am_lighthouse: false\n  interval: 60\n  hosts:\n    - \"10.213.0.1\"\nrelay:\n  relays:\n    - \"10.213.0.1\"\n  am_relay: false\n  use_relays: true\npunchy:\n  punch: true\n  respond: true\nlisten:\n  host: \"::\"\n  port: 0\ntun:\n  mtu: 1300\nfirewall:\n  outbound:\n    - port: any\n      proto: any\n      host: any\n  inbound:\n    - port: any\n      proto: any\n      host: any\n"
   }
   ```
5. Push the config to the watch without root and tap the avatar:
   ```sh
   adb push charm_config.json /sdcard/Android/data/com.fleet.charm/files/charm_config.json
   ```
