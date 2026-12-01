package release

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path/filepath"
	"strings"
)

// NebulaPin pins the upstream Nebula release every Mac runs as root.
// The pin is compiled into the signed fleet binary, so bumping Nebula is a reviewed code change.
type NebulaPin struct {
	Version string
	ZipURL  string
	// ZipSHA256 is the SHA-256 of the upstream nebula-darwin.zip.
	ZipSHA256 string
	// Binaries maps each extracted file name to its expected artifact (universal darwin binaries).
	Binaries map[string]Artifact
}

// Nebula is the pinned upstream Nebula release (darwin universal: arm64 + amd64).
var Nebula = NebulaPin{
	Version:   "1.12.0",
	ZipURL:    "https://github.com/slackhq/nebula/releases/download/v1.12.0/nebula-darwin.zip",
	ZipSHA256: "fa9c408ec42bfd7391055ab81fb8571d4f27a046aa82481e8dab6230205a049a",
	Binaries: map[string]Artifact{
		"nebula":      {File: "nebula", SHA256: "e4bd2008c52c7fe7696700e4704a00e4d8d505559c4348c366bd2301f9dfcaa2", Size: 43657504},
		"nebula-cert": {File: "nebula-cert", SHA256: "f4687e46fa5215a69be40089a26e9f2c33ddcee544e580a49d7585143a1d5b72", Size: 19738016},
	},
}

const maxNebulaZipBytes = 128 << 20

// FetchNebula downloads the pinned Nebula zip, verifies it, and writes each pinned binary into dir
// (dir must already exist and be writable only by the caller). It returns the written paths by name.
func (f *Fetcher) FetchNebula(ctx context.Context, pin NebulaPin, dir string) (map[string]string, error) {
	resp, err := f.get(ctx, pin.ZipURL, "application/octet-stream")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	zipBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxNebulaZipBytes+1))
	if err != nil {
		return nil, err
	}
	return ExtractNebula(zipBytes, pin, dir)
}

// ExtractNebula verifies zipBytes against pin and writes each pinned binary into dir.
func ExtractNebula(zipBytes []byte, pin NebulaPin, dir string) (map[string]string, error) {
	if len(zipBytes) > maxNebulaZipBytes {
		return nil, fmt.Errorf("nebula %s zip is too large", pin.Version)
	}
	sum := sha256.Sum256(zipBytes)
	if got := hex.EncodeToString(sum[:]); !strings.EqualFold(got, pin.ZipSHA256) {
		return nil, fmt.Errorf("nebula %s zip sha256 %s, want %s", pin.Version, got, pin.ZipSHA256)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return nil, fmt.Errorf("open nebula zip: %w", err)
	}
	out := make(map[string]string, len(pin.Binaries))
	for _, zf := range zr.File {
		name := filepath.Base(zf.Name)
		want, ok := pin.Binaries[name]
		if !ok || zf.Name != name {
			continue
		}
		rc, err := zf.Open()
		if err != nil {
			return nil, err
		}
		dst := filepath.Join(dir, name)
		err = WriteVerified(rc, want, dst)
		_ = rc.Close()
		if err != nil {
			return nil, err
		}
		out[name] = dst
	}
	for name := range pin.Binaries {
		if _, ok := out[name]; !ok {
			return nil, fmt.Errorf("nebula %s zip has no %s", pin.Version, name)
		}
	}
	return out, nil
}
