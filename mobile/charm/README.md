# Fleet Charm (Wear OS)

Standalone Wear OS voice-first avatar app for Pixel Watch 3 LTE. Connects natively to your Fleet mesh using `mobile/nebulanet` (`nebulanet.aar`) over userspace `gvisor/netstack` with no root and no `VpnService`.

## 1. Build `nebulanet.aar`

```sh
./scripts/build-aar.sh
```

## 2. Build and Sideload APKs

```sh
./gradlew :app:assembleDebug :watchface:assembleDebug
adb install -r app/build/outputs/apk/debug/app-debug.apk
adb install -r watchface/build/outputs/apk/debug/watchface-debug.apk
adb shell pm grant com.fleet.charm android.permission.RECORD_AUDIO
adb shell am start -n com.fleet.charm/.MainActivity
```

Optional Wear OS 5 setup:
- Set Fleet Charm as the default digital assistant for side-button push-to-talk (if allowed by the watch ROM):
  ```sh
  adb shell cmd role add-role-holder android.app.role.ASSISTANT com.fleet.charm
  adb shell settings put secure assistant com.fleet.charm/com.fleet.charm.CharmVoiceInteractionService
  adb shell settings put secure voice_interaction_service com.fleet.charm/com.fleet.charm.CharmVoiceInteractionService
  ```
- Select the **Fleet Charm** watch face on your watch (uses Watch Face Format v2 with an embedded **Fleet Charm** complication that starts voice listening on tap).

Optional Fleet server TTS configuration (`~/.fleet/assistant.json`):
- By default on macOS, `POST /v1/assistant/tts` synthesizes MP3 audio via `/usr/bin/say` and `ffmpeg`.
- To use an OpenAI-compatible speech endpoint (such as Kokoro or OpenAI `/audio/speech`):
  ```json
  "tts": {
    "provider": "openai",
    "base_url": "http://127.0.0.1:8880/v1",
    "model": "kokoro",
    "voice": "af_heart"
  }
  ```

## Watch UX Features
- **Continuous Mac Whisper & Safe Send Controls**: Records audio continuously (up to 2 minutes) while ignoring accidental single-taps; tap **Send ✓** (or double-tap the orb) to send, or **✕** to cancel. Switch to on-device `SpeechRecognizer` anytime (`Input: Mac Whisper` / `Watch STT`).
- **Streamed Server TTS + Android Fallback**: `POST /v1/assistant/tts` streams OpenAI-compatible audio (such as Kokoro-82M via `mlx-audio` or `kokoro-fastapi`) sentence-by-sentence, falling back to Android `TextToSpeech` when unavailable.
- **3-Page Round OLED Layout**:
  - **Page 1 (Voice)**: Expressive orb, Markdown-rendered scrollable response, and a pending approvals badge when action is needed.
  - **Page 2 (Approvals)**: Lists all outstanding Fleet approvals across channels with `Refresh`, `Deny`, and `Approve` controls.
  - **Page 3 (Chat & Settings)**: Chronological message history (`renderCharmMarkdown`, tap Fleet replies to replay TTS) plus stadium control pills (`Talk Now`, `Sound`, `Input`, `New Chat`).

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
