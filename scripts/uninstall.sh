#!/usr/bin/env bash
# Remove AEM's shell integration and installed CLI on macOS or Linux.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: ./scripts/uninstall.sh [--aem-home PATH] [--profile PATH] [--remove-data]

Removes the AEM executable and its marked shell-profile integration. Managed
runtimes in AEM_HOME are retained unless --remove-data is supplied.
--remove-data refuses to delete "/", your home directory or one of its parents,
or a directory that does not look like an AEM home (it must contain
sys_installed/ or the env.sh written by AEM's installer).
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

# looks_like_aem_home succeeds only for a directory that AEM or its installer
# created: one with sys_installed/ or an AEM-managed env.sh/installer state.
looks_like_aem_home() {
  local dir="$1"
  [ -d "$dir/sys_installed" ] && return 0
  [ -f "$dir/installer-environment.json" ] && return 0
  [ -f "$dir/env.sh" ] && grep -q "^# Managed by AEM's" "$dir/env.sh" && return 0
  return 1
}

refuse_remove_data() {
  echo "Refusing to remove AEM_HOME $aem_home: $1" >&2
  echo "Nothing was changed. Fix AEM_HOME or pass --aem-home PATH." >&2
  exit 1
}

aem_home="${AEM_HOME:-$HOME/.aem}"
profile=""
remove_data=0

while [ "$#" -gt 0 ]; do
  case "$1" in
    --aem-home)
      [ "$#" -ge 2 ] || { echo "--aem-home requires a path" >&2; exit 2; }
      aem_home="$2"
      shift 2
      ;;
    --profile)
      [ "$#" -ge 2 ] || { echo "--profile requires a path" >&2; exit 2; }
      profile="$2"
      shift 2
      ;;
    --remove-data) remove_data=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

case "$(uname -s)" in
  Darwin|Linux) ;;
  *) echo "This uninstaller supports macOS and Linux. Use scripts/uninstall.ps1 on Windows." >&2; exit 1 ;;
esac

# Validate --remove-data before changing anything, so an unsafe AEM_HOME fails
# closed and leaves the profile and executable untouched.
remove_target=""
if [ "$remove_data" -eq 1 ]; then
  [ -n "$aem_home" ] || refuse_remove_data "the path is empty"
  if [ -e "$aem_home" ] || [ -L "$aem_home" ]; then
    [ -d "$aem_home" ] || refuse_remove_data "it is not a directory"
    remove_target="$(CDPATH='' cd -P -- "$aem_home" && pwd -P)" || refuse_remove_data "it cannot be resolved"
    if [ -z "$remove_target" ] || [ "$remove_target" = "/" ]; then
      refuse_remove_data "it is the filesystem root"
    fi
    for protected in "${HOME:-}" ~; do
      [ -n "$protected" ] || continue
      protected_physical="$(CDPATH='' cd -P -- "$protected" 2>/dev/null && pwd -P)" || protected_physical="$protected"
      case "${protected_physical%/}/" in
        "${remove_target%/}/"*) refuse_remove_data "it is your home directory or one of its parents" ;;
      esac
    done
    looks_like_aem_home "$remove_target" || refuse_remove_data "it does not look like an AEM home (no sys_installed/ or AEM-managed env.sh)"
  fi
fi

if [ -z "$profile" ]; then
  case "${SHELL:-}" in
    */zsh) profile="$HOME/.zshrc" ;;
    */bash|"") profile="$HOME/.bashrc" ;;
    *) profile="" ;;
  esac
fi

if [ -n "$profile" ]; then
  profile_target="$(resolve_profile "$profile")"
  remove_profile_block "$profile_target"
  echo "Removed AEM shell integration from $profile."
fi

# .aem.update.lock is the lock `aem update` keeps next to the executable.
rm -f "$aem_home/bin/aem" "$aem_home/bin/.aem.update.lock" "$aem_home/env.sh"
rmdir "$aem_home/bin" 2>/dev/null || true

if [ "$remove_data" -eq 1 ]; then
  if [ -n "$remove_target" ]; then
    rm -rf -- "$remove_target"
    if [ -L "$aem_home" ]; then
      rm -f -- "$aem_home"
    fi
    echo "Removed AEM and all managed data from $remove_target."
  else
    echo "Removed the AEM executable. $aem_home does not exist, so there was no managed data to remove."
  fi
else
  echo "Removed the AEM executable. Managed data in $aem_home was retained."
  echo "Use --remove-data to delete managed runtimes and SDKs as well."
fi
