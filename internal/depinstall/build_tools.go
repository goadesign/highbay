// Build-tool provisioning shares the release downloader with companion
// installation. Each operation requests only the tool set it runs.
package depinstall

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/goadesign/highbay/internal/renameat"
	"golang.org/x/sys/unix"
)

type (
	// BuildTool identifies one independently provisioned tool set.
	BuildTool string

	// buildRelease describes one exact upstream archive and its installed member.
	buildRelease struct {
		url      string // official release asset URL
		checksum string // pinned SHA-256 digest of the archive
		member   string // executable member in a tar archive, or empty for protoc's zip
		filename string // executable name to install under bin
	}
)

const (
	// Protobuf resolves to a directory suitable for the generator's PATH.
	Protobuf BuildTool = "protobuf"
	// Temporal resolves to the native executable for the evaluation server.
	Temporal BuildTool = "temporal"
	// Redis resolves an operator-installed Redis or Valkey 7 or later.
	Redis BuildTool = "redis"

	// Tool versions match the pinned Goa generator and Highbay's Temporal CI.
	protocVersion     = "36.2"
	protocGoVersion   = "1.36.12"
	protocGRPCVersion = "1.6.2"
	temporalVersion   = "1.7.2"
)

// ErrBuildToolNotInstalled reports an absent pinned installation when no
// installation was requested. A present but invalid install returns its error.
var ErrBuildToolNotInstalled = errors.New("pinned build tool is not installed")

// ErrRedisUnavailable reports that neither native Pulse dependency is installed.
var ErrRedisUnavailable = errors.New("Pulse checks need redis-server or valkey-server 7 or later")

// ResolveBuildTools returns a path in the operator-owned tools directory.
// It installs just the requested set if the caller provides installation
// authorization. Downloads are verified before any executable is published.
// Once installed, the versioned directory is shared across concurrent runs.
// An absent pinned install without installation consent returns
// ErrBuildToolNotInstalled. A damaged install returns the validation error.
func ResolveBuildTools(
	ctx context.Context, dir string, tool BuildTool, opts Options,
) (string, error) {
	if tool == Redis {
		return resolveRedis(ctx)
	}
	if !filepath.IsAbs(dir) {
		return "", errors.New("build tools directory must be absolute")
	}
	name, entry, releases, err := buildToolReleases(tool, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return "", err
	}
	dest := filepath.Join(dir, name)
	exe := filepath.Join(dest, entry)
	if _, err := os.Lstat(dest); err == nil {
		return checkedBuildTool(dest, tool, exe)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	retry := fmt.Sprintf("highbay up -%s -yes", tool)
	if !opts.Yes && !opts.Interactive {
		return "", fmt.Errorf("%s: %w. Run %s", name, ErrBuildToolNotInstalled, retry)
	}
	if err := authorizeInstall(opts, []string{name}, retry); err != nil {
		return "", err
	}
	return publishBuildTool(ctx, dir, name, entry, tool, releases, NewReleaseClient())
}

// publishBuildTool stages an authorized tool and adopts the verified install
// that wins publication if two authorized callers finish at the same time.
func publishBuildTool(
	ctx context.Context, dir, name, entry string, tool BuildTool, releases []buildRelease, client *http.Client,
) (_ string, retErr error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(dir, ".highbay-tools-")
	if err != nil {
		return "", err
	}
	defer func() { retErr = errors.Join(retErr, os.RemoveAll(stage)) }()
	if err := installBuildTool(ctx, stage, tool, releases, client); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, name)
	if err := renameat.NoReplace(unix.AT_FDCWD, stage, unix.AT_FDCWD, dest); err != nil &&
		!errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("publish %s: %w", name, err)
	}
	if err := syncBuildToolDir(dir); err != nil {
		return "", fmt.Errorf("sync installed %s: %w", name, err)
	}
	return checkedBuildTool(dest, tool, filepath.Join(dest, entry))
}

// buildToolReleases fixes both the asset and checksum independently of the
// release request. Digests are from the official GitHub release asset lists.
func buildToolReleases(tool BuildTool, goos, goarch string) (string, string, []buildRelease, error) {
	platform := goos + "/" + goarch
	var hashes [4]string
	switch platform {
	case "darwin/amd64":
		hashes = [4]string{
			"228cc7add4616cc14ca5e80dee83209d44449a7aee95a914ae748fa374efb078",
			"1df5af4a047a54fb15b1f9c4a174562a692f55cab13e94b8fbf274e766800314",
			"e891ebaf91f5ac959234cf9b323fecb14947f8b6f989989c50023da55bd55af3",
			"bc0929b79aa1792d77fe8412ee9dcb05ffcc33c5d6ed3bb5f352d3bc4b8a37a4",
		}
	case "darwin/arm64":
		hashes = [4]string{
			"9cd98a532c5c5e0c4161314de0225de27e4c8a323917b6ea7b1b714d3ae23466",
			"951d1d2558bbbc8c6680dcb6d302263fa35302cb6e1fccad297a50d21d827f2b",
			"eefe7ad5e1d578c5d1124a9084333cb938274b7a2eb54c006e7769530119cba3",
			"561ac68bdb6c16c8e8cbbd49f12578218ff1776007c3f3ae0d0196c8c9a73e79",
		}
	case "linux/amd64":
		hashes = [4]string{
			"121f6c7afe1d4d0e3ea6aab9432038599250134cbf4474cb1167d2c7decd4278",
			"14abe70d1557026d3dce6676b7a44d3ada91d79902c71cb075fbb8d315943320",
			"3d36f376624c73eb62c7a46e34c2b21a1e97684fb1812e882ba775ba05b7bfc9",
			"e2f548af84e820b7d71f25fc6461a4e6a1ab7cdb6a80fde3c375641b0772375b",
		}
	case "linux/arm64":
		hashes = [4]string{
			"8b8f18bd2b30346efbc698dd5a73dd7c805f3ef8380f6dfc95c768f3f1852f6a",
			"bf385e22e18661b044f7b96ec28384f3f76aa6da10e956b450ffb949306768de",
			"343307d42a93c0219692302296e5fa38b89a9563732511b18a93479be4b0f43d",
			"0d60307cf036f5e29cf0d298dabc9dd62f1cce80f72cbfdbdb0e54ad7790a701",
		}
	default:
		return "", "", nil, fmt.Errorf("build tool archives are unavailable for %s", platform)
	}
	switch tool {
	case Protobuf:
		protoOS, protoArch := goos, "x86_64"
		if goos == "darwin" {
			protoOS = "osx"
		}
		if goarch == "arm64" {
			protoArch = "aarch_64"
		}
		base := "https://github.com/"
		protoc := fmt.Sprintf("protoc-%s-%s-%s.zip", protocVersion, protoOS, protoArch)
		goPlugin := fmt.Sprintf("protoc-gen-go.v%s.%s.%s.tar.gz", protocGoVersion, goos, goarch)
		grpcPlugin := fmt.Sprintf("protoc-gen-go-grpc.v%s.%s.%s.tar.gz", protocGRPCVersion, goos, goarch)
		return "protobuf-" + protocVersion + "-" + protocGoVersion + "-" + protocGRPCVersion, "bin", []buildRelease{
			{base + "protocolbuffers/protobuf/releases/download/v" + protocVersion + "/" + protoc, hashes[0], "", ""},
			{base + "protocolbuffers/protobuf-go/releases/download/v" + protocGoVersion + "/" + goPlugin, hashes[1], "protoc-gen-go", "protoc-gen-go"},
			{base + "grpc/grpc-go/releases/download/cmd/protoc-gen-go-grpc/v" + protocGRPCVersion + "/" + grpcPlugin, hashes[2], "protoc-gen-go-grpc", "protoc-gen-go-grpc"},
		}, nil
	case Temporal:
		archive := fmt.Sprintf("temporal_cli_%s_%s_%s.tar.gz", temporalVersion, goos, goarch)
		return "temporal-" + temporalVersion, "bin/temporal", []buildRelease{{
			"https://github.com/temporalio/cli/releases/download/v" + temporalVersion + "/" + archive,
			hashes[3], "temporal", "temporal",
		}}, nil
	default:
		return "", "", nil, fmt.Errorf("unknown build tool %q", tool)
	}
}

// installBuildTool stages only known file members. The zip supplies protoc's
// built-in include files, which the wrapper adds without using ambient PATH.
func installBuildTool(
	ctx context.Context, stage string, tool BuildTool, releases []buildRelease, client *http.Client,
) error {
	bin := filepath.Join(stage, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		return err
	}
	for _, release := range releases {
		digest, err := decodeDigest(release.checksum)
		if err != nil {
			return err
		}
		bundle := ReleaseArchive{URL: release.url, Digest: digest, Member: release.member}
		if release.member == "" {
			archive := filepath.Join(stage, "protoc.zip")
			if err := downloadRelease(ctx, client, bundle, archive); err != nil {
				return fmt.Errorf("download protoc: %w", err)
			}
			if err := unpackProtoc(stage, archive); err != nil {
				return err
			}
			if err := os.Remove(archive); err != nil {
				return err
			}
			continue
		}
		if err := StageReleaseExecutable(ctx, client, bundle, filepath.Join(bin, release.filename)); err != nil {
			return fmt.Errorf("install %s: %w", release.filename, err)
		}
		if err := os.Remove(filepath.Join(bin, "archive.tar.gz")); err != nil {
			return err
		}
	}
	if tool == Protobuf {
		const wrapper = "#!/bin/sh\nexec \"${0%/*}/protoc.bin\" \"$@\" \"-I${0%/*}/../include\"\n"
		if err := writeBuildTool(filepath.Join(bin, "protoc"), strings.NewReader(wrapper), 0o755); err != nil {
			return err
		}
	}
	entry := filepath.Join(bin, "temporal")
	if tool == Protobuf {
		entry = bin
	}
	if _, err := checkedBuildTool(stage, tool, entry); err != nil {
		return err
	}
	return filepath.WalkDir(stage, func(path string, item fs.DirEntry, err error) error {
		if err != nil || !item.IsDir() {
			return err
		}
		return syncBuildToolDir(path)
	})
}

// unpackProtoc copies protoc and the shipped Google .proto files from the
// verified archive. No other archive member is written to disk.
func unpackProtoc(stage, archive string) (retErr error) {
	reader, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, reader.Close()) }()
	for _, member := range reader.File {
		name := member.Name
		archivePath := strings.TrimSuffix(name, "/")
		if !fs.ValidPath(archivePath) || archivePath == "." || strings.Contains(name, "\\") {
			return fmt.Errorf("invalid protoc archive member path %q", name)
		}
		mode := os.FileMode(0o644)
		switch {
		case name == "bin/protoc":
			name, mode = "bin/protoc.bin", 0o755
		case strings.HasPrefix(name, "include/google/protobuf/") && strings.HasSuffix(name, ".proto"):
		default:
			continue
		}
		if !member.Mode().IsRegular() || member.UncompressedSize64 > maxBinary {
			return fmt.Errorf("invalid protoc archive member %q", member.Name)
		}
		destination := filepath.Join(stage, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
			return err
		}
		in, err := member.Open()
		if err != nil {
			return err
		}
		if err := errors.Join(writeBuildTool(destination, in, mode), in.Close()); err != nil {
			return err
		}
	}
	return nil
}

// writeBuildTool bounds the expanded member and makes it durable before publication.
func writeBuildTool(name string, contents io.Reader, mode fs.FileMode) error {
	out, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	n, writeErr := io.Copy(out, io.LimitReader(contents, maxBinary+1))
	if n > maxBinary {
		writeErr = fmt.Errorf("build tool member %s is too large", filepath.Base(name))
	}
	if writeErr == nil {
		writeErr = out.Sync()
	}
	return errors.Join(writeErr, out.Close())
}

// syncBuildToolDir persists all entries in the named directory.
func syncBuildToolDir(name string) error {
	dir, err := os.Open(name)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// checkedBuildTool refuses incomplete or redirected private installations.
func checkedBuildTool(dir string, tool BuildTool, entry string) (string, error) {
	required := []string{"bin/temporal"}
	if tool == Protobuf {
		required = []string{
			"bin/protoc", "bin/protoc.bin", "bin/protoc-gen-go", "bin/protoc-gen-go-grpc",
			"include/google/protobuf/descriptor.proto",
			"include/google/protobuf/any.proto",
			"include/google/protobuf/duration.proto",
			"include/google/protobuf/empty.proto",
			"include/google/protobuf/field_mask.proto",
			"include/google/protobuf/struct.proto",
			"include/google/protobuf/timestamp.proto",
			"include/google/protobuf/wrappers.proto",
		}
	}
	for _, rel := range required {
		for parent := filepath.Dir(filepath.Join(dir, rel)); ; parent = filepath.Dir(parent) {
			info, err := os.Lstat(parent)
			if err != nil {
				return "", err
			}
			if !info.IsDir() {
				return "", fmt.Errorf("build tools directory is not a directory: %s", parent)
			}
			if parent == dir {
				break
			}
		}

		info, err := os.Lstat(filepath.Join(dir, rel))
		if err != nil {
			return "", fmt.Errorf("incomplete build tools at %s: %w", dir, err)
		}
		if !info.Mode().IsRegular() || (strings.HasPrefix(rel, "bin/") && info.Mode().Perm()&0o111 == 0) {
			return "", fmt.Errorf("invalid installed build tool %s", rel)
		}
	}
	return entry, nil
}

// resolveRedis probes the operator's installed binary before a run uses it.
// A Redis client alone does not establish server compatibility.
func resolveRedis(ctx context.Context) (string, error) {
	var failures []error
	for _, name := range []string{"redis-server", "valkey-server"} {
		executable, err := exec.LookPath(name)
		switch {
		case errors.Is(err, exec.ErrNotFound):
			continue
		case err != nil:
			failures = append(failures, err)
			continue
		}
		if !filepath.IsAbs(executable) {
			failures = append(failures, fmt.Errorf("resolve %s: expected an absolute executable path", name))
			continue
		}
		probe, cancel := context.WithTimeout(ctx, commandTimeout)
		output, err := commandOutput(probe, executable, "--version")
		cancel()
		if err == nil {
			for _, field := range strings.Fields(string(output)) {
				if version, ok := strings.CutPrefix(field, "v="); ok {
					major, _, _ := strings.Cut(version, ".")
					if major, err := strconv.Atoi(major); err == nil && major >= 7 {
						return executable, nil
					}
				}
			}
			err = errors.New("version must be 7 or later")
		}
		failures = append(failures, fmt.Errorf("check %s: %w", name, err))
	}
	if len(failures) > 0 {
		return "", errors.Join(failures...)
	}
	return "", ErrRedisUnavailable
}
