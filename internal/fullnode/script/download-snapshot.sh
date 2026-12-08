# shellcheck shell=sh
set -eu

# $CHAIN_HOME already set via pod env vars.

SNAPSHOT_URL="$1"
SNAPSHOT_SHA256="${2:-}"
SNAPSHOT_ARCHIVE=""

download() {
  wget -c --max-redirect=0 "$@"
}

echo "Downloading snapshot archive $SNAPSHOT_URL to $CHAIN_HOME..."

if test -n "$SNAPSHOT_SHA256"; then
  SNAPSHOT_ARCHIVE="$CHAIN_HOME/.snapshot-archive"
  rm -f "$SNAPSHOT_ARCHIVE"
  echo "Downloading snapshot archive for SHA-256 verification..."
  download -O "$SNAPSHOT_ARCHIVE" "$SNAPSHOT_URL"
  ACTUAL_SHA256="$(sha256sum "$SNAPSHOT_ARCHIVE" | awk '{print $1}')"
  if test "$ACTUAL_SHA256" != "$SNAPSHOT_SHA256"; then
    echo "Snapshot SHA-256 mismatch: expected $SNAPSHOT_SHA256, got $ACTUAL_SHA256" >&2
    rm -f "$SNAPSHOT_ARCHIVE"
    exit 1
  fi
  echo "Snapshot SHA-256 verified."
fi

snapshot_bytes() {
  if test -n "$SNAPSHOT_ARCHIVE"; then
    cat "$SNAPSHOT_ARCHIVE"
  else
    download -O - "$SNAPSHOT_URL"
  fi
}

download_tar() {
  echo "Downloading and extracting tar..."
  snapshot_bytes | tar -x -C "$CHAIN_HOME"
}

download_targz() {
  echo "Downloading and extracting compressed tar..."
  snapshot_bytes | tar -xz -C "$CHAIN_HOME"
}

download_lz4() {
  echo "Downloading and extracting lz4..."
  snapshot_bytes | lz4 -c -d | tar -x -C "$CHAIN_HOME"
}

download_zst() {                                                                                                
    echo "Downloading and extracting zst..."                                                                      
    snapshot_bytes | zstd -d --stdout | tar -x -C "$CHAIN_HOME"
}

case "$SNAPSHOT_URL" in
*.tar.lz4) download_lz4 ;;
*.tar.zst) download_zst ;;
*.tar.gzip) download_targz ;;
*.tar.gz) download_targz ;;
*.tar) download_tar ;;
*)
  echo "Unable to handle file extension for $SNAPSHOT_URL"
  exit 1
  ;;
esac

if test -n "$SNAPSHOT_ARCHIVE"; then
  rm -f "$SNAPSHOT_ARCHIVE"
fi

echo "Download and extract snapshot complete."
