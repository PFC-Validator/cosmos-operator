package fullnode

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestNodeKeyCollector_Collect(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	const (
		namespace = "strangelove"
		nodeKey1  = `{"priv_key":{"type":"tendermint/PrivKeyEd25519","value":"HBX8VFQ4OdWfOwIOR7jj0af8mVHik5iGW9o1xnn4vRltk1HmwQS2LLGrMPVS2LIUO9BUqmZ1Pjt+qM8x0ibHxQ=="}}`
		nodeKey2  = `{"priv_key": {"type": "tendermint/PrivKeyEd25519", "value": "1JJ0C2TqVfbwgrrCKQiFr1wpWWwOeiJXl4CLcuk2Uot9gnf9hEHmfITWXCQRGvtdXU6uL1v6Ri00i4aEm00DLw=="}}`
	)

	type mockConfigClient = mockClient[*corev1.ConfigMap]

	t.Run("happy path - non-existent node keys in old config maps", func(t *testing.T) {
		var mClient mockConfigClient
		mClient.ObjectList = corev1.ConfigMapList{Items: []corev1.ConfigMap{}}

		var crd cosmosv1.CosmosFullNode
		crd.Name = "dydx"
		crd.Namespace = namespace
		crd.Spec.Replicas = 2

		collector := NewNodeKeyCollector(&mClient)

		nodeKeys, err := collector.Collect(ctx, &crd)

		require.NoError(t, err)

		require.Len(t, nodeKeys, 2)
	})

	t.Run("happy path - existing node keys in old config maps", func(t *testing.T) {
		var mClient mockConfigClient
		mClient.ObjectList = corev1.ConfigMapList{Items: []corev1.ConfigMap{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "dydx-0", Namespace: namespace},
				Data:       map[string]string{nodeKeyFile: nodeKey1},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "dydx-1", Namespace: namespace},
				Data:       map[string]string{nodeKeyFile: nodeKey2},
			},
		}}

		var crd cosmosv1.CosmosFullNode
		crd.Name = "dydx"
		crd.Namespace = namespace
		crd.Spec.Replicas = 2

		collector := NewNodeKeyCollector(&mClient)

		nodeKeys, err := collector.Collect(ctx, &crd)

		require.NoError(t, err)

		require.Len(t, nodeKeys, 2)

		require.Equal(t, nodeKey1, string(nodeKeys[client.ObjectKey{Name: "dydx-0", Namespace: namespace}].MarshaledNodeKey))
		require.Equal(t, nodeKey2, string(nodeKeys[client.ObjectKey{Name: "dydx-1", Namespace: namespace}].MarshaledNodeKey))
	})
}

func TestNodeKeyCollector_TenantExternalIdentity(t *testing.T) {
	t.Setenv("OPERATOR_KIND", cosmosv1.TenantCosmosFullNodeKind)

	const namespace = "pledgeway-network"
	crd := cosmosv1.CosmosFullNode{
		ObjectMeta: metav1.ObjectMeta{Name: "val-a", Namespace: namespace},
		Spec:       cosmosv1.FullNodeSpec{Replicas: 1},
	}

	nodePrivate := ed25519.NewKeyFromSeed(bytesOf(1, ed25519.SeedSize))
	validatorPrivate := ed25519.NewKeyFromSeed(bytesOf(2, ed25519.SeedSize))
	validatorPublic := validatorPrivate.Public().(ed25519.PublicKey)
	validatorHash := sha256.Sum256(validatorPublic)

	nodeJSON, err := json.Marshal(NodeKey{PrivKey: NodeKeyPrivKey{
		Type: "tendermint/PrivKeyEd25519", Value: nodePrivate,
	}})
	require.NoError(t, err)
	validatorJSON, err := json.Marshal(map[string]any{
		"address":  hex.EncodeToString(validatorHash[:20]),
		"pub_key":  map[string]any{"type": "tendermint/PubKeyEd25519", "value": validatorPublic},
		"priv_key": map[string]any{"type": "tendermint/PrivKeyEd25519", "value": validatorPrivate},
	})
	require.NoError(t, err)

	t.Run("loads both keys from deterministic external secret", func(t *testing.T) {
		mClient := mockClient[*corev1.Secret]{Object: corev1.Secret{Data: map[string][]byte{
			nodeKeyFile: nodeJSON, privValidatorKeyFile: validatorJSON,
		}}}
		keys, collectErr := NewNodeKeyCollector(&mClient).Collect(context.Background(), &crd)
		require.NoError(t, collectErr)
		require.Equal(t, client.ObjectKey{Name: "val-a-0-identity", Namespace: namespace}, mClient.GetObjectKey)
		require.Equal(t, nodeJSON, keys[client.ObjectKey{Name: "val-a-0", Namespace: namespace}].MarshaledNodeKey)
	})

	t.Run("accepts a valid optional signing high-water state", func(t *testing.T) {
		state := fmt.Sprintf(`{"height":"24074915","round":0,"step":3,"signature":%q,"signbytes":"00"}`,
			base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize)))
		mClient := mockClient[*corev1.Secret]{Object: corev1.Secret{Data: map[string][]byte{
			nodeKeyFile: nodeJSON, privValidatorKeyFile: validatorJSON,
			privValidatorStateFile: []byte(state),
		}}}
		_, collectErr := NewNodeKeyCollector(&mClient).Collect(context.Background(), &crd)
		require.NoError(t, collectErr)
	})

	t.Run("rejects an invalid signing high-water state", func(t *testing.T) {
		mClient := mockClient[*corev1.Secret]{Object: corev1.Secret{Data: map[string][]byte{
			nodeKeyFile: nodeJSON, privValidatorKeyFile: validatorJSON,
			privValidatorStateFile: []byte(`{"height":"-1","round":0,"step":3}`),
		}}}
		_, collectErr := NewNodeKeyCollector(&mClient).Collect(context.Background(), &crd)
		require.Error(t, collectErr)
		require.Contains(t, collectErr.Error(), privValidatorStateFile)
	})

	t.Run("fails closed when validator key is missing", func(t *testing.T) {
		mClient := mockClient[*corev1.Secret]{Object: corev1.Secret{Data: map[string][]byte{nodeKeyFile: nodeJSON}}}
		_, collectErr := NewNodeKeyCollector(&mClient).Collect(context.Background(), &crd)
		require.Error(t, collectErr)
		require.Contains(t, collectErr.Error(), privValidatorKeyFile)
	})

	t.Run("rejects a validator public key mismatch", func(t *testing.T) {
		var bad map[string]any
		require.NoError(t, json.Unmarshal(validatorJSON, &bad))
		bad["pub_key"] = map[string]any{
			"type":  "tendermint/PubKeyEd25519",
			"value": ed25519.NewKeyFromSeed(bytesOf(3, ed25519.SeedSize)).Public().(ed25519.PublicKey),
		}
		badJSON, marshalErr := json.Marshal(bad)
		require.NoError(t, marshalErr)
		mClient := mockClient[*corev1.Secret]{Object: corev1.Secret{Data: map[string][]byte{
			nodeKeyFile: nodeJSON, privValidatorKeyFile: badJSON,
		}}}
		_, collectErr := NewNodeKeyCollector(&mClient).Collect(context.Background(), &crd)
		require.Error(t, collectErr)
		require.Contains(t, collectErr.Error(), "public and private keys do not match")
	})
}

func bytesOf(value byte, size int) []byte {
	result := make([]byte, size)
	for i := range result {
		result[i] = value
	}
	return result
}

type nodeKeyMockConfigClient = mockClient[*corev1.ConfigMap]

var defaultMockNodeKeyData = `{"priv_key":{"type":"tendermint/PrivKeyEd25519","value":"HBX8VFQ4OdWfOwIOR7jj0af8mVHik5iGW9o1xnn4vRltk1HmwQS2LLGrMPVS2LIUO9BUqmZ1Pjt+qM8x0ibHxQ=="}}`

func getMockNodeKeysForCRD(crd cosmosv1.CosmosFullNode, mockNodeKeyData string) (NodeKeys, error) {
	var nodeKey = mockNodeKeyData

	if nodeKey == "" {
		nodeKey = defaultMockNodeKeyData
	}

	configMapItems := []corev1.ConfigMap{}

	for i := crd.Spec.Ordinals.Start; i < crd.Spec.Ordinals.Start+crd.Spec.Replicas; i++ {
		configMapItems = append(configMapItems, corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("%s-%d", crd.Name, i), Namespace: crd.Namespace},
			Data:       map[string]string{nodeKeyFile: nodeKey},
		})
	}

	var mClient nodeKeyMockConfigClient
	mClient.ObjectList = corev1.ConfigMapList{Items: configMapItems}

	collector := NewNodeKeyCollector(&mClient)
	ctx := context.Background()

	return collector.Collect(ctx, &crd)
}

func TestNodeKeyCollector_InvalidJSON(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	const (
		namespace      = "strangelove"
		invalidNodeKey = `{"priv_key":{"type":"tendermint/PrivKeyEd25519","value": INVALID JSON}}`
	)

	var mClient nodeKeyMockConfigClient
	mClient.ObjectList = corev1.ConfigMapList{Items: []corev1.ConfigMap{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "dydx-0", Namespace: namespace},
			Data:       map[string]string{nodeKeyFile: invalidNodeKey},
		},
	}}

	var crd cosmosv1.CosmosFullNode
	crd.Name = "dydx"
	crd.Namespace = namespace
	crd.Spec.Replicas = 1

	collector := NewNodeKeyCollector(&mClient)

	_, err := collector.Collect(ctx, &crd)

	require.Error(t, err)
}

func TestNodeKeyCollector_NonZeroOrdinals(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	const (
		namespace = "strangelove"
		nodeKey1  = `{"priv_key":{"type":"tendermint/PrivKeyEd25519","value":"HBX8VFQ4OdWfOwIOR7jj0af8mVHik5iGW9o1xnn4vRltk1HmwQS2LLGrMPVS2LIUO9BUqmZ1Pjt+qM8x0ibHxQ=="}}`
	)

	var mClient nodeKeyMockConfigClient
	mClient.ObjectList = corev1.ConfigMapList{Items: []corev1.ConfigMap{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "dydx-5", Namespace: namespace},
			Data:       map[string]string{nodeKeyFile: nodeKey1},
		},
	}}

	var crd cosmosv1.CosmosFullNode
	crd.Name = "dydx"
	crd.Namespace = namespace
	crd.Spec.Replicas = 2
	crd.Spec.Ordinals.Start = 5

	collector := NewNodeKeyCollector(&mClient)

	nodeKeys, err := collector.Collect(ctx, &crd)

	require.NoError(t, err)
	require.Len(t, nodeKeys, 2)
	require.Contains(t, nodeKeys, client.ObjectKey{Name: "dydx-5", Namespace: namespace})
	require.Contains(t, nodeKeys, client.ObjectKey{Name: "dydx-6", Namespace: namespace})
}

func TestNodeKey_ID(t *testing.T) {
	t.Parallel()

	// Create a known node key with fixed private key for testing
	privateKey := ed25519.PrivateKey([]byte("test-private-key-for-deterministic-id-generation"))
	nodeKey := NodeKey{
		PrivKey: NodeKeyPrivKey{
			Type:  "tendermint/PrivKeyEd25519",
			Value: privateKey,
		},
	}

	// Calculate expected ID manually
	pub := privateKey.Public()
	hash := sha256.Sum256(pub.(ed25519.PublicKey))
	expectedID := hex.EncodeToString(hash[:20])

	actualID := nodeKey.ID()

	require.Equal(t, expectedID, actualID)
}

func TestNodeKeyCollector_DecreaseReplicas(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	const namespace = "strangelove"

	var mClient nodeKeyMockConfigClient
	mClient.ObjectList = corev1.ConfigMapList{Items: []corev1.ConfigMap{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "dydx-0", Namespace: namespace},
			Data:       map[string]string{nodeKeyFile: `{"priv_key":{"type":"tendermint/PrivKeyEd25519","value":"key1"}}`},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "dydx-1", Namespace: namespace},
			Data:       map[string]string{nodeKeyFile: `{"priv_key":{"type":"tendermint/PrivKeyEd25519","value":"key2"}}`},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "dydx-2", Namespace: namespace},
			Data:       map[string]string{nodeKeyFile: `{"priv_key":{"type":"tendermint/PrivKeyEd25519","value":"key3"}}`},
		},
	}}

	var crd cosmosv1.CosmosFullNode
	crd.Name = "dydx"
	crd.Namespace = namespace
	crd.Spec.Replicas = 2 // Reduced from 3 to 2

	collector := NewNodeKeyCollector(&mClient)

	nodeKeys, err := collector.Collect(ctx, &crd)

	require.NoError(t, err)
	require.Len(t, nodeKeys, 2)
	require.Contains(t, nodeKeys, client.ObjectKey{Name: "dydx-0", Namespace: namespace})
	require.Contains(t, nodeKeys, client.ObjectKey{Name: "dydx-1", Namespace: namespace})
	require.NotContains(t, nodeKeys, client.ObjectKey{Name: "dydx-2", Namespace: namespace})
}
