// Go reads a file proxy in its own filesystem. Docker checks must expose
// only the directory the operator selected and use its container path.
package controlplane

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/goadesign/highbay/verify/candidate"
	"golang.org/x/sys/unix"
)

// proxyTarget is separate from source, Go caches and writable work.
const proxyTarget = "/highbay-goproxy"

// checkProxyTargets keeps a source mounted at its original absolute path
// from shadowing the proxy, or gaining a new mount inside its own tree.
func checkProxyTargets(mounts []candidate.Mount) error {
	for _, mount := range mounts {
		target := path.Clean(mount.Target)
		if target == "/" || target == proxyTarget || strings.HasPrefix(target, proxyTarget+"/") {
			return errors.New("a check mount overlaps the reserved GOPROXY directory " + proxyTarget)
		}
	}
	return nil
}

// dockerGoProxy translates only operative file entries. As in cmd/go's
// modfetch.proxyList, each separator belongs to the entry before it, empty
// entries are skipped, and direct and off end the search. Do not echo a
// malformed URL, which may contain credentials, in a check result.
func dockerGoProxy(env []string, excluded ...string) ([]string, []candidate.Mount, error) {
	var mounts []candidate.Mount
	seen := false
	for i, setting := range env {
		list, ok := strings.CutPrefix(setting, "GOPROXY=")
		if !ok {
			continue
		}
		// The operator's go env emits one value. A second value in
		// helper input could otherwise grant a directory Go never uses.
		if seen {
			return nil, nil, errors.New("duplicate GOPROXY setting")
		}
		seen = true
		if !strings.Contains(strings.ToLower(list), "file:") {
			continue
		}
		var out strings.Builder
		out.WriteString("GOPROXY=")
		for list != "" {
			entry, separator := list, ""
			if n := strings.IndexAny(list, ",|"); n >= 0 {
				entry, separator, list = list[:n], list[n:n+1], list[n+1:]
			} else {
				list = ""
			}
			token := strings.TrimSpace(entry)
			switch {
			case token == "direct" || token == "off":
				// Keep a trailing separator: Go distinguishes a lone
				// "direct" from a list when applying GONOPROXY.
				list = ""
			case len(token) >= 5 && strings.EqualFold(token[:5], "file:"):
				dir, err := proxyDirectory(token, excluded)
				if err != nil {
					return nil, nil, fmt.Errorf("GOPROXY file entry %d: %w", len(mounts)+1, err)
				}
				target := proxyTarget + "/" + strconv.Itoa(len(mounts))
				mounts = append(mounts, candidate.Mount{
					Source: dir, Target: target, ReadOnly: true, NonRecursive: true,
				})
				entry = "file://" + target
			}
			out.WriteString(entry)
			out.WriteString(separator)
		}
		env = slices.Clone(env)
		env[i] = out.String()
	}
	return env, mounts, nil
}

// proxyDirectory admits a dedicated private proxy, never a parent or child
// of a checkout, private state or Docker scratch. Use physical identities
// so a different spelling on a case-insensitive filesystem cannot bypass it.
func proxyDirectory(token string, excluded []string) (string, error) {
	u, err := url.Parse(token)
	if err != nil || *u != (url.URL{Scheme: "file", Path: u.Path, RawPath: u.RawPath}) ||
		strings.ContainsAny(token, "?#") || !filepath.IsAbs(u.Path) {
		return "", errors.New("use an absolute file:/// directory URL without credentials, host, query or fragment")
	}
	dir := strings.TrimRight(u.Path, "/")
	if dir == "" || strings.ContainsAny(dir, "\r\n\x00") {
		return "", errors.New("select a dedicated module proxy directory")
	}
	if err := validateCheckInputDir("file proxy", dir, unix.R_OK|unix.X_OK, excluded...); err != nil {
		return "", errors.New("use a symlink-free directory owned by this account with mode 0700 or 0500 outside the project, private state and check directories")
	}
	return dir, nil
}
