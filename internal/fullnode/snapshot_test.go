package fullnode

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/stretchr/testify/require"
)

func TestDownloadSnapshotCommand(t *testing.T) {
	t.Parallel()

	const (
		testURL         = "https://example.com/archive.tar"
		wantIfStatement = `if test -n "$(find $DATA_DIR -maxdepth 1 -name '*.db' -print -quit)"; then
	echo "Databases in $DATA_DIR already exists; skipping initialization."
	exit 0
fi`
	)
	t.Run("snapshot url", func(t *testing.T) {
		var cfg cosmosv1.ChainSpec
		cfg.SnapshotURL = ptr(testURL)

		cmd, args := DownloadSnapshotCommand(cfg)
		require.Equal(t, "sh", cmd)

		require.Len(t, args, 4)

		require.Equal(t, "-c", args[0])

		script := args[1]
		require.Contains(t, script, wantIfStatement)
		require.Contains(t, script, `SNAPSHOT_URL`)

		require.Equal(t, "-s", args[2])
		require.Equal(t, testURL, args[3])
	})

	t.Run("snapshot url with digest", func(t *testing.T) {
		const snapshotSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		var cfg cosmosv1.ChainSpec
		cfg.SnapshotURL = ptr(testURL)
		cfg.SnapshotSHA256 = ptr(snapshotSHA)

		cmd, args := DownloadSnapshotCommand(cfg)
		require.Equal(t, "sh", cmd)
		require.Len(t, args, 5)
		require.Contains(t, args[1], `sha256sum "$SNAPSHOT_ARCHIVE"`)
		require.Equal(t, testURL, args[3])
		require.Equal(t, snapshotSHA, args[4])
	})

	t.Run("snapshot script", func(t *testing.T) {
		var cfg cosmosv1.ChainSpec
		cfg.SnapshotURL = ptr(testURL) // Asserts SnapshotScript takes precedence.
		cfg.SnapshotScript = ptr("echo hello")

		_, args := DownloadSnapshotCommand(cfg)
		require.Len(t, args, 2)

		require.Equal(t, "-c", args[0])

		got := args[1]
		require.Contains(t, got, wantIfStatement)
		require.NotContains(t, got, "SNAPSHOT_URL")
		require.Contains(t, got, "echo hello")
	})

	t.Run("zero state", func(t *testing.T) {
		var cfg cosmosv1.ChainSpec
		require.Panics(t, func() {
			DownloadSnapshotCommand(cfg)
		})
	})
}

func TestVerifiedSnapshotRestore(t *testing.T) {
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	payload := []byte("verified database")
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "data/application.db/fixture", Mode: 0o600, Size: int64(len(payload))}))
	_, err := tw.Write(payload)
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	digest := sha256.Sum256(archive.Bytes())

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive.Bytes())
	}))
	defer server.Close()

	run := func(t *testing.T, wantDigest string) ([]byte, error) {
		t.Helper()
		home := t.TempDir()
		dataDir := filepath.Join(home, "data")
		require.NoError(t, os.MkdirAll(dataDir, 0o700))
		url := server.URL + "/snapshot.tar.gz"
		cfg := cosmosv1.ChainSpec{SnapshotURL: &url, SnapshotSHA256: &wantDigest}
		cmdName, args := DownloadSnapshotCommand(cfg)
		cmd := exec.CommandContext(t.Context(), cmdName, args...)
		cmd.Env = append(os.Environ(), "HOME="+home, "CHAIN_HOME="+home, "DATA_DIR="+dataDir)
		runErr := cmd.Run()
		content, readErr := os.ReadFile(filepath.Join(dataDir, "application.db", "fixture"))
		if runErr != nil {
			return nil, runErr
		}
		return content, readErr
	}

	t.Run("extracts only after digest verification", func(t *testing.T) {
		got, runErr := run(t, hex.EncodeToString(digest[:]))
		require.NoError(t, runErr)
		require.Equal(t, payload, got)
	})

	t.Run("rejects a digest mismatch", func(t *testing.T) {
		_, runErr := run(t, strings.Repeat("0", 64))
		require.Error(t, runErr)
	})
}
