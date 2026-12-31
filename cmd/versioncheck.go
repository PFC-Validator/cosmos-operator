/*
Copyright © 2023 Strangelove Crypto, Inc.
*/
package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"cosmossdk.io/log"
	"cosmossdk.io/store/rootmulti"
	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	namespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"
	tickTime      = 30 * time.Second
)

// The two commands run in separate containers. Only the reader opens the
// chain database. Only the updater has an API projection.
func VersionCheckCmd(scheme *runtime.Scheme) *cobra.Command {
	var daemon bool
	var backend string
	cmd := &cobra.Command{
		Use: "versioncheck", Short: "Report the next block height",
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			return errors.New("versioncheck requires read or update")
		},
	}
	cmd.PersistentFlags().BoolVarP(&daemon, "daemon", "d", false, "Check periodically")
	reader := &cobra.Command{Use: "read", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		return runHeightReader(cmd.Context(), os.Getenv("DATA_DIR"), backend, daemon)
	}}
	reader.Flags().StringVarP(&backend, "backend", "b", "goleveldb", "Database backend")
	updater := &cobra.Command{Use: "update", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		return runHeightUpdater(cmd.Context(), scheme, daemon, cmd.OutOrStdout())
	}}
	cmd.AddCommand(reader, updater)
	return cmd
}

func heightPath(daemon bool) string {
	if daemon {
		return "/run/height/interval"
	}
	return "/run/height/initial"
}

func runHeightReader(ctx context.Context, dir, backend string, daemon bool) error {
	if dir == "" {
		return errors.New("missing data directory")
	}
	if !daemon {
		return recordHeight(dir, backend, heightPath(false), false)
	}
	ticker := time.NewTicker(tickTime)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := recordHeight(dir, backend, heightPath(true), true); err != nil {
				return err
			}
		}
	}
}

func recordHeight(dir, backend, path string, daemon bool) error {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return errors.New("chain data directory unavailable")
	}
	db, err := dbm.NewDB("application", getBackend(backend), dir)
	if err != nil {
		if daemon {
			// The running node normally holds the database lock.
			return nil
		}
		return fmt.Errorf("open application database: %w", err)
	}
	latest := rootmulti.NewStore(db, log.NewNopLogger(), nil).LatestVersion()
	if err := db.Close(); err != nil {
		return err
	}
	if latest < 0 || latest == math.MaxInt64 {
		return errors.New("invalid latest block height")
	}
	// The private emptyDir is shared only with the updater. Publish a
	// complete decimal value in one rename, including on init retries.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".height-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.WriteString(strconv.FormatInt(latest+1, 10))
	closeErr := tmp.Close()
	if err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	return os.Rename(tmp.Name(), path)
}

// Limit every read to the handoff volume and a single positive int64.
// Never include handoff contents in diagnostics.
func readHeight(path string) (uint64, os.FileInfo, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return 0, nil, err
	}
	defer root.Close()
	f, err := root.OpenFile(filepath.Base(path), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return 0, nil, errors.New("invalid height file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, 20))
	if err != nil {
		return 0, nil, err
	}
	height, err := strconv.ParseUint(string(raw), 10, 63)
	if err != nil || height == 0 || strconv.FormatUint(height, 10) != string(raw) {
		return 0, nil, errors.New("invalid next block height")
	}
	return height, info, nil
}

func runHeightUpdater(ctx context.Context, scheme *runtime.Scheme, daemon bool, out io.Writer) error {
	ns, err := os.ReadFile(namespaceFile)
	if err != nil {
		return err
	}
	config, err := rest.InClusterConfig()
	if err != nil {
		return err
	}
	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return err
	}
	pod, err := clientset.CoreV1().Pods(string(ns)).Get(ctx, os.Getenv("HOSTNAME"), metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get current pod: %w", err)
	}
	owner := metav1.GetControllerOf(pod)
	if owner == nil || owner.APIVersion != cosmosv1.GroupVersion.String() || owner.UID == "" {
		return errors.New("missing fullnode controller")
	}
	switch owner.Kind {
	case cosmosv1.CanaryCosmosFullNodeKind:
		scheme = runtime.NewScheme()
		err = cosmosv1.CanaryAddToScheme(scheme)
	case cosmosv1.TenantCosmosFullNodeKind:
		scheme = runtime.NewScheme()
		err = cosmosv1.TenantAddToScheme(scheme)
	case cosmosv1.CosmosFullNodeController:
	default:
		return errors.New("unexpected fullnode controller")
	}
	if err != nil {
		return err
	}
	kClient, err := client.New(config, client.Options{Scheme: scheme})
	if err != nil {
		return err
	}
	var last os.FileInfo
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		height, info, err := readHeight(heightPath(daemon))
		if err != nil {
			if !daemon || !errors.Is(err, os.ErrNotExist) {
				return err
			}
		} else if last == nil || !os.SameFile(last, info) || last.ModTime() != info.ModTime() {
			if err := applyHeight(ctx, kClient, pod, owner, height, out); err != nil {
				return err
			}
			last = info
		}
		if !daemon {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func applyHeight(ctx context.Context, kClient client.Client, thisPod *corev1.Pod, owner *metav1.OwnerReference, height uint64, writer io.Writer) error {
	crd := new(cosmosv1.CosmosFullNode)
	key := types.NamespacedName{Namespace: thisPod.Namespace, Name: owner.Name}
	if err := kClient.Get(ctx, key, crd); err != nil {
		return fmt.Errorf("get fullnode: %w", err)
	}
	if crd.UID != owner.UID {
		return errors.New("fullnode owner changed")
	}
	if len(crd.Spec.ChainSpec.Versions) == 0 {
		return nil
	}
	if err := patchStatusHeightIfNecessary(ctx, kClient, crd, thisPod.Name, height); err != nil {
		return err
	}

	var image string
	for _, v := range crd.Spec.ChainSpec.Versions {
		if height < v.UpgradeHeight {
			break
		}
		image = v.Image
	}

	var thisPodImage string
	for _, c := range thisPod.Spec.Containers {
		if c.Name == "node" {
			thisPodImage = c.Image
		}
	}
	if thisPodImage != image {
		return fmt.Errorf("image mismatch for height %d: %s != %s", height, thisPodImage, image)
	}

	fmt.Fprintf(writer, "Verified correct image for height %d: %s\n", height, image)

	return nil
}

func patchStatusHeightIfNecessary(
	ctx context.Context,
	kClient client.Client,
	crd *cosmosv1.CosmosFullNode,
	instanceName string,
	height uint64,
) error {
	if crd.Status.Height != nil {
		if h, ok := crd.Status.Height[instanceName]; ok && h == height {
			// Status is up to date already.
			return nil
		}
	}

	patch := crd.DeepCopy()
	if patch.Status.Height == nil {
		patch.Status.Height = make(map[string]uint64)
	}
	patch.Status.Height[instanceName] = height

	if err := kClient.Status().Patch(
		ctx, patch, client.MergeFromWithOptions(crd.DeepCopy(), client.MergeFromWithOptimisticLock{}),
	); err != nil {
		return fmt.Errorf("failed to patch status: %w", err)
	}

	return nil
}

func getBackend(backend string) dbm.BackendType {
	switch backend {
	case "goleveldb":
		return dbm.GoLevelDBBackend
	case "memdb":
		return dbm.MemDBBackend
	case "rocksdb":
		return dbm.RocksDBBackend
	case "pebbledb":
		return dbm.PebbleDBBackend
	default:
		panic(fmt.Errorf("unknown backend %s", backend))
	}
}
