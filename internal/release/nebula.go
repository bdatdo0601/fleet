package release

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"
)

// NebulaPin pins the upstream Nebula release every node runs as root.
// The pin is compiled into the signed fleet binary, so bumping Nebula is a reviewed code change.
type NebulaPin struct {
	Version string
	Format  string // "zip" (default) or "tar.gz"
	ZipURL  string
	// ZipSHA256 is the SHA-256 of the upstream archive (zip or tar.gz).
	ZipSHA256 string
	// Binaries maps each extracted file name to its expected artifact.
	Binaries map[string]Artifact
}

var nebulaDarwin = NebulaPin{
	Version:   "1.12.0",
	Format:    "zip",
	ZipURL:    "https://github.com/slackhq/nebula/releases/download/v1.12.0/nebula-darwin.zip",
	ZipSHA256: "fa9c408ec42bfd7391055ab81fb8571d4f27a046aa82481e8dab6230205a049a",
	Binaries: map[string]Artifact{
		"nebula":      {File: "nebula", SHA256: "e4bd2008c52c7fe7696700e4704a00e4d8d505559c4348c366bd2301f9dfcaa2", Size: 43657504},
		"nebula-cert": {File: "nebula-cert", SHA256: "f4687e46fa5215a69be40089a26e9f2c33ddcee544e580a49d7585143a1d5b72", Size: 19738016},
	},
}

var nebulaLinuxAMD64 = NebulaPin{
	Version:   "1.12.0",
	Format:    "tar.gz",
	ZipURL:    "https://github.com/slackhq/nebula/releases/download/v1.12.0/nebula-linux-amd64.tar.gz",
	ZipSHA256: "44bf6ae565cf7e5391ca49e8c5f9e3b825755c385eacf79a1f0d28a0b7d3fe51",
	Binaries: map[string]Artifact{
		"nebula":      {File: "nebula", SHA256: "52639c7003d6f431ab747e30a234c3810841e1fa8d5d8c571a3b7ae6445e22a0", Size: 22424339},
		"nebula-cert": {File: "nebula-cert", SHA256: "1def0b8f637e0012bba6bb4478e857cb65ae060c04de7ea4247670a8ed17cdd6", Size: 10031326},
	},
}

var nebulaLinuxARM64 = NebulaPin{
	Version:   "1.12.0",
	Format:    "tar.gz",
	ZipURL:    "https://github.com/slackhq/nebula/releases/download/v1.12.0/nebula-linux-arm64.tar.gz",
	ZipSHA256: "1279bdde8ccaa0e8c0f90276a295cb471a1d10b5a5308d68d3ed519803df503a",
	Binaries: map[string]Artifact{
		"nebula":      {File: "nebula", SHA256: "4c095d53563e270b7a4f91a07949dbf44ed2944ff9efac9314f5f48c8b21a298", Size: 20688091},
		"nebula-cert": {File: "nebula-cert", SHA256: "2f5e5a390e3bd1bf25891ab6296228c35e182de80b262ed70111bc47dec01259", Size: 9343062},
	},
}

// Nebula is the pinned upstream Nebula release (darwin universal: arm64 + amd64).
var Nebula = nebulaDarwin

// NebulaForPlatform returns the pinned upstream Nebula release for goos/goarch.
func NebulaForPlatform(goos, goarch string) (NebulaPin, error) {
	switch goos {
	case "darwin":
		if goarch == "arm64" || goarch == "amd64" {
			return nebulaDarwin, nil
		}
	case "linux":
		switch goarch {
		case "amd64":
			return nebulaLinuxAMD64, nil
		case "arm64":
			return nebulaLinuxARM64, nil
		}
	}
	return NebulaPin{}, fmt.Errorf("no pinned nebula release for %s/%s", goos, goarch)
}

// NebulaForHost returns the pinned upstream Nebula release for the current host OS and architecture.
func NebulaForHost() (NebulaPin, error) {
	return NebulaForPlatform(runtime.GOOS, runtime.GOARCH)
}

const maxNebulaZipBytes = 128 << 20

// FetchNebula downloads the pinned Nebula archive, verifies it, and writes each pinned binary into dir
// (dir must already exist and be writable only by the caller). It returns the written paths by name.
func (f *Fetcher) FetchNebula(ctx context.Context, pin NebulaPin, dir string) (map[string]string, error) {
	resp, err := f.get(ctx, pin.ZipURL, "application/octet-stream")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	archiveBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxNebulaZipBytes+1))
	if err != nil {
		return nil, err
	}
	return ExtractNebula(archiveBytes, pin, dir)
}

// ExtractNebula verifies archiveBytes against pin and writes each pinned binary into dir.
func ExtractNebula(archiveBytes []byte, pin NebulaPin, dir string) (map[string]string, error) {
	if len(archiveBytes) > maxNebulaZipBytes {
		return nil, fmt.Errorf("nebula %s archive is too large", pin.Version)
	}
	sum := sha256.Sum256(archiveBytes)
	if got := hex.EncodeToString(sum[:]); !strings.EqualFold(got, pin.ZipSHA256) {
		return nil, fmt.Errorf("nebula %s archive sha256 %s, want %s", pin.Version, got, pin.ZipSHA256)
	}
	var (
		out map[string]string
		err error
	)
	switch pin.Format {
	case "", "zip":
		out, err = extractNebulaZip(archiveBytes, pin, dir)
	case "tar.gz":
		out, err = extractNebulaTarGz(archiveBytes, pin, dir)
	default:
		return nil, fmt.Errorf("unsupported nebula archive format %q", pin.Format)
	}
	if err != nil {
		return nil, err
	}
	for name := range pin.Binaries {
		if _, ok := out[name]; !ok {
			return nil, fmt.Errorf("nebula %s archive has no %s", pin.Version, name)
		}
	}
	return out, nil
}

func extractNebulaZip(zipBytes []byte, pin NebulaPin, dir string) (map[string]string, error) {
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
	return out, nil
}

func extractNebulaTarGz(tgzBytes []byte, pin NebulaPin, dir string) (map[string]string, error) {
	gr, err := gzip.NewReader(bytes.NewReader(tgzBytes))
	if err != nil {
		return nil, fmt.Errorf("open nebula gzip: %w", err)
	}
	defer func() { _ = gr.Close() }()

	tr := tar.NewReader(gr)
	out := make(map[string]string, len(pin.Binaries))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read nebula tar: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		clean := strings.TrimPrefix(hdr.Name, "./")
		name := filepath.Base(clean)
		want, ok := pin.Binaries[name]
		if !ok || clean != name {
			continue
		}
		dst := filepath.Join(dir, name)
		if err := WriteVerified(tr, want, dst); err != nil {
			return nil, err
		}
		out[name] = dst
	}
	return out, nil
}
