# nebulanet

`nebulanet` embeds `slackhq/nebula` (`v1.12.0`) with a userspace `gvisor/netstack` TCP/IP stack (`golang.zx2c4.com/wireguard/tun/netstack`). It gives Wear OS and Android clients direct HTTP, multipart upload, and SSE access to your Fleet mesh without root, an OS `tun` interface, or `VpnService`.

## Test Locally

```sh
cd mobile/nebulanet
go test -race -count=1 ./...
```

## Onboard a Watch or Mobile Device

1. Call `nebulanet.GenerateKeypair()` on the watch (or copy its generated public key PEM).
2. On an existing Fleet admin Mac, approve the device:
   ```sh
   fleet approve-mobile pw3-charm
   ```
3. Paste the `NEBULA X25519 PUBLIC KEY` PEM block when prompted.
4. Build the Nebula YAML config on the watch using the returned CA, signed cert, lighthouse map, and generated private key.

## Build the Android `.aar` for Wear OS

Install `gomobile` and Android NDK, then bind an `.aar` targeting both 32-bit Wear OS (`armeabi-v7a`, e.g., Pixel Watch 3) and 64-bit Android (`arm64-v8a`):

```sh
go install golang.org/x/mobile/cmd/gomobile@latest
gomobile init
cd mobile/nebulanet
gomobile bind -target=android/arm,android/arm64 -androidapi 30 -o nebulanet.aar .
```

The exported `nebulanet.Client` exposes `Get`, `PostJSON`, `UploadFile`, and `StartSSE` using `gomobile`-compatible types.
