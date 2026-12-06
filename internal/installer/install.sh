#!/bin/sh
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

set -eu

fail() { printf 'assistant-sandbox installer: %s\n' "$*" >&2; exit 1; }

version=
assets=
while [ "$#" -gt 0 ]; do
  case "$1" in
    --version) [ "$#" -gt 1 ] || fail '--version requires a release tag'; version=$2; shift ;;
    --asset-dir) [ "$#" -gt 1 ] || fail '--asset-dir requires a directory'; assets=$2; shift ;;
    -h|--help) printf 'Usage: sh install.sh [--version TAG | --asset-dir DIRECTORY]\n'; exit 0 ;;
    *) fail "unknown option $1" ;;
  esac
  shift
done

[ "$(uname -s):$(uname -m)" = Linux:x86_64 ] || fail 'this installer requires Linux x86-64'
[ -z "$version" ] || [ -z "$assets" ] || fail 'choose either --version or --asset-dir'
install_dir=${ASSISTANT_SANDBOX_INSTALL_DIR:-"$HOME/.local/bin"}
mkdir -p -- "$install_dir"
install_dir=$(cd "$install_dir" && pwd -P)
repository=${ASSISTANT_SANDBOX_RELEASE_REPOSITORY:-}
origin_file=$install_dir/.assistant-sandbox-release-repository
if [ -z "$repository" ] && [ -f "$origin_file" ]; then
  repository=$(cat -- "$origin_file")
fi
repository=${repository:-Cosmic-Developers-Union/assistant-sandbox}
printf '%s\n' "$repository" | grep -Eq '^[A-Za-z0-9-]+/[A-Za-z0-9_.-]+$' || fail 'expected a GitHub release repository as OWNER/REPO'
repo=https://github.com/$repository/releases
release=$repo/latest/download
if [ -n "$version" ]; then
  case "$version" in
    *[!a-zA-Z0-9.+-]*) fail 'invalid release tag' ;;
    v[0-9]*) release=$repo/download/$version ;;
    *) fail 'expected a release tag such as v0.3.7' ;;
  esac
fi

receive() {
  if [ -n "$assets" ]; then
    cp -- "$assets/$1" "$2"
  elif command -v curl >/dev/null 2>&1; then
    curl -fLSs --retry 2 --output "$2" "$release/$1"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO "$2" "$release/$1"
  else
    fail 'install curl or wget, or use --asset-dir'
  fi
}

stage=$(mktemp -d "$install_dir/.assistant-sandbox.XXXXXXXX")
trap 'rm -rf -- "$stage"' 0
trap 'exit 1' HUP INT TERM

destination=$install_dir/assistant-sandbox
receive SHA256SUMS "$stage/SHA256SUMS" || fail 'could not download SHA256SUMS'

release_checksum() {
  awk -v asset="$1" -v optional="${2:-0}" '
    { name = $2; sub(/^\*/, "", name) }
    name == asset { count++; if (length($1) == 64 && $1 !~ /[^0-9a-fA-F]/) hash = tolower($1) }
    END {
      if (!count && optional) exit 0
      if (count != 1 || hash == "") exit 1
      print hash
    }
  ' "$stage/SHA256SUMS" || fail "SHA256SUMS must have one SHA-256 for $1"
}

matches_checksum() {
  printf '%s  %s\n' "$1" "$2" | (cd "$3" && sha256sum --check --status)
}

asset=assistant-sandbox-cli-linux-amd64
expected=$(release_checksum "$asset" 1) || exit 1
if [ -n "$expected" ]; then
  bundle_asset=assistant-sandbox-core-linux-amd64.bundle
  bundle_hash=$(release_checksum "$bundle_asset") || exit 1
  bundle_dir=$install_dir/.assistant-sandbox-bundles
  bundle_file=$bundle_hash.bundle
  mkdir -p -- "$bundle_dir"
  if [ -f "$bundle_dir/$bundle_file" ] && matches_checksum "$bundle_hash" "$bundle_file" "$bundle_dir"; then
    printf 'Reusing the installed guest bundle.\n'
  else
    printf 'Downloading or copying %s...\n' "$bundle_asset"
    receive "$bundle_asset" "$stage/$bundle_file" || fail "could not download $bundle_asset"
    matches_checksum "$bundle_hash" "$bundle_file" "$stage" || fail 'SHA-256 verification failed for the downloaded guest bundle'
    mv -fT -- "$stage/$bundle_file" "$bundle_dir/$bundle_file"
  fi
else
  asset=assistant-sandbox-linux-amd64
  expected=$(release_checksum "$asset") || exit 1
fi

if [ ! -L "$destination" ] && [ -f "$destination" ] && matches_checksum "$expected" assistant-sandbox "$install_dir"; then
  chmod u+x "$destination"
  printf 'The selected version is already installed.\n'
else
  printf 'Downloading or copying %s...\n' "$asset"
  receive "$asset" "$stage/assistant-sandbox" || fail "could not download $asset"
  matches_checksum "$expected" assistant-sandbox "$stage" || fail 'SHA-256 verification failed for the downloaded executable'
  chmod 0755 "$stage/assistant-sandbox"
  mv -fT -- "$stage/assistant-sandbox" "$destination"
fi
printf 'assistant-sandbox standalone v1\n' > "$stage/install-marker"
mv -fT -- "$stage/install-marker" "$install_dir/.assistant-sandbox-install"
printf '%s\n' "$repository" > "$stage/release-repository"
mv -fT -- "$stage/release-repository" "$origin_file"

add_profile_line() {
  if ! grep -Fqx -- "$2" "$1" 2>/dev/null; then
    printf '\n%s\n' "$2" >> "$1"
  fi
}

if [ "${ASSISTANT_SANDBOX_NO_MODIFY_PATH:-0}" != 1 ]; then
  case ":$PATH:" in
    *:"$install_dir":*) ;;
    *)
      if [ -z "${ASSISTANT_SANDBOX_INSTALL_DIR:-}" ] || [ "$install_dir" = "$HOME/.local/bin" ]; then
        # shellcheck disable=SC2016 # Expand in the user's shell when the profile is read.
        line='case ":$PATH:" in *:"$HOME/.local/bin":*) ;; *) export PATH="$HOME/.local/bin:$PATH" ;; esac # assistant-sandbox'
        user_shell=${SHELL:-sh}
        case "${user_shell##*/}" in
          bash)
            add_profile_line "$HOME/.bashrc" "$line"
            login_profile=$HOME/.profile
            if [ -f "$HOME/.bash_profile" ]; then login_profile=$HOME/.bash_profile
            elif [ -f "$HOME/.bash_login" ]; then login_profile=$HOME/.bash_login; fi
            add_profile_line "$login_profile" "$line"
            ;;
          zsh) add_profile_line "${ZDOTDIR:-$HOME}/.zshrc" "$line" ;;
          fish)
            fish_dir=${XDG_CONFIG_HOME:-"$HOME/.config"}/fish/conf.d
            mkdir -p -- "$fish_dir"
            # shellcheck disable=SC2016 # Expand when fish loads this profile.
            add_profile_line "$fish_dir/assistant-sandbox.fish" 'contains -- "$HOME/.local/bin" $PATH; or set -gx PATH "$HOME/.local/bin" $PATH'
            ;;
          *) add_profile_line "$HOME/.profile" "$line" ;;
        esac
        printf 'Open a new shell to use assistant-sandbox from PATH.\n'
      else
        printf 'Add this directory to PATH: %s\n' "$install_dir"
      fi
      ;;
  esac
fi

"$destination" --version
printf 'Installed at %s\n' "$destination"
