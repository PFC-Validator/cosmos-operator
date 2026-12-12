# shellcheck shell=sh
set -eu

# $CHAIN_HOME already set via pod env vars.

SNAPSHOT_URL="$1"
SNAPSHOT_SHA256="${2:-}"
SNAPSHOT_MIRROR_FALLBACK="${3:-false}"
shift 3 || true
SNAPSHOT_ARCHIVE=""

download() {
  # Bound every source attempt so a blackholed cache cannot hold the restore
  # forever. GNU wget applies read-timeout to each stalled read and tries each
  # URL at most three times before the next mirror is considered.
  wget -c --max-redirect=0 --connect-timeout=15 --read-timeout=60 --tries=3 "$@"
}

echo "Downloading snapshot archive $SNAPSHOT_URL to $CHAIN_HOME..."

if test -n "$SNAPSHOT_SHA256"; then
  SNAPSHOT_ARCHIVE="$CHAIN_HOME/.snapshot-archive"
  SNAPSHOT_PARTIAL="$SNAPSHOT_ARCHIVE.partial"
  rm -f "$SNAPSHOT_ARCHIVE" "$SNAPSHOT_PARTIAL"
  verified=""

  try_candidate() {
    candidate="$1"
    echo "Downloading snapshot archive from $candidate for SHA-256 verification..."
    if download -O "$SNAPSHOT_PARTIAL" "$candidate"; then
      ACTUAL_SHA256="$(sha256sum "$SNAPSHOT_PARTIAL" | awk '{print $1}')"
      if test "$ACTUAL_SHA256" = "$SNAPSHOT_SHA256"; then
        mv "$SNAPSHOT_PARTIAL" "$SNAPSHOT_ARCHIVE"
        verified="$candidate"
        return 0
      fi
      echo "Snapshot SHA-256 mismatch from $candidate: expected $SNAPSHOT_SHA256, got $ACTUAL_SHA256" >&2
    else
      echo "Snapshot download failed from $candidate" >&2
    fi
    rm -f "$SNAPSHOT_PARTIAL"
    return 1
  }

  mirror_count="$#"
  for candidate in "$@"; do
    if try_candidate "$candidate"; then
      break
    fi
  done
  if test -z "$verified" && { test "$mirror_count" -eq 0 || test "$SNAPSHOT_MIRROR_FALLBACK" = "true"; }; then
    try_candidate "$SNAPSHOT_URL" || true
  fi
  if test -z "$verified"; then
    echo "No snapshot source produced the expected SHA-256." >&2
    exit 1
  fi
  echo "Snapshot SHA-256 verified from $verified."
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
