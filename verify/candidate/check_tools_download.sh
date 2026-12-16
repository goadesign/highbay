# Resolve the requested tool names using the pinned image's APT sources and
# keyring. Only /work is writable and it contains no project files or tokens.
set -eu
cd /work

fail() {
    printf '%s\n' "$*" >&2
    exit 1
}

# A test can find tools already present in the base without using the network.
: > missing
for tool do
    case "$tool" in
        ''|[!a-zA-Z0-9]*|*[!a-zA-Z0-9._+-]*) fail "Invalid check tool name: $tool" ;;
    esac
    for directory in /usr/local/go/bin /usr/bin /bin; do
        if [ -f "$directory/$tool" ] && [ -x "$directory/$tool" ]; then
            continue 2
        fi
    done
    printf '%s\n' "$tool" >> missing
done
if [ ! -s missing ]; then
    exit 0
fi

mkdir -p lists archives probe
sha256sum /usr/local/go/bin/go > go.sha256
export APT_CONFIG=/work/apt.conf
cat > "$APT_CONFIG" <<'EOF'
Dir::State::lists "/work/lists";
Dir::Cache::archives "/work/archives";
Dir::Cache::pkgcache "";
Dir::Cache::srcpkgcache "";
Debug::NoLocking "true";
APT::Update::Error-Mode "any";
Acquire::Retries "0";
EOF
apt-get update

candidate_version() {
    apt-cache policy "$1" | awk '$1 == "Candidate:" && $2 != "(none)" { print $2 }'
}

# An exact-name package is usable only if the authenticated archive contains
# the requested executable at a location on the check's PATH.
has_executable() {
    dpkg-deb --fsys-tarfile "$1" | tar -tvf - | awk -v tool="$2" '
        ($NF == "./usr/bin/" tool || $NF == "./bin/" tool) &&
        substr($1, 1, 1) == "-" && substr($1, 10, 1) == "x" { found = 1 }
        END { if (!found) exit 1 }
    '
}

# Fetch the larger authenticated executable index only when the exact-name
# package cannot prove ownership. All matching owners must agree.
contents_owner() {
    if [ ! -f /work/contents-indexes ]; then
        cat >> "$APT_CONFIG" <<'EOF'
Acquire::IndexTargets::deb::Contents-deb {
  MetaKey "$(COMPONENT)/Contents-$(ARCHITECTURE)";
  ShortDescription "Contents-$(ARCHITECTURE)";
  Description "$(RELEASE)/$(COMPONENT) $(ARCHITECTURE) Contents";
  KeepCompressed "true";
};
EOF
        apt-get update >&2 || return 1
        apt-get indextargets --format '$(FILENAME)' 'Identifier: Contents-deb' > /work/contents-indexes || return 1
    fi
    while IFS= read -r index; do
        if [ -f "$index" ]; then
            /usr/lib/apt/apt-helper cat-file "$index" | awk -v tool="$1" '
                $1 == "usr/bin/" tool || $1 == "bin/" tool {
                    count = split($2, owners, ",")
                    for (i = 1; i <= count; i++) {
                        sub(/^.*\//, "", owners[i])
                        print owners[i]
                    }
                }
            '
        fi
    done < /work/contents-indexes | sort -u
}

apt_download() {
    (cd /work/probe && apt-get download "$1" >&2)
}

: > selected
while IFS= read -r tool; do
    package=$tool
    version=$(candidate_version "$package")
    if [ -n "$version" ]; then
        apt_download "$package=$version"
        # The probe directory may already contain this package for a
        # different requested command. APT picks one exact version/arch.
        for deb in /work/probe/"${package}"_*.deb; do
            if has_executable "$deb" "$tool"; then
                mv "$deb" /work/archives/
                printf '%s=%s\n' "$package" "$version" >> selected
                continue 2
            fi
        done
    fi

    package=$(contents_owner "$tool") || fail "Could not read signed executable ownership for $tool"
    case "$package" in
        ''|[!a-z0-9]*|*[!a-z0-9.+-]*) fail "No unique signed archive package supplies $tool on the check PATH" ;;
    esac
    version=$(candidate_version "$package")
    [ -n "$version" ] || fail "The archive package $package that supplies $tool has no eligible version"
    printf '%s=%s\n' "$package" "$version" >> selected
done < missing

# Simulate the exact install against the existing base package database. Only
# additive changes are allowed, so preparation cannot replace base tooling.
sort -u selected > packages
set --
while IFS= read -r package; do
    set -- "$@" "$package"
done < packages
apt-get -s --no-install-recommends --no-upgrade --no-remove install "$@" > plan
cat plan
grep -Eq '^0 upgraded, [1-9][0-9]* newly installed, 0 to remove' plan ||
    fail "Check tools require replacing a package in the pinned Go image"
apt-get -y --download-only --no-install-recommends --no-upgrade --no-remove install "$@"

# Verify every downloaded artifact against the exact package, version and
# architecture in the authenticated index. Multiple distinct hashes refuse.
cd /work/archives
: > SHA256SUMS
for deb in ./*.deb; do
    package=$(dpkg-deb -f "$deb" Package)
    version=$(dpkg-deb -f "$deb" Version)
    architecture=$(dpkg-deb -f "$deb" Architecture)
    expected=$(apt-cache show "$package=$version" | awk -v arch="$architecture" '
        BEGIN { RS = ""; FS = "\n" }
        {
            matches = 0; sha = ""
            for (i = 1; i <= NF; i++) {
                if ($i == "Architecture: " arch) matches = 1
                if ($i ~ /^SHA256: /) sha = substr($i, 9)
            }
            if (matches && sha != "") print sha
        }
    ' | sort -u)
    [ "${#expected}" = 64 ] || fail "No unique authenticated hash for $package $version ($architecture)"
    printf '%s  %s\n' "$expected" "$deb" >> SHA256SUMS
    printf 'Prepared %s %s (%s) sha256:%s\n' "$package" "$version" "$architecture" "$expected"
done
sha256sum -c SHA256SUMS
