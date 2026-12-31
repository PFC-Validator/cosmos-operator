// Package watch observes the public Cosmos SDK and CometBFT APIs without
// interpreting proposal text, release URLs or arbitrary plan metadata.
package watch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	latestBlockPath = "/cosmos/base/tendermint/v1beta1/blocks/latest"
	proposalsPath   = "/cosmos/gov/v1/proposals"
	currentPlanPath = "/cosmos/upgrade/v1beta1/current_plan"
	votingPeriod    = "PROPOSAL_STATUS_VOTING_PERIOD"
	maxResponse     = 4 << 20
)

// Plan identifies a scheduled upgrade or a candidate in a governance vote.
// The upgrade module does not provide a proposal ID for CurrentPlan.
type Plan struct {
	Name       string
	Height     uint64
	ProposalID string
}

type Observation struct {
	Height    uint64
	BlockTime time.Time
	ETA       time.Time // optional estimate, never used to choose an upgrade height
	Plan      *Plan
	Voting    []Plan
}

// Observe returns an all-or-nothing observation. Only the upgrade module can
// confirm a plan. A vote, even one that passes during polling, cannot do so.
func Observe(ctx context.Context, client *http.Client, rest, rpc, chainID string) (Observation, error) {
	if client == nil || chainID == "" {
		return Observation{}, errors.New("missing HTTP client or chain ID")
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	// Keep the supplied transport (e.g. private CA) but never follow a node
	// redirect to another host or carry cookies across endpoints.
	hc := &http.Client{
		Transport:     client.Transport,
		Timeout:       client.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	var status struct {
		Result struct {
			Node struct {
				Network string `json:"network"`
			} `json:"node_info"`
			Sync struct {
				CatchingUp *bool     `json:"catching_up"`
				Height     int64     `json:"latest_block_height,string"`
				Time       time.Time `json:"latest_block_time"`
			} `json:"sync_info"`
		} `json:"result"`
	}
	if err := get(ctx, hc, rpc, "/status", &status); err != nil {
		return Observation{}, err
	}
	sync := status.Result.Sync
	if status.Result.Node.Network != chainID || sync.CatchingUp == nil || *sync.CatchingUp || sync.Height < 1 || sync.Time.IsZero() {
		return Observation{}, fmt.Errorf("RPC status does not show a synced node on %q", chainID)
	}

	if err := checkLatestBlock(ctx, hc, rest, chainID, sync.Height, sync.Time); err != nil {
		return Observation{}, err
	}

	votes, err := votingPlans(ctx, hc, rest)
	if err != nil {
		return Observation{}, err
	}
	// Query last to minimize the window for cancellation or rescheduling.
	var current json.RawMessage
	if err := get(ctx, hc, rest, currentPlanPath, &current); err != nil {
		return Observation{}, err
	}
	plan, err := currentPlan(current)
	if err != nil {
		return Observation{}, err
	}
	obs := Observation{Height: uint64(sync.Height), BlockTime: sync.Time, Voting: votes, Plan: plan}
	if plan != nil && obs.Height > 100 && plan.Height > obs.Height {
		obs.ETA = estimate(ctx, hc, rpc, chainID, obs)
	}
	return obs, nil
}

// A healthy RPC cannot vouch for a separate REST host. Check the REST
// chain identity and tip before trusting a cancellation from that host.
func checkLatestBlock(ctx context.Context, client *http.Client, rest, chainID string, height int64, blockTime time.Time) error {
	type block struct {
		Header struct {
			ChainID string    `json:"chain_id"`
			Height  int64     `json:"height,string"`
			Time    time.Time `json:"time"`
		} `json:"header"`
	}
	var latest struct {
		Block    *block `json:"block"`
		SDKBlock *block `json:"sdk_block"`
	}
	if err := get(ctx, client, rest, latestBlockPath, &latest); err != nil {
		return err
	}
	b := latest.SDKBlock
	if b == nil {
		b = latest.Block
	}
	if b == nil || b.Header.ChainID != chainID || b.Header.Height <= 0 || b.Header.Time.IsZero() {
		return fmt.Errorf("REST latest block missing or invalid for %q", chainID)
	}
	if legacy := latest.Block; legacy != nil && legacy.Header != b.Header {
		return errors.New("REST latest block headers disagree")
	}
	delta := b.Header.Height - height
	if delta < -25 || delta > 25 || b.Header.Time.Sub(blockTime).Abs() > 2*time.Minute {
		return fmt.Errorf("REST and RPC disagree on chain tip (heights %d and %d)", b.Header.Height, height)
	}
	return nil
}

// Require exactly one plan field. Unmarshaling directly into a pointer
// would let a missing field or a duplicate null masquerade as cancellation.
func currentPlan(current json.RawMessage) (*Plan, error) {
	d := json.NewDecoder(bytes.NewReader(current))
	open, err := d.Token()
	if err != nil || open != json.Delim('{') {
		return nil, errors.New("invalid current_plan object")
	}
	key, err := d.Token()
	var raw json.RawMessage
	if err != nil || key != "plan" || d.Decode(&raw) != nil || d.More() {
		return nil, errors.New("invalid current_plan response, expected an explicit plan or null")
	}
	if string(raw) == "null" {
		return nil, nil
	}
	return parsePlan(raw)
}

func parsePlan(raw json.RawMessage) (*Plan, error) {
	var p struct {
		Name   string `json:"name"`
		Height int64  `json:"height,string"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.Name) == "" || p.Height <= 0 {
		return nil, errors.New("invalid Cosmos upgrade plan name or height")
	}
	return &Plan{Name: p.Name, Height: uint64(p.Height)}, nil
}

type proposal struct {
	ID       uint64 `json:"id,string"`
	Status   string `json:"status"`
	Messages []struct {
		Type    string          `json:"@type"`
		Plan    json.RawMessage `json:"plan"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

func (p proposal) upgrades() ([]Plan, error) {
	var votes []Plan
	if p.Status != votingPeriod {
		return nil, nil
	}
	for _, msg := range p.Messages {
		var raw json.RawMessage
		switch msg.Type {
		case "/cosmos.upgrade.v1beta1.MsgSoftwareUpgrade":
			raw = msg.Plan
		case "/cosmos.gov.v1.MsgExecLegacyContent":
			var legacy struct {
				Type string          `json:"@type"`
				Plan json.RawMessage `json:"plan"`
			}
			if err := json.Unmarshal(msg.Content, &legacy); err != nil {
				return nil, err
			}
			if legacy.Type != "/cosmos.upgrade.v1beta1.SoftwareUpgradeProposal" {
				continue
			}
			raw = legacy.Plan
		default:
			continue
		}
		if p.ID == 0 {
			return nil, errors.New("upgrade proposal missing ID")
		}
		plan, err := parsePlan(raw)
		if err != nil {
			return nil, fmt.Errorf("proposal %d: %w", p.ID, err)
		}
		plan.ProposalID = fmt.Sprint(p.ID)
		votes = append(votes, *plan)
	}
	return votes, nil
}

func votingPlans(ctx context.Context, client *http.Client, rest string) ([]Plan, error) {
	q := url.Values{"proposal_status": {votingPeriod}, "pagination.limit": {"100"}}
	var votes []Plan
	seen := make(map[string]bool)
	for range 20 {
		var page struct {
			Proposals  []proposal `json:"proposals"`
			Pagination struct {
				NextKey string `json:"next_key"`
			} `json:"pagination"`
		}
		if err := get(ctx, client, rest, proposalsPath+"?"+q.Encode(), &page); err != nil {
			return nil, err
		}
		if page.Proposals == nil {
			return nil, errors.New("missing proposals array")
		}
		for _, proposal := range page.Proposals {
			plans, err := proposal.upgrades()
			if err != nil {
				return nil, err
			}
			votes = append(votes, plans...)
		}
		key := page.Pagination.NextKey
		if key == "" {
			return votes, nil
		}
		if len(key) > 1024 || seen[key] {
			return nil, errors.New("invalid proposals pagination key")
		}
		seen[key] = true
		q.Set("pagination.key", key)
	}
	return nil, errors.New("too many proposal pages")
}

func get(ctx context.Context, client *http.Client, base, path string, out any) error {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("expected HTTP(S) endpoint without credentials, query or fragment")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+path, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s returned HTTP %d", req.URL.Path, resp.StatusCode)
	}
	limit := maxResponse
	if path == latestBlockPath {
		// Some SDK versions return two copies of all block transactions.
		limit = 16 << 20
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return err
	}
	if len(body) > limit {
		return fmt.Errorf("response from %s too large", req.URL.Path)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode %s: %w", req.URL.Path, err)
	}
	return nil
}

// Historic data may be pruned. Never block an upgrade on an optional estimate.
func estimate(ctx context.Context, client *http.Client, rpc, chainID string, obs Observation) time.Time {
	var old struct {
		Result struct {
			Block struct {
				Header struct {
					ChainID string `json:"chain_id"`
					Height  uint64 `json:"height,string"`
					Time    time.Time
				}
			}
		}
	}
	height := obs.Height - 100
	if err := get(ctx, client, rpc, fmt.Sprintf("/block?height=%d", height), &old); err != nil {
		return time.Time{}
	}
	h := old.Result.Block.Header
	interval := obs.BlockTime.Sub(h.Time) / 100
	blocks := obs.Plan.Height - obs.Height
	if h.Height != height || h.ChainID != chainID || interval <= 0 || interval > time.Minute || blocks > 10000000 {
		return time.Time{}
	}
	return obs.BlockTime.Add(time.Duration(blocks) * interval)
}
