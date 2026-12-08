package fullnode

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/kube"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

type NodeKey struct {
	PrivKey NodeKeyPrivKey `json:"priv_key"`
}

type NodeKeyPrivKey struct {
	Type  string             `json:"type"`
	Value ed25519.PrivateKey `json:"value"`
}

type validatorKey struct {
	Address string `json:"address"`
	PubKey  struct {
		Type  string            `json:"type"`
		Value ed25519.PublicKey `json:"value"`
	} `json:"pub_key"`
	PrivKey NodeKeyPrivKey `json:"priv_key"`
}

type validatorState struct {
	Height    json.RawMessage `json:"height"`
	Round     int64           `json:"round"`
	Step      int8            `json:"step"`
	Signature string          `json:"signature,omitempty"`
	SignBytes string          `json:"signbytes,omitempty"`
}

func (nk NodeKey) ID() string {
	pub := nk.PrivKey.Value.Public()
	hash := sha256.Sum256(pub.(ed25519.PublicKey))
	return hex.EncodeToString(hash[:20])
}

func randNodeKey() (*NodeKey, error) {
	_, pk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("failed to generate ed25519 node key: %w", err)
	}
	return &NodeKey{
		PrivKey: NodeKeyPrivKey{
			Type:  "tendermint/PrivKeyEd25519",
			Value: pk,
		},
	}, nil
}

// NodeKeyRepresenter represents a NodeKey and its marshaled form. Since NodeKeys can be pulled from ConfigMaps, we store the marshaled form to avoid re-marshaling during ConfigMap creation.
type NodeKeyRepresenter struct {
	NodeKey          NodeKey
	MarshaledNodeKey []byte
}

// Namespace maps an ObjectKey using the instance name to NodeKey.
type NodeKeys map[client.ObjectKey]NodeKeyRepresenter

// NodeKeyCollector finds and collects node key information.
type NodeKeyCollector struct {
	client         Client
	identityReader Getter
}

func NewNodeKeyCollector(client Client) *NodeKeyCollector {
	return &NodeKeyCollector{
		client:         client,
		identityReader: client,
	}
}

// SetExternalIdentityReader selects the uncached reader used for externally managed tenant
// identity Secrets. An API reader lets the tenant manager use exact-name get permission without
// broad list/watch permission over every Secret in the namespace.
func (c *NodeKeyCollector) SetExternalIdentityReader(reader Getter) {
	if reader != nil {
		c.identityReader = reader
	}
}

// Collect node key information given the crd.
//
// Node keys are resolved in this order, and the order matters because generating a new key changes
// the node's p2p identity and breaks any peer that has the old <node-id>@<address> recorded:
//
//  1. The operator-managed Secret, which is where node keys live.
//  2. The instance ConfigMap, which is where they used to live. Adopting the existing value here is
//     what makes upgrading non-destructive; the key is then written to the Secret and dropped from
//     the ConfigMap.
//  3. A freshly generated key, only when the instance has no key anywhere.
func (c NodeKeyCollector) Collect(ctx context.Context, crd *cosmosv1.CosmosFullNode) (NodeKeys, kube.ReconcileError) {
	if cosmosv1.ManagedFullNodeKind() == cosmosv1.TenantCosmosFullNodeKind {
		return c.collectExternalIdentities(ctx, crd)
	}

	logger := log.FromContext(ctx)
	nodeKeys := make(NodeKeys)

	var cms corev1.ConfigMapList
	if err := c.client.List(ctx, &cms,
		client.InNamespace(crd.Namespace),
		client.MatchingFields{kube.ControllerOwnerField: crd.Name},
	); err != nil {
		return nil, kube.TransientError(fmt.Errorf("list existing configmaps: %w", err))
	}

	var secretList corev1.SecretList
	if err := c.client.List(ctx, &secretList,
		client.InNamespace(crd.Namespace),
		client.MatchingFields{kube.ControllerOwnerField: crd.Name},
	); err != nil {
		return nil, kube.TransientError(fmt.Errorf("list existing node key secrets: %w", err))
	}

	currentCms := ptrSlice(cms.Items)
	currentSecrets := ptrSlice(secretList.Items)

	for i := crd.Spec.Ordinals.Start; i < crd.Spec.Ordinals.Start+crd.Spec.Replicas; i++ {
		var secret corev1.Secret
		secret.Name = NodeKeySecretName(crd, i)
		secret.Namespace = crd.Namespace
		secret = *kube.FindOrDefaultCopy(currentSecrets, &secret)

		var confMap corev1.ConfigMap
		confMap.Name = instanceName(crd, i)
		confMap.Namespace = crd.Namespace
		confMap = *kube.FindOrDefaultCopy(currentCms, &confMap)

		var nodeKeyContent []byte
		var source string
		switch {
		case len(secret.Data[nodeKeyFile]) > 0:
			nodeKeyContent = secret.Data[nodeKeyFile]
			source = "secret"
		case confMap.Data[nodeKeyFile] != "":
			nodeKeyContent = []byte(confMap.Data[nodeKeyFile])
			source = "configmap"
		}

		var nodeKey NodeKey
		var marshaledNodeKey []byte

		if len(nodeKeyContent) > 0 {
			if err := json.Unmarshal(nodeKeyContent, &nodeKey); err != nil {
				return nil, kube.UnrecoverableError(fmt.Errorf("unmarshal node key: %w", err))
			}

			// Preserve the exact bytes. Re-marshaling is not deterministic and would show up as a
			// spurious update on every reconcile.
			marshaledNodeKey = nodeKeyContent

			if source == "configmap" {
				logger.Info("Adopting node key from configmap into secret, p2p identity is preserved",
					"ordinal", i, "secretName", NodeKeySecretName(crd, i))
			}
		} else {
			rNodeKey, err := randNodeKey()
			if err != nil {
				return nil, kube.UnrecoverableError(fmt.Errorf("generate node key: %w", err))
			}
			nodeKey = *rNodeKey

			marshaledNodeKey, err = json.Marshal(nodeKey)
			if err != nil {
				return nil, kube.UnrecoverableError(fmt.Errorf("marshal node key: %w", err))
			}
			logger.Info("Generating new node key", "ordinal", i)
		}

		nodeKeys[client.ObjectKey{Name: instanceName(crd, i), Namespace: crd.Namespace}] = NodeKeyRepresenter{
			NodeKey:          nodeKey,
			MarshaledNodeKey: marshaledNodeKey,
		}
	}
	return nodeKeys, nil
}

// collectExternalIdentities loads tenant validator identity from deterministic, externally
// managed Secrets. It never generates, adopts or mutates key material. Missing Secrets are
// transient because an ExternalSecret controller may still be materializing them; malformed
// identity is terminal and requires the tenant to correct its secret source.
func (c NodeKeyCollector) collectExternalIdentities(ctx context.Context, crd *cosmosv1.CosmosFullNode) (NodeKeys, kube.ReconcileError) {
	nodeKeys := make(NodeKeys)
	for i := crd.Spec.Ordinals.Start; i < crd.Spec.Ordinals.Start+crd.Spec.Replicas; i++ {
		name := ExternalIdentitySecretName(crd, i)
		var secret corev1.Secret
		if err := c.identityReader.Get(ctx, client.ObjectKey{Name: name, Namespace: crd.Namespace}, &secret); err != nil {
			return nil, kube.TransientError(fmt.Errorf("get required tenant identity secret %s: %w", name, err))
		}

		nodeKeyContent := secret.Data[nodeKeyFile]
		validatorKeyContent := secret.Data[privValidatorKeyFile]
		if len(nodeKeyContent) == 0 || len(validatorKeyContent) == 0 {
			return nil, kube.UnrecoverableError(fmt.Errorf(
				"tenant identity secret %s must contain %s and %s", name, nodeKeyFile, privValidatorKeyFile))
		}

		nodeKey, err := parseNodeKey(nodeKeyContent)
		if err != nil {
			return nil, kube.UnrecoverableError(fmt.Errorf("invalid %s in tenant identity secret %s: %w", nodeKeyFile, name, err))
		}
		if err := validateValidatorKey(validatorKeyContent); err != nil {
			return nil, kube.UnrecoverableError(fmt.Errorf("invalid %s in tenant identity secret %s: %w", privValidatorKeyFile, name, err))
		}
		if state := secret.Data[privValidatorStateFile]; len(state) > 0 {
			if err := validateValidatorState(state); err != nil {
				return nil, kube.UnrecoverableError(fmt.Errorf("invalid %s in tenant identity secret %s: %w", privValidatorStateFile, name, err))
			}
		}

		nodeKeys[client.ObjectKey{Name: instanceName(crd, i), Namespace: crd.Namespace}] = NodeKeyRepresenter{
			NodeKey:          nodeKey,
			MarshaledNodeKey: nodeKeyContent,
		}
	}
	return nodeKeys, nil
}

func validateValidatorState(content []byte) error {
	var state validatorState
	if err := json.Unmarshal(content, &state); err != nil {
		return err
	}
	heightText := strings.Trim(string(state.Height), `"`)
	height, err := strconv.ParseInt(heightText, 10, 64)
	if err != nil || height < 0 {
		return fmt.Errorf("height must be a non-negative decimal string")
	}
	if state.Round < 0 {
		return fmt.Errorf("round must be non-negative")
	}
	if state.Step < 0 || state.Step > 3 {
		return fmt.Errorf("step must be between 0 and 3")
	}
	if (state.Signature == "") != (state.SignBytes == "") {
		return fmt.Errorf("signature and signbytes must either both be present or both be absent")
	}
	if height > 0 && state.Step > 0 && state.Signature == "" {
		return fmt.Errorf("a signed high-water state must include signature and signbytes")
	}
	if state.Signature != "" {
		signature, decodeErr := base64.StdEncoding.DecodeString(state.Signature)
		if decodeErr != nil || len(signature) != ed25519.SignatureSize {
			return fmt.Errorf("signature must be a base64-encoded Ed25519 signature")
		}
		if _, decodeErr := hex.DecodeString(state.SignBytes); decodeErr != nil || len(state.SignBytes) == 0 {
			return fmt.Errorf("signbytes must be non-empty hexadecimal data")
		}
	}
	return nil
}

func parseNodeKey(content []byte) (NodeKey, error) {
	var nodeKey NodeKey
	if err := json.Unmarshal(content, &nodeKey); err != nil {
		return NodeKey{}, err
	}
	if nodeKey.PrivKey.Type != "tendermint/PrivKeyEd25519" || len(nodeKey.PrivKey.Value) != ed25519.PrivateKeySize {
		return NodeKey{}, fmt.Errorf("expected an Ed25519 private key")
	}
	return nodeKey, nil
}

func validateValidatorKey(content []byte) error {
	var key validatorKey
	if err := json.Unmarshal(content, &key); err != nil {
		return err
	}
	if key.PubKey.Type != "tendermint/PubKeyEd25519" || len(key.PubKey.Value) != ed25519.PublicKeySize {
		return fmt.Errorf("expected an Ed25519 public key")
	}
	if key.PrivKey.Type != "tendermint/PrivKeyEd25519" || len(key.PrivKey.Value) != ed25519.PrivateKeySize {
		return fmt.Errorf("expected an Ed25519 private key")
	}
	derivedPublic := key.PrivKey.Value.Public().(ed25519.PublicKey)
	if !bytes.Equal(derivedPublic, key.PubKey.Value) {
		return fmt.Errorf("public and private keys do not match")
	}
	addressBytes, err := hex.DecodeString(key.Address)
	if err != nil || len(addressBytes) != 20 {
		return fmt.Errorf("address must be a 20-byte hexadecimal value")
	}
	hash := sha256.Sum256(key.PubKey.Value)
	if !bytes.Equal(addressBytes, hash[:20]) {
		return fmt.Errorf("address does not match public key")
	}
	return nil
}
