#!/bin/sh
# Installer and updater for custom NextTrace on ImmortalWrt (aarch64 / POSIX sh).
# Works as both the initial installer and /usr/bin/nt-update.

set -eu

DEFAULT_REPO="ChingningLam/ntrace-custom"
CONF_FILE="${NEXTTRACE_CONFIG:-/etc/nexttrace.conf}"
BIN_PATH="/usr/bin/nexttrace"
SHORT_BIN_PATH="/usr/bin/nt"
UPDATER_PATH="/usr/bin/nt-update"
VERSION_FILE="/etc/nexttrace.version"
SYSUPGRADE_FILE="/etc/sysupgrade.conf"
ASSET_NAME="nexttrace_linux_arm64"

FORCE_UPDATE=0
for arg in "$@"; do
    case "$arg" in
        -f|--force) FORCE_UPDATE=1 ;;
        -h|--help)
            echo "Usage: $(basename "$0") [-f|--force]"
            echo "Environment overrides: GITHUB_REPO, GITHUB_TOKEN, API_URL, API_KEY, NEXTTRACE_CONFIG"
            exit 0
            ;;
    esac
done

log() {
    printf '[nexttrace] %s\n' "$1"
}

die() {
    printf '[nexttrace] ERROR: %s\n' "$1" >&2
    exit 1
}

need_cmd() {
    command -v "$1" >/dev/null 2>&1 || die "Required command '$1' not found. Install it first (e.g. opkg update && opkg install $1)."
}

read_conf_val() {
    key="$1"
    [ -f "$CONF_FILE" ] || return 0
    awk -v k="$key" '
        BEGIN { sq = sprintf("%c", 39) }
        /^[[:space:]]*#/ || /^[[:space:]]*$/ { next }
        {
            line = $0
            sub(/^[[:space:]]*export[[:space:]]+/, "", line)
            idx = index(line, "=")
            if (idx == 0) next
            ck = substr(line, 1, idx - 1)
            gsub(/^[[:space:]]+|[[:space:]]+$/, "", ck)
            if (ck == k) {
                cv = substr(line, idx + 1)
                gsub(/^[[:space:]]+|[[:space:]]+$/, "", cv)
                if ((substr(cv, 1, 1) == "\"" && substr(cv, length(cv), 1) == "\"") ||
                    (substr(cv, 1, 1) == sq && substr(cv, length(cv), 1) == sq)) {
                    cv = substr(cv, 2, length(cv) - 2)
                }
                val = cv
            }
        }
        END { if (val != "") print val }
    ' "$CONF_FILE"
}

ensure_sysupgrade_entry() {
    entry="$1"
    [ -f "$SYSUPGRADE_FILE" ] || return 0
    if ! grep -Fxq "$entry" "$SYSUPGRADE_FILE" 2>/dev/null; then
        printf '%s\n' "$entry" >> "$SYSUPGRADE_FILE"
    fi
}

github_api_get() {
    url="$1"
    curl -fsSL \
        -H "Authorization: Bearer $TOKEN" \
        -H "Accept: application/vnd.github+json" \
        -H "X-GitHub-Api-Version: 2022-11-28" \
        "$url"
}

github_asset_download() {
    asset_id="$1"
    out_file="$2"
    asset_url="https://api.github.com/repos/${REPO}/releases/assets/${asset_id}"
    curl -fsSL \
        -H "Authorization: Bearer $TOKEN" \
        -H "Accept: application/octet-stream" \
        -H "X-GitHub-Api-Version: 2022-11-28" \
        -o "$out_file" \
        "$asset_url"
}

extract_asset_id() {
    json_file="$1"
    target_name="$2"
    tr '{},' '\n\n\n' < "$json_file" | awk -v name="$target_name" '
        /"url"[[:space:]]*:[[:space:]]*"https:\/\/api\.github\.com\/repos\/[^"]*\/releases\/assets\/[0-9]+"/ {
            s = $0
            sub(/.*\/releases\/assets\//, "", s)
            sub(/[^0-9].*/, "", s)
            asset_id = s
        }
        /"name"[[:space:]]*:[[:space:]]*"/ {
            s = $0
            sub(/.*"name"[[:space:]]*:[[:space:]]*"/, "", s)
            sub(/".*/, "", s)
            if (s == name && asset_id != "") {
                print asset_id
                exit 0
            }
        }
    '
}

extract_tag_name() {
    json_file="$1"
    tr '{},' '\n\n\n' < "$json_file" | awk '
        /"tag_name"[[:space:]]*:[[:space:]]*"/ {
            s = $0
            sub(/.*"tag_name"[[:space:]]*:[[:space:]]*"/, "", s)
            sub(/".*/, "", s)
            print s
            exit 0
        }
    '
}

resolve_public_latest_tag() {
    eff_url="$(curl -fsSL -o /dev/null -w '%{url_effective}' "https://github.com/${REPO}/releases/latest")"
    case "$eff_url" in
        */releases/tag/*)
            printf '%s\n' "${eff_url##*/releases/tag/}"
            ;;
        *)
            return 1
            ;;
    esac
}

need_cmd curl
need_cmd awk

ARCH="$(uname -m)"
if [ "$ARCH" != "aarch64" ] && [ "$ARCH" != "arm64" ]; then
    log "Warning: detected architecture '$ARCH', expected 'aarch64'."
fi

REPO="${GITHUB_REPO:-$(read_conf_val GITHUB_REPO)}"
if [ -z "$REPO" ]; then
    REPO="$DEFAULT_REPO"
fi
TOKEN="${GITHUB_TOKEN:-$(read_conf_val GITHUB_TOKEN)}"

TMP_DIR="$(mktemp -d /tmp/ntrace-install.XXXXXX)"
trap 'rm -rf "$TMP_DIR"' EXIT INT TERM

log "Checking latest release from ${REPO}..."
RELEASE_JSON="${TMP_DIR}/release.json"

if [ -n "$TOKEN" ]; then
    github_api_get "https://api.github.com/repos/${REPO}/releases/latest" > "$RELEASE_JSON"
    LATEST_TAG="$(extract_tag_name "$RELEASE_JSON")"
else
    LATEST_TAG="$(resolve_public_latest_tag || true)"
fi

[ -n "$LATEST_TAG" ] || die "Could not resolve latest release tag from ${REPO}."

CURRENT_TAG=""
if [ -f "$VERSION_FILE" ]; then
    CURRENT_TAG="$(cat "$VERSION_FILE" 2>/dev/null || true)"
fi

SKIP_DOWNLOAD=0
if [ "$FORCE_UPDATE" -eq 0 ] && [ -x "$BIN_PATH" ] && [ "$CURRENT_TAG" = "$LATEST_TAG" ]; then
    log "Already up to date (${LATEST_TAG}). Use --force to reinstall."
    SKIP_DOWNLOAD=1
fi

if [ "$SKIP_DOWNLOAD" -eq 0 ]; then
    log "Downloading ${ASSET_NAME} (${LATEST_TAG})..."
    if [ -n "$TOKEN" ]; then
        BIN_ASSET_ID="$(extract_asset_id "$RELEASE_JSON" "$ASSET_NAME")"
        [ -n "$BIN_ASSET_ID" ] || die "Release ${LATEST_TAG} does not contain asset '${ASSET_NAME}'."
        github_asset_download "$BIN_ASSET_ID" "${TMP_DIR}/${ASSET_NAME}"

        SUM_ASSET_ID="$(extract_asset_id "$RELEASE_JSON" "SHA256SUMS")"
        if [ -n "$SUM_ASSET_ID" ] && command -v sha256sum >/dev/null 2>&1; then
            log "Verifying SHA256 checksum..."
            github_asset_download "$SUM_ASSET_ID" "${TMP_DIR}/SHA256SUMS"
            (cd "$TMP_DIR" && sha256sum -c SHA256SUMS >/dev/null) || die "SHA256 checksum verification failed!"
        fi
    else
        DL_BASE="https://github.com/${REPO}/releases/download/${LATEST_TAG}"
        curl -fsSL -o "${TMP_DIR}/${ASSET_NAME}" "${DL_BASE}/${ASSET_NAME}"
        if command -v sha256sum >/dev/null 2>&1; then
            if curl -fsSL -o "${TMP_DIR}/SHA256SUMS" "${DL_BASE}/SHA256SUMS" 2>/dev/null; then
                log "Verifying SHA256 checksum..."
                (cd "$TMP_DIR" && sha256sum -c SHA256SUMS >/dev/null) || die "SHA256 checksum verification failed!"
            fi
        fi
    fi

    chmod 0755 "${TMP_DIR}/${ASSET_NAME}"
    mv -f "${TMP_DIR}/${ASSET_NAME}" "$BIN_PATH"
    ln -sf "$BIN_PATH" "$SHORT_BIN_PATH"
    printf '%s\n' "$LATEST_TAG" > "$VERSION_FILE"
    log "Installed ${BIN_PATH} and symlink ${SHORT_BIN_PATH} (${LATEST_TAG})."
fi

# Initialize /etc/nexttrace.conf on first run (or update API_URL/API_KEY if explicitly passed via env).
INIT_API_URL="${API_URL:-}"
INIT_API_KEY="${API_KEY:-}"
if [ ! -f "$CONF_FILE" ]; then
    umask 077
    {
        echo "# Custom IP Geo API config (chmod 600)"
        printf 'API_URL=%s\n' "$INIT_API_URL"
        printf 'API_KEY=%s\n' "$INIT_API_KEY"
        echo ""
        echo "# GitHub repo settings (used by nt-update)"
        printf 'GITHUB_REPO=%s\n' "$REPO"
        if [ -n "$TOKEN" ]; then
            printf 'GITHUB_TOKEN=%s\n' "$TOKEN"
        fi
    } > "$CONF_FILE"
    chmod 0600 "$CONF_FILE"
    if [ -n "$INIT_API_URL" ]; then
        log "Created ${CONF_FILE} (mode 600) with configured API settings."
    else
        log "Created ${CONF_FILE} (mode 600). Edit API_URL and API_KEY before first use."
    fi
elif [ -n "$INIT_API_URL" ] || [ -n "$INIT_API_KEY" ]; then
    EXISTING_URL="$(read_conf_val API_URL)"
    EXISTING_KEY="$(read_conf_val API_KEY)"
    EXISTING_TOKEN="$(read_conf_val GITHUB_TOKEN)"
    FINAL_URL="${INIT_API_URL:-$EXISTING_URL}"
    FINAL_KEY="${INIT_API_KEY:-$EXISTING_KEY}"
    FINAL_TOKEN="${TOKEN:-$EXISTING_TOKEN}"
    umask 077
    {
        echo "# Custom IP Geo API config (chmod 600)"
        printf 'API_URL=%s\n' "$FINAL_URL"
        printf 'API_KEY=%s\n' "$FINAL_KEY"
        echo ""
        echo "# GitHub repo settings (used by nt-update)"
        printf 'GITHUB_REPO=%s\n' "$REPO"
        if [ -n "$FINAL_TOKEN" ]; then
            printf 'GITHUB_TOKEN=%s\n' "$FINAL_TOKEN"
        fi
    } > "${TMP_DIR}/nexttrace.conf"
    chmod 0600 "${TMP_DIR}/nexttrace.conf"
    mv -f "${TMP_DIR}/nexttrace.conf" "$CONF_FILE"
    log "Updated API settings in ${CONF_FILE} (mode 600)."
fi

# Install or refresh /usr/bin/nt-update.
if [ "$0" != "$UPDATER_PATH" ] || [ ! -x "$UPDATER_PATH" ]; then
    UPDATER_TMP="${TMP_DIR}/nt-update"
    if [ -n "$TOKEN" ]; then
        if curl -fsSL \
            -H "Authorization: Bearer $TOKEN" \
            -H "Accept: application/vnd.github.raw" \
            "https://api.github.com/repos/${REPO}/contents/scripts/install.sh" \
            -o "$UPDATER_TMP" 2>/dev/null; then
            chmod 0755 "$UPDATER_TMP"
            mv -f "$UPDATER_TMP" "$UPDATER_PATH"
            log "Installed updater at ${UPDATER_PATH}."
        fi
    else
        if curl -fsSL \
            "https://raw.githubusercontent.com/${REPO}/main/scripts/install.sh" \
            -o "$UPDATER_TMP" 2>/dev/null; then
            chmod 0755 "$UPDATER_TMP"
            mv -f "$UPDATER_TMP" "$UPDATER_PATH"
            log "Installed updater at ${UPDATER_PATH}."
        fi
    fi
fi

# Preserve across ImmortalWrt sysupgrade.
ensure_sysupgrade_entry "$BIN_PATH"
ensure_sysupgrade_entry "$SHORT_BIN_PATH"
ensure_sysupgrade_entry "$UPDATER_PATH"
ensure_sysupgrade_entry "$CONF_FILE"
ensure_sysupgrade_entry "$VERSION_FILE"

log "Done! Run 'nt 1.1.1.1' to test, or 'nt-update' anytime to update."
