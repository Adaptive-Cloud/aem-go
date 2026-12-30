#!/usr/bin/env bash
# Build and install AEM from this checked-out source tree. It never downloads
# an AEM release or clones source from source control.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: ./scripts/build.sh [--aem-home PATH] [--android-home PATH] [--no-android] [--profile PATH] [--no-profile]

Builds the current AEM source checkout and installs it in AEM_HOME/bin. By
default, it also adds a marked block to the detected Bash or Zsh profile so new
shells receive AEM's PATH and JAVA_HOME, plus ANDROID_HOME and ANDROID_SDK_ROOT
when an Android SDK is configured. Android integration is optional: leave the
prompt empty, pass --no-android, or run non-interactively to skip it.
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

repo_root="$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
aem_home="${AEM_HOME:-$HOME/.aem}"
android_home="${ANDROID_HOME:-}"
android_home_explicit=0
configure_android=1
profile=""
update_profile=1

while [ "$#" -gt 0 ]; do
  case "$1" in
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

command -v go >/dev/null 2>&1 || {
  echo "Go is required to build AEM from source." >&2
  exit 1
}
[ -f "$repo_root/go.mod" ] || {
  echo "Could not find go.mod in the AEM source tree: $repo_root" >&2
  exit 1
}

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
temporary_dir="$(mktemp -d "${TMPDIR:-/tmp}/aem-build.XXXXXX")"
temporary_binary="$temporary_dir/aem"
trap 'rm -rf "$temporary_dir"' EXIT

# source_build_version turns `git describe --tags --long --always --dirty`
# output into a version that `aem update` never mistakes for an older release:
# commits past a tag and local changes go into semver build metadata ("+...",
# which semver comparison ignores) instead of a prerelease suffix ("-...", which
# sorts before the tag). For example v1.0.5-3-g65cbfc0-dirty becomes
# 1.0.5+3.g65cbfc0.dirty, v1.0.5-0-g65cbfc0 becomes 1.0.5, and an untagged
# checkout becomes dev+g65cbfc0, which is reported as a development build.
source_build_version() {
  local described="$1" dirty="" metadata=""
  case "$described" in
    *-dirty)
      dirty="dirty"
      described="${described%-dirty}"
      ;;
  esac
  if [[ "$described" =~ ^(.+)-([0-9]+)-g([0-9a-f]+)$ ]]; then
    local tag="${BASH_REMATCH[1]#v}" distance="${BASH_REMATCH[2]}" hash="${BASH_REMATCH[3]}"
    if [ "$distance" != "0" ]; then
      metadata="${distance}.g${hash}"
    fi
    if [ -n "$dirty" ]; then
      metadata="${metadata:+$metadata.}$dirty"
    fi
    printf '%s%s\n' "$tag" "${metadata:++$metadata}"
  else
    printf 'dev+g%s%s\n' "$described" "${dirty:+.$dirty}"
  fi
}

build_version="dev"
build_commit="none"
if command -v git >/dev/null 2>&1 && git -C "$repo_root" rev-parse --git-dir >/dev/null 2>&1; then
  if described="$(git -C "$repo_root" describe --tags --long --always --dirty 2>/dev/null)"; then
    build_version="$(source_build_version "$described")"
  fi
  build_commit="$(git -C "$repo_root" rev-parse --short HEAD 2>/dev/null || printf 'none')"
fi
build_date="$(date -u '+%Y-%m-%dT%H:%M:%SZ')"
build_ldflags=(
  -s -w
  -X "aem/cmd.Version=${build_version}"
  -X "aem/cmd.Commit=${build_commit}"
  -X "aem/cmd.BuildDate=${build_date}"
)

echo "Building AEM ${build_version} from $repo_root..."
(
  cd "$repo_root"
  go build -trimpath -ldflags "${build_ldflags[*]}" -o "$temporary_binary" .
)
chmod 0755 "$temporary_binary"
mv -f "$temporary_binary" "$bin_dir/aem"

{
  cat <<EOF
# Managed by AEM's build.sh. It is sourced by your shell profile.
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
# Contents/Home, including wrapped Zulu 8 bundles.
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
  echo "Built and installed AEM to $bin_dir/aem and updated $profile."
  echo "Open a new terminal or run: . $(quote_sh "$profile")"
else
  echo "Built and installed AEM to $bin_dir/aem."
  echo "To configure this shell, run: . $(quote_sh "$env_file")"
fi
