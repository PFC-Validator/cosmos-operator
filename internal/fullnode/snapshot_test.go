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
	"sync/atomic"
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

		cmd, args, err := DownloadSnapshotCommand(cfg)
		require.NoError(t, err)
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

		cmd, args, err := DownloadSnapshotCommand(cfg)
		require.NoError(t, err)
		require.Equal(t, "sh", cmd)
		require.Len(t, args, 6)
		require.Contains(t, args[1], `sha256sum "$SNAPSHOT_PARTIAL"`)
		require.Contains(t, args[1], `--connect-timeout=15 --read-timeout=60 --tries=3`)
		require.Equal(t, testURL, args[3])
		require.Equal(t, snapshotSHA, args[4])
		require.Equal(t, "false", args[5])
	})

	t.Run("snapshot url with verified mirrors", func(t *testing.T) {
		const snapshotSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		mirrors := []string{"http://cache-a/sha256/fixture.tar.gz", "http://cache-b/sha256/fixture.tar.gz"}
		cfg := cosmosv1.ChainSpec{
			SnapshotURL:        ptr(testURL),
			SnapshotSHA256:     ptr(snapshotSHA),
			SnapshotMirrorURLs: mirrors,
		}

		_, args, err := DownloadSnapshotCommand(cfg)
		require.NoError(t, err)
		require.Equal(t, []string{"-s", testURL, snapshotSHA, "false", mirrors[0], mirrors[1]}, args[2:])

		cfg.SnapshotMirrorFallbackToOrigin = true
		_, args, err = DownloadSnapshotCommand(cfg)
		require.NoError(t, err)
		require.Equal(t, "true", args[5])
	})

	t.Run("snapshot script", func(t *testing.T) {
		var cfg cosmosv1.ChainSpec
		cfg.SnapshotURL = ptr(testURL) // Asserts SnapshotScript takes precedence.
		cfg.SnapshotScript = ptr("echo hello")

		_, args, err := DownloadSnapshotCommand(cfg)
		require.NoError(t, err)
		require.Len(t, args, 2)

		require.Equal(t, "-c", args[0])

		got := args[1]
		require.Contains(t, got, wantIfStatement)
		require.NotContains(t, got, "SNAPSHOT_URL")
		require.Contains(t, got, "echo hello")
	})

	t.Run("zero state", func(t *testing.T) {
		var cfg cosmosv1.ChainSpec
		_, _, err := DownloadSnapshotCommand(cfg)
		require.EqualError(t, err, "attempted to restore from a snapshot but snapshots are not configured")
	})
}

func TestValidateSnapshotConfig(t *testing.T) {
	url := "https://example.com/snapshot.tar.gz"
	sha := strings.Repeat("a", 64)
	mirror := "http://cache/sha256/fixture/node-data.tar.gz"

	tests := []struct {
		name string
		cfg  cosmosv1.ChainSpec
		want string
	}{
		{name: "valid mirror", cfg: cosmosv1.ChainSpec{SnapshotURL: &url, SnapshotSHA256: &sha, SnapshotMirrorURLs: []string{mirror}}},
		{name: "mirror missing URL", cfg: cosmosv1.ChainSpec{SnapshotSHA256: &sha, SnapshotMirrorURLs: []string{mirror}}, want: "require snapshot URL and SHA-256"},
		{name: "mirror missing digest", cfg: cosmosv1.ChainSpec{SnapshotURL: &url, SnapshotMirrorURLs: []string{mirror}}, want: "require snapshot URL and SHA-256"},
		{name: "fallback missing mirror", cfg: cosmosv1.ChainSpec{SnapshotURL: &url, SnapshotSHA256: &sha, SnapshotMirrorFallbackToOrigin: true}, want: "requires at least one mirror URL"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateSnapshotConfig(tc.cfg)
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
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
		cmdName, args, err := DownloadSnapshotCommand(cfg)
		require.NoError(t, err)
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

func TestVerifiedSnapshotMirrorFailurePolicy(t *testing.T) {
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	payload := []byte("canonical database")
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "data/application.db/fixture", Mode: 0o600, Size: int64(len(payload))}))
	_, err := tw.Write(payload)
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	digest := sha256.Sum256(archive.Bytes())
	wantDigest := hex.EncodeToString(digest[:])

	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("corrupt mirror"))
	}))
	defer mirror.Close()
	var originRequests atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		originRequests.Add(1)
		_, _ = w.Write(archive.Bytes())
	}))
	defer origin.Close()

	run := func(t *testing.T, fallback bool) error {
		t.Helper()
		home := t.TempDir()
		dataDir := filepath.Join(home, "data")
		require.NoError(t, os.MkdirAll(dataDir, 0o700))
		originURL := origin.URL + "/snapshot.tar.gz"
		cfg := cosmosv1.ChainSpec{
			SnapshotURL:                    &originURL,
			SnapshotSHA256:                 &wantDigest,
			SnapshotMirrorURLs:             []string{mirror.URL + "/snapshot.tar.gz"},
			SnapshotMirrorFallbackToOrigin: fallback,
		}
		cmdName, args, err := DownloadSnapshotCommand(cfg)
		require.NoError(t, err)
		cmd := exec.CommandContext(t.Context(), cmdName, args...)
		cmd.Env = append(os.Environ(), "HOME="+home, "CHAIN_HOME="+home, "DATA_DIR="+dataDir)
		return cmd.Run()
	}

	require.Error(t, run(t, false))
	require.Zero(t, originRequests.Load(), "fail-closed restore must not contact canonical origin")
	require.NoError(t, run(t, true))
	require.Equal(t, int32(1), originRequests.Load())
}
