#!/usr/bin/env bash
# Download and install a released AEM binary on macOS or Linux.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: ./scripts/install.sh [--version VERSION] [--aem-home PATH] [--android-home PATH] [--no-android] [--profile PATH] [--no-profile]

Downloads the latest AEM release (or VERSION) and installs it in AEM_HOME/bin.
By default, it also adds a small,
marked block to the detected Bash or Zsh profile so new shells receive AEM's
PATH and JAVA_HOME settings. An existing ANDROID_HOME is retained and exported
with ANDROID_SDK_ROOT; otherwise an interactive installer asks for the Android
SDK path. Android integration is optional: leave the prompt empty, pass
--no-android, or run non-interactively to skip it.

The release's checksums.txt.sig signature is verified with OpenSSL 3 or, when
that is missing, with bc. Environment overrides (use only for releases you
trust):
  AEM_ALLOW_UNSIGNED_UPDATE=1     install a release without checksums.txt.sig
  AEM_ALLOW_UNVERIFIED_INSTALL=1  install when neither OpenSSL 3 nor bc exists
EOF
}

quote_sh() {
  printf "'"
  printf '%s' "$1" | sed "s/'/'\\\\''/g"
  printf "'"
}

# Profile helpers. Keep these identical in install.sh, build.sh and
# uninstall.sh so all three agree on the block markers.
aem_block_start='# >>> aem environment >>>'
aem_block_end='# <<< aem environment <<<'

# resolve_profile prints the file a profile path finally refers to. Editing the
# resolved file keeps dotfile-manager symlinks such as ~/.zshrc intact.
resolve_profile() {
  local path="$1" link depth=0
  while [ -L "$path" ]; do
    depth=$((depth + 1))
    if [ "$depth" -gt 40 ]; then
      echo "Too many levels of symbolic links: $1" >&2
      return 1
    fi
    link="$(readlink "$path")"
    case "$link" in
      /*) path="$link" ;;
      *) path="$(dirname -- "$path")/$link" ;;
    esac
  done
  printf '%s\n' "$path"
}

# remove_profile_block deletes the marked AEM block (and the blank line that
# precedes it) from a regular profile file. The edited copy keeps the original
# file mode and replaces the file in its own directory. A start marker without
# a matching end marker is left alone rather than dropping the rest of the file.
remove_profile_block() {
  local profile="$1" temp status=0
  [ -f "$profile" ] || return 0
  grep -qxF -- "$aem_block_start" "$profile" || return 0
  temp="$(mktemp "${profile}.aem.XXXXXX")"
  cp -p -- "$profile" "$temp"
  awk -v start="$aem_block_start" -v end="$aem_block_end" '
    function flush() { while (blanks > 0) { print ""; blanks-- } }
    skipping && $0 == end { skipping = 0; next }
    skipping { next }
    $0 == start { if (blanks > 0) blanks--; flush(); skipping = 1; next }
    $0 == "" { blanks++; next }
    { flush(); print }
    END { if (skipping) exit 3; flush() }
  ' "$profile" > "$temp" || status=$?
  if [ "$status" -ne 0 ]; then
    rm -f -- "$temp"
    if [ "$status" -eq 3 ]; then
      echo "$profile contains '$aem_block_start' without a matching '$aem_block_end'; refusing to edit it. Remove the partial AEM block manually." >&2
    fi
    return 1
  fi
  mv -f -- "$temp" "$profile"
}

# add_profile_block appends the marked block that sources env_file.
add_profile_block() {
  local profile="$1" env_file="$2"
  {
    printf '\n%s\n' "$aem_block_start"
    printf 'if [ -f %s ]; then\n' "$(quote_sh "$env_file")"
    printf '  . %s\n' "$(quote_sh "$env_file")"
    printf 'fi\n%s\n' "$aem_block_end"
  } >> "$profile"
}

# >>> aem release signature helpers >>>
# Release signature helpers. Releases publish checksums.txt.sig, an Ed25519
# signature of checksums.txt written by internal/tools/releasesign as one line
# "aem-ed25519 <keyid> <base64 signature>". trusted_release_keys lists the
# trusted keys as "<keyid>:<base64 DER SubjectPublicKeyInfo>" (the raw 32-byte
# key behind the 302a300506032b6570032100 prefix), separated by spaces. Keep
# it in sync with internal/selfupdate/trusted_keys.go;
# TestInstallScriptsTrustTheSameKeys checks that, and
# TestInstallScriptVerifiesSignatures runs these helpers against signatures
# made by the Go code.
trusted_release_keys="7d0d1cc48ace7506:MCowBQYDK2VwAyEACotjYqFO424A4JWN9Y4wuitSkQXJYhEn14cXnuDAIEk="
ed25519_spki_prefix_hex="302a300506032b6570032100"

# The signature is checked with OpenSSL 3 when one is found (on PATH, or the
# Homebrew openssl@3), and otherwise with the bc verifier below, so stock
# macOS (LibreSSL) and systems with OpenSSL 1.x still verify it.
openssl3_candidates="openssl openssl3 /opt/homebrew/opt/openssl@3/bin/openssl /usr/local/opt/openssl@3/bin/openssl /home/linuxbrew/.linuxbrew/opt/openssl@3/bin/openssl"
bc_command="bc"

# verify_release_signature returns this when no verifier is available.
no_signature_verifier=10

# find_openssl3 prints the first of openssl3_candidates that is OpenSSL 3 or
# newer, whose pkeyutl verifies raw Ed25519 signatures. LibreSSL (macOS's
# default openssl) and OpenSSL 1.x cannot.
find_openssl3() {
  local candidate path
  for candidate in $openssl3_candidates; do
    path="$(command -v "$candidate" 2>/dev/null)" || continue
    case "$("$path" version 2>/dev/null)" in
      "OpenSSL "[3-9].*|"OpenSSL "[1-9][0-9]*)
        printf '%s\n' "$path"
        return 0
        ;;
    esac
  done
  return 1
}

# b64_to_hex prints the lowercase hex bytes of standard base64 input.
b64_to_hex() {
  printf '%s' "$1" | awk '
    BEGIN {
      alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
      for (i = 0; i < 64; i++) value[substr(alphabet, i + 1, 1)] = i
    }
    { text = text $0 }
    END {
      out = ""; bits = 0; acc = 0
      for (i = 1; i <= length(text); i++) {
        c = substr(text, i, 1)
        if (c == "=") break
        if (!(c in value)) exit 1
        acc = acc * 64 + value[c]; bits += 6
        if (bits >= 8) {
          bits -= 8; byte = int(acc / 2 ^ bits); acc -= byte * 2 ^ bits
          out = out sprintf("%02x", byte)
        }
      }
      print out
    }'
}

# hex_to_le_bc prints hex bytes (in byte order) as the uppercase hex digits
# of the little-endian integer they encode, the form bc reads with ibase=16.
hex_to_le_bc() {
  printf '%s' "$1" | awk '{
    out = ""
    for (i = length($0) - 1; i >= 1; i -= 2) out = out substr($0, i, 2)
    print toupper(out)
  }'
}

# sha512_hex prints the lowercase hex SHA-512 of standard input.
sha512_hex() {
  if command -v sha512sum >/dev/null 2>&1; then
    sha512sum | awk '{ print $1 }'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 512 | awk '{ print $1 }'
  elif command -v openssl >/dev/null 2>&1; then
    openssl dgst -sha512 | awk '{ print $NF }'
  else
    return 1
  fi
}

# can_verify_with_bc succeeds when bc and a SHA-512 tool are available.
can_verify_with_bc() {
  command -v "$bc_command" >/dev/null 2>&1 || return 1
  command -v sha512sum >/dev/null 2>&1 || command -v shasum >/dev/null 2>&1 ||
    command -v openssl >/dev/null 2>&1
}

# verify_ed25519_bc FILE PUBLIC_KEY_HEX SIGNATURE_HEX verifies an Ed25519
# signature (RFC 8032, with a canonical S, checked like Go's crypto/ed25519)
# using only bc, awk and a SHA-512 tool. It computes [S]B - [k]A in extended
# twisted Edwards coordinates and compares its encoding with R.
verify_ed25519_bc() {
  local file="$1" key_hex="$2" signature_hex="$3" r_hex s_hex digest result
  if [ "${#key_hex}" -ne 64 ] || [ "${#signature_hex}" -ne 128 ]; then
    return 1
  fi
  r_hex="${signature_hex:0:64}"
  s_hex="${signature_hex:64:64}"
  # k = SHA-512(R || A || message).
  # The format string is on purpose: it holds only \xHH escapes built from the
  # hex that b64_to_hex produced, so printf writes R || A as raw bytes.
  # shellcheck disable=SC2059
  digest="$({ printf "$(printf '%s' "$r_hex$key_hex" | sed 's/../\\x&/g')"; cat "$file"; } | sha512_hex)" || return 1
  printf '%s' "$digest" | grep -Eq '^[0-9a-f]{128}$' || return 1
  result="$({
    printf 'ibase=16\nka=%s\nra=%s\nsa=%s\nha=%s\nibase=A\n' \
      "$(hex_to_le_bc "$key_hex")" "$(hex_to_le_bc "$r_hex")" \
      "$(hex_to_le_bc "$s_hex")" "$(hex_to_le_bc "$digest")"
    cat <<'EOF_BC'
scale = 0
p = 2 ^ 255 - 19
l = 2 ^ 252 + 27742317777372353535851937790883648493
define md(a) {
  a = a % p
  if (a < 0) a = a + p
  return (a)
}
define pw(b, e) {
  auto r
  r = 1
  b = md(b)
  while (e > 0) {
    if (e % 2 == 1) r = (r * b) % p
    b = (b * b) % p
    e = e / 2
  }
  return (r)
}
dc = md(-121665 * pw(121666, p - 2))
dd = md(2 * dc)
define rx(y, sg) {
  auto u, v, w, x
  u = md(y * y - 1)
  v = md(dc * y * y + 1)
  w = md(u * pw(v, p - 2))
  x = pw(w, (p + 3) / 8)
  if (md(x * x - w) != 0) x = md(x * pw(2, (p - 1) / 4))
  if (md(x * x - w) != 0) return (-1)
  if (x == 0) if (sg == 1) return (-1)
  if (x % 2 != sg) x = p - x
  return (x)
}
define pa(x1, y1, z1, t1, x2, y2, z2, t2) {
  auto va, vb, vc, vd, ve, vf, vg, vh
  va = md((y1 - x1) * (y2 - x2))
  vb = md((y1 + x1) * (y2 + x2))
  vc = md(md(t1 * dd) * t2)
  vd = md(2 * z1 * z2)
  ve = vb - va
  vf = vd - vc
  vg = vd + vc
  vh = vb + va
  qx = md(ve * vf)
  qy = md(vg * vh)
  qt = md(ve * vh)
  qz = md(vf * vg)
  return (0)
}
ok = 1
by = md(4 * pw(5, p - 2))
bx = rx(by, 0)
bt = md(bx * by)
ay = ka % (2 ^ 255)
as = ka / (2 ^ 255)
if (ay >= p) ok = 0
if (sa >= l) ok = 0
if (ok == 1) {
  ax = rx(ay, as)
  if (ax < 0) ok = 0
}
if (ok == 1) {
  nx = p - ax
  nt = md(nx * ay)
  kk = ha % l
  qx = 0
  qy = 1
  qz = 1
  qt = 0
  for (i = 255; i >= 0; i--) {
    z = pa(qx, qy, qz, qt, qx, qy, qz, qt)
    w = 2 ^ i
    if ((sa / w) % 2 == 1) z = pa(qx, qy, qz, qt, bx, by, 1, bt)
    if ((kk / w) % 2 == 1) z = pa(qx, qy, qz, qt, nx, ay, 1, nt)
  }
  zi = pw(qz, p - 2)
  ex = md(qx * zi)
  ey = md(qy * zi)
  if (ey + (ex % 2) * 2 ^ 255 != ra) ok = 0
}
ok
EOF_BC
  } | env -u POSIXLY_CORRECT -u BC_ENV_ARGS "$bc_command" 2>/dev/null)" || return 1
  [ "$result" = "1" ]
}

# verify_release_signature FILE SIGNATURE_FILE WORK_DIR checks that
# SIGNATURE_FILE is a valid signature of FILE by a trusted release key and
# prints the key id. It returns $no_signature_verifier when neither OpenSSL 3
# nor bc is available, and 1 for any invalid or untrusted signature.
verify_release_signature() {
  local file="$1" signature_file="$2" work_dir="$3"
  local line scheme key_id signature extra entry spki="" spki_hex signature_hex openssl3
  if [ "$(wc -l < "$signature_file" | tr -d '[:space:]')" -gt 1 ]; then
    echo "checksums.txt.sig must contain exactly one line." >&2
    return 1
  fi
  line="$(tr -d '\r' < "$signature_file")"
  read -r scheme key_id signature extra <<EOF_SIGNATURE || true
$line
EOF_SIGNATURE
  if [ "$scheme" != "aem-ed25519" ] || [ -z "$signature" ] || [ -n "$extra" ] ||
    ! printf '%s' "$key_id" | grep -Eq '^[0-9a-f]{16}$' ||
    ! printf '%s' "$signature" | grep -Eq '^[A-Za-z0-9+/]+={0,2}$'; then
    echo "checksums.txt.sig is not a valid aem-ed25519 signature line." >&2
    return 1
  fi
  for entry in $trusted_release_keys; do
    if [ "${entry%%:*}" = "$key_id" ]; then
      spki="${entry#*:}"
    fi
  done
  if [ -z "$spki" ]; then
    echo "checksums.txt.sig was made by key $key_id, which is not a trusted aem release key." >&2
    return 1
  fi
  signature_hex="$(b64_to_hex "$signature")" || signature_hex=""
  if [ "${#signature_hex}" -ne 128 ]; then
    echo "checksums.txt.sig does not contain a 64-byte Ed25519 signature." >&2
    return 1
  fi
  if openssl3="$(find_openssl3)"; then
    printf -- '-----BEGIN PUBLIC KEY-----\n%s\n-----END PUBLIC KEY-----\n' "$spki" > "$work_dir/release-key.pem"
    printf '%s' "$signature" | "$openssl3" base64 -d -A > "$work_dir/checksums.sig.bin" 2>/dev/null || true
    if ! "$openssl3" pkeyutl -verify -pubin -inkey "$work_dir/release-key.pem" -rawin \
      -in "$file" -sigfile "$work_dir/checksums.sig.bin" >/dev/null 2>&1; then
      echo "checksums.txt.sig is not a valid signature of checksums.txt by key $key_id." >&2
      return 1
    fi
  elif can_verify_with_bc; then
    spki_hex="$(b64_to_hex "$spki")" || spki_hex=""
    if [ "${spki_hex:0:24}" != "$ed25519_spki_prefix_hex" ] || [ "${#spki_hex}" -ne 88 ]; then
      echo "Trusted release key $key_id is not an Ed25519 public key." >&2
      return 1
    fi
    if ! verify_ed25519_bc "$file" "${spki_hex:24}" "$signature_hex"; then
      echo "checksums.txt.sig is not a valid signature of checksums.txt by key $key_id." >&2
      return 1
    fi
  else
    echo "Neither OpenSSL 3 nor bc was found, so the signature of checksums.txt cannot be verified." >&2
    return "$no_signature_verifier"
  fi
  printf '%s\n' "$key_id"
}
# check_release_signature CHECKSUMS SIGNATURE WORK_DIR TAG ARCHIVE_NAME
# succeeds when the install may continue: the signature verifies, or no
# verifier is available and AEM_ALLOW_UNVERIFIED_INSTALL=1 explicitly skips
# the check. It fails closed in every other case.
check_release_signature() {
  local checksums="$1" signature="$2" work_dir="$3" tag="$4" archive="$5" status=0 key_id
  key_id="$(verify_release_signature "$checksums" "$signature" "$work_dir")" || status=$?
  if [ "$status" -eq 0 ]; then
    echo "Verified the checksums.txt signature of $tag (key $key_id)."
    return 0
  fi
  if [ "$status" -ne "$no_signature_verifier" ]; then
    echo "Signature verification of checksums.txt failed for release $tag; refusing to install." >&2
    return 1
  fi
  if [ "${AEM_ALLOW_UNVERIFIED_INSTALL:-}" = "1" ]; then
    echo "WARNING: AEM_ALLOW_UNVERIFIED_INSTALL=1 is set, so the checksums.txt signature of $tag was NOT verified; only its SHA256 checksum is checked." >&2
    return 0
  fi
  echo "Refusing to install $tag without verifying its checksums.txt signature." >&2
  echo "Install bc or OpenSSL 3 (for example with your package manager, or 'brew install openssl@3' on macOS) and rerun." >&2
  echo "To skip the signature check anyway, verify the archive's build provenance yourself (gh attestation verify $archive --repo $github_repository) and rerun with AEM_ALLOW_UNVERIFIED_INSTALL=1." >&2
  return 1
}
# <<< aem release signature helpers <<<

aem_home="${AEM_HOME:-$HOME/.aem}"
android_home="${ANDROID_HOME:-}"
android_home_explicit=0
configure_android=1
profile=""
update_profile=1
release_version="latest"
github_repository="Adaptive-Cloud/aem-go"

while [ "$#" -gt 0 ]; do
  case "$1" in
    --version)
      [ "$#" -ge 2 ] || { echo "--version requires a version" >&2; exit 2; }
      release_version="$2"
      shift 2
      ;;
    --aem-home)
      [ "$#" -ge 2 ] || { echo "--aem-home requires a path" >&2; exit 2; }
      aem_home="$2"
      shift 2
      ;;
    --android-home)
      [ "$#" -ge 2 ] || { echo "--android-home requires a path" >&2; exit 2; }
      android_home="$2"
      android_home_explicit=1
      configure_android=1
      shift 2
      ;;
    --no-android)
      configure_android=0
      shift
      ;;
    --profile)
      [ "$#" -ge 2 ] || { echo "--profile requires a path" >&2; exit 2; }
      profile="$2"
      shift 2
      ;;
    --no-profile)
      update_profile=0
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

case "$(uname -s)" in
  Darwin) release_os="darwin" ;;
  Linux) release_os="linux" ;;
  *)
    echo "This installer supports macOS and Linux. Use scripts/install.ps1 on Windows." >&2
    exit 1
    ;;
esac

case "$(uname -m)" in
  x86_64|amd64) release_arch="amd64" ;;
  arm64|aarch64) release_arch="arm64" ;;
  *)
    echo "Unsupported CPU architecture: $(uname -m)." >&2
    exit 1
    ;;
esac

command -v curl >/dev/null 2>&1 || {
  echo "curl is required to download AEM." >&2
  exit 1
}
command -v tar >/dev/null 2>&1 || {
  echo "tar is required to extract the AEM release archive." >&2
  exit 1
}

if [ "$release_version" != "latest" ] && ! printf '%s' "$release_version" | grep -Eq '^[0-9A-Za-z._-]+$'; then
  echo "Invalid version: $release_version" >&2
  exit 2
fi

# Android integration is optional. Use an existing SDK when one is configured,
# offer a prompt when a terminal is available, and otherwise skip it so
# Node/Java-only and non-interactive installs still complete.
if [ "$configure_android" -eq 1 ]; then
  if [ -n "$android_home" ] && [ -d "$android_home" ]; then
    android_home="$(CDPATH='' cd -- "$android_home" && pwd)"
    echo "Using existing Android SDK at $android_home."
  elif [ "$android_home_explicit" -eq 1 ]; then
    echo "Android SDK directory does not exist: $android_home" >&2
    exit 2
  else
    if [ -n "$android_home" ]; then
      echo "ANDROID_HOME does not exist: $android_home" >&2
    fi
    android_home=""
    if { : </dev/tty; } 2>/dev/null; then
      while :; do
        if ! read -r -p "Android SDK path (ANDROID_HOME, leave empty to skip): " android_home </dev/tty; then
          android_home=""
        fi
        [ -n "$android_home" ] || break
        if [ -d "$android_home" ]; then
          android_home="$(CDPATH='' cd -- "$android_home" && pwd)"
          break
        fi
        echo "That directory does not exist. Enter an existing Android SDK path or leave it empty." >&2
      done
    fi
    if [ -z "$android_home" ]; then
      configure_android=0
    fi
  fi
fi
if [ "$configure_android" -eq 0 ]; then
  echo "Skipping Android SDK environment setup. Re-run with --android-home PATH to add it later."
fi

if [ "$update_profile" -eq 1 ] && [ -z "$profile" ]; then
  case "${SHELL:-}" in
    */zsh) profile="$HOME/.zshrc" ;;
    */bash|"") profile="$HOME/.bashrc" ;;
    *)
      echo "Could not determine a Bash or Zsh profile from SHELL. Re-run with --profile PATH or --no-profile." >&2
      exit 1
      ;;
  esac
fi

bin_dir="$aem_home/bin"
env_file="$aem_home/env.sh"
mkdir -p "$bin_dir"
temporary_dir="$(mktemp -d "${TMPDIR:-/tmp}/aem-install.XXXXXX")"
temporary_binary="$bin_dir/aem.$$.tmp"
trap 'rm -rf "$temporary_dir" "$temporary_binary"' EXIT

if [ "$release_version" = "latest" ]; then
  release_api="https://api.github.com/repos/$github_repository/releases/latest"
else
  release_api="https://api.github.com/repos/$github_repository/releases/tags/v$release_version"
fi
release_json="$(curl --fail --location --retry 3 --silent --show-error \
  -H 'Accept: application/vnd.github+json' "$release_api")" || {
  echo "Could not find AEM release '$release_version'." >&2
  exit 1
}
release_tag="$(printf '%s\n' "$release_json" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p')"
[ -n "$release_tag" ] || { echo "The release response did not include a tag name." >&2; exit 1; }
archive_version="${release_tag#v}"
archive_name="aem_${archive_version}_${release_os}_${release_arch}.tar.gz"
archive_url="$(printf '%s\n' "$release_json" | sed -n 's|.*"browser_download_url"[[:space:]]*:[[:space:]]*"\([^"]*/'"$archive_name"'\)".*|\1|p')"
checksums_url="$(printf '%s\n' "$release_json" | sed -n 's|.*"browser_download_url"[[:space:]]*:[[:space:]]*"\([^"]*/checksums.txt\)".*|\1|p')"
signature_url="$(printf '%s\n' "$release_json" | sed -n 's|.*"browser_download_url"[[:space:]]*:[[:space:]]*"\([^"]*/checksums.txt.sig\)".*|\1|p')"

if [ -z "$archive_url" ] || [ -z "$checksums_url" ]; then
  echo "Release $release_tag does not contain $archive_name and checksums.txt." >&2
  exit 1
fi

# Like `aem update`, refuse a release without checksums.txt.sig unless
# AEM_ALLOW_UNSIGNED_UPDATE=1 explicitly allows one (releases published before
# release signing have none). A present signature must verify: an invalid or
# untrusted one is always fatal, and when no verifier (OpenSSL 3 or bc) is
# available the install is refused unless AEM_ALLOW_UNVERIFIED_INSTALL=1.
if [ -z "$signature_url" ]; then
  if [ "${AEM_ALLOW_UNSIGNED_UPDATE:-}" = "1" ]; then
    echo "WARNING: Release $release_tag has no checksums.txt.sig. AEM_ALLOW_UNSIGNED_UPDATE=1 is set, so its checksums are NOT verified against the aem release signing key." >&2
  else
    echo "Release $release_tag has no checksums.txt.sig, so its checksums cannot be verified against the aem release signing key; refusing to install." >&2
    echo "Releases published before release signing are unsigned. To install one anyway, rerun with AEM_ALLOW_UNSIGNED_UPDATE=1 (only if you trust that release)." >&2
    exit 1
  fi
fi

archive_path="$temporary_dir/$archive_name"
checksums_path="$temporary_dir/checksums.txt"
signature_path="$temporary_dir/checksums.txt.sig"
curl --fail --location --retry 3 --silent --show-error "$checksums_url" -o "$checksums_path"
if [ -n "$signature_url" ]; then
  curl --fail --location --retry 3 --silent --show-error "$signature_url" -o "$signature_path"
  check_release_signature "$checksums_path" "$signature_path" "$temporary_dir" "$release_tag" "$archive_name" || exit 1
fi

echo "Downloading AEM $release_tag for $release_os/$release_arch..."
curl --fail --location --retry 3 --silent --show-error "$archive_url" -o "$archive_path"
expected_checksum="$(awk -v name="$archive_name" '$2 == name || $2 == "*" name { print $1; exit }' "$checksums_path")"
[ -n "$expected_checksum" ] || { echo "No checksum found for $archive_name." >&2; exit 1; }

if command -v sha256sum >/dev/null 2>&1; then
  actual_checksum="$(sha256sum "$archive_path" | awk '{ print $1 }')"
else
  command -v shasum >/dev/null 2>&1 || { echo "sha256sum or shasum is required to verify the download." >&2; exit 1; }
  actual_checksum="$(shasum -a 256 "$archive_path" | awk '{ print $1 }')"
fi
if [ "$actual_checksum" != "$expected_checksum" ]; then
  echo "Checksum verification failed for $archive_name." >&2
  exit 1
fi

mkdir "$temporary_dir/unpacked"
tar -xzf "$archive_path" -C "$temporary_dir/unpacked"
released_binary="$temporary_dir/unpacked/aem"
[ -f "$released_binary" ] || { echo "Release archive did not contain an aem binary." >&2; exit 1; }
install -m 0755 "$released_binary" "$temporary_binary"
mv -f "$temporary_binary" "$bin_dir/aem"

{
  cat <<EOF
# Managed by AEM's install.sh. It is sourced by your shell profile.
export AEM_HOME=$(quote_sh "$aem_home")

aem_prepend_path() {
  case ":\${PATH-}:" in
    *":\$1:"*) ;;
    *) PATH="\$1\${PATH:+:\$PATH}" ;;
  esac
}

aem_prepend_path "\$AEM_HOME/bin"
aem_prepend_path "\$AEM_HOME/current/node/bin"

# AEM normalizes macOS JDK archives so their Java home is always available at
# Contents/Home. Keep that stable path even before a JDK is selected: aem use
# only swaps the current/java link, so the shell sees the new JDK immediately.
aem_java_home="\$AEM_HOME/current/java"
if [ "\$(uname -s)" = "Darwin" ]; then
  aem_java_home="\$aem_java_home/Contents/Home"
fi
export JAVA_HOME="\$aem_java_home"
aem_prepend_path "\$JAVA_HOME/bin"
unset aem_java_home

EOF
  if [ "$configure_android" -eq 1 ]; then
    printf 'aem_prepend_path %s\n' "$(quote_sh "$android_home/platform-tools")"
    printf 'aem_prepend_path %s\n' "$(quote_sh "$android_home/cmdline-tools/latest/bin")"
  fi
  printf 'unset -f aem_prepend_path\nexport PATH\n'
  if [ "$configure_android" -eq 1 ]; then
    printf '\nexport ANDROID_HOME=%s\n' "$(quote_sh "$android_home")"
    printf 'export ANDROID_SDK_ROOT=%s\n' "$(quote_sh "$android_home")"
  fi
} > "$env_file"
chmod 0644 "$env_file"

if [ "$update_profile" -eq 1 ]; then
  profile_target="$(resolve_profile "$profile")"
  mkdir -p "$(dirname -- "$profile_target")"
  touch "$profile_target"
  remove_profile_block "$profile_target"
  add_profile_block "$profile_target" "$env_file"
  echo "Installed AEM to $bin_dir/aem and updated $profile."
  echo "Open a new terminal or run: . $(quote_sh "$profile")"
else
  echo "Installed AEM to $bin_dir/aem."
  echo "To configure this shell, run: . $(quote_sh "$env_file")"
fi
