package cmd

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestHeightReader(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), "initial")
	require.NoError(t, recordHeight(dir, "goleveldb", path, false))
	height, _, err := readHeight(path)
	require.NoError(t, err)
	require.Equal(t, uint64(1), height)

	db, err := dbm.NewDB("application", dbm.GoLevelDBBackend, dir)
	require.NoError(t, err)
	defer db.Close()
	// An active node holds the database. Don't announce a new observation.
	interval := filepath.Join(filepath.Dir(path), "interval")
	require.NoError(t, recordHeight(dir, "goleveldb", interval, true))
	require.NoFileExists(t, interval)
	require.Error(t, recordHeight(dir, "goleveldb", path, false))
}

func TestHeightInput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "height")
	for _, value := range []string{"", "0", "01", "-1", "42\n", "9223372036854775808", "111111111111111111111111"} {
		require.NoError(t, os.WriteFile(path, []byte(value), 0600))
		_, _, err := readHeight(path)
		require.Error(t, err)
	}
	other := filepath.Join(t.TempDir(), "outside")
	require.NoError(t, os.WriteFile(other, []byte("42"), 0600))
	link := filepath.Join(dir, "link")
	require.NoError(t, os.Symlink(other, link))
	_, _, err := readHeight(link)
	require.Error(t, err)
}

func TestHeightUpdate(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, cosmosv1.TenantAddToScheme(scheme))
	cr := &cosmosv1.CosmosFullNode{
		ObjectMeta: metav1.ObjectMeta{Name: "chain", Namespace: "ns", UID: "owner"},
		Spec: cosmosv1.FullNodeSpec{ChainSpec: cosmosv1.ChainSpec{Versions: []cosmosv1.ChainVersion{
			{Image: "v1"}, {UpgradeHeight: 100, Image: "v2"},
		}}},
		Status: cosmosv1.FullNodeStatus{Height: map[string]uint64{"chain-1": 87}},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "chain-0", Namespace: "ns"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "node", Image: "v1"}}},
	}
	owner := &metav1.OwnerReference{Name: cr.Name, UID: cr.UID}
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(cr).WithObjects(cr).Build()
	require.NoError(t, applyHeight(t.Context(), c, pod, owner, 99, io.Discard))
	// The manager needs the new height even when init must block startup.
	require.ErrorContains(t, applyHeight(t.Context(), c, pod, owner, 100, io.Discard), "image mismatch")
	owner.UID = "old"
	require.ErrorContains(t, applyHeight(t.Context(), c, pod, owner, 101, io.Discard), "owner changed")
	var got cosmosv1.CosmosFullNode
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(cr), &got))
	require.Equal(t, map[string]uint64{"chain-0": 100, "chain-1": 87}, got.Status.Height)
}
