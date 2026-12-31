package watch

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	statusJSON    = `{"result":{"node_info":{"network":"cosmoshub-4"},"sync_info":{"latest_block_height":"120","latest_block_time":"2026-10-30T09:10:11Z","catching_up":false}}}`
	blockJSON     = `{"sdk_block":{"header":{"chain_id":"cosmoshub-4","height":"119","time":"2026-10-30T09:10:05Z"}}}`
	proposalsJSON = `{"proposals":[],"pagination":{"next_key":null}}`
)

func TestObserve(t *testing.T) {
	rpc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rpc/block" && r.URL.Query().Get("height") == "20" {
			_, _ = w.Write([]byte(`{"result":{"block":{"header":{"chain_id":"cosmoshub-4","height":"20","time":"2026-10-30T09:00:11Z"}}}}`))
			return
		}
		if r.Method != "GET" || r.URL.Path != "/rpc/status" {
			t.Errorf("unexpected RPC request %s %s", r.Method, r.URL)
		}
		_, _ = w.Write([]byte(statusJSON))
	}))
	defer rpc.Close()
	rest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("unexpected method %s", r.Method)
		}
		switch r.URL.Path {
		case latestBlockPath:
			_, _ = w.Write([]byte(strings.Replace(blockJSON, "sdk_block", "block", 1)))
		case proposalsPath:
			q := r.URL.Query()
			if q.Get("proposal_status") != votingPeriod {
				t.Error("expected voting period filter")
			}
			switch q.Get("pagination.key") {
			case "":
				_, _ = w.Write([]byte(`{"proposals":[
					{"id":"14","status":"PROPOSAL_STATUS_REJECTED","messages":[{"@type":"/cosmos.upgrade.v1beta1.MsgSoftwareUpgrade","plan":{"name":"ignored","height":"128"}}]},
					{"id":"15","status":"PROPOSAL_STATUS_VOTING_PERIOD","messages":[
						{"@type":"/other.module.Msg","plan":{"name":"untrusted","height":"128"}},
						{"@type":"/cosmos.upgrade.v1beta1.MsgSoftwareUpgrade","plan":{"name":"candidate","height":"135","info":"ignore me"}}]}
				],"pagination":{"next_key":"+/8="}}`))
			case "+/8=":
				_, _ = w.Write([]byte(`{"proposals":[{"id":"16","status":"PROPOSAL_STATUS_VOTING_PERIOD","messages":[
					{"@type":"/cosmos.gov.v1.MsgExecLegacyContent","content":{"@type":"/cosmos.upgrade.v1beta1.SoftwareUpgradeProposal","plan":{"name":"legacy","height":"136"}}},
					{"@type":"/cosmos.gov.v1.MsgExecLegacyContent","content":{"@type":"/cosmos.upgrade.v1beta1.CancelSoftwareUpgradeProposal"}}
				]}],"pagination":{"next_key":null}}`))
			default:
				t.Errorf("unexpected key %q", q.Get("pagination.key"))
			}
		case currentPlanPath:
			_, _ = w.Write([]byte(`{"plan":{"name":"confirmed","height":"130","info":"unknown"}}`))
		default:
			t.Errorf("unexpected REST path %s", r.URL)
		}
	}))
	defer rest.Close()
	got, err := Observe(t.Context(), rest.Client(), rest.URL+"/", rpc.URL+"/rpc", "cosmoshub-4")
	require.NoError(t, err)
	require.Equal(t, Observation{
		Height:    120,
		BlockTime: time.Date(2026, 10, 30, 9, 10, 11, 0, time.UTC),
		ETA:       time.Date(2026, 10, 30, 9, 11, 11, 0, time.UTC),
		Plan:      &Plan{Name: "confirmed", Height: 130},
		Voting:    []Plan{{Name: "candidate", Height: 135, ProposalID: "15"}, {Name: "legacy", Height: 136, ProposalID: "16"}},
	}, got)
}

func TestObserveNoPlanAndErrors(t *testing.T) {
	for _, tc := range []struct {
		name, path, body string
		status           int
	}{
		{"no plan", currentPlanPath, `{"plan":null}`, 200},
		{"missing plan", currentPlanPath, `{}`, 200},
		{"duplicate plan", currentPlanPath, `{"plan":{"name":"v2","height":"200"},"plan":null}`, 200},
		{"null envelope", currentPlanPath, `null`, 200},
		{"empty plan", currentPlanPath, `{"plan":{}}`, 200},
		{"deprecated time upgrade", currentPlanPath, `{"plan":{"name":"v2","height":"0"}}`, 200},
		{"negative height", currentPlanPath, `{"plan":{"name":"v2","height":"-1"}}`, 200},
		{"error in body", currentPlanPath, `{"plan":null,"code":13}`, 200},
		{"trailing JSON", currentPlanPath, `{"plan":null}{}`, 200},
		{"wrong RPC chain", "/status", strings.Replace(statusJSON, "cosmoshub-4", "other", 1), 200},
		{"wrong REST chain", latestBlockPath, strings.Replace(blockJSON, "cosmoshub-4", "other", 1), 200},
		{"no blocks", latestBlockPath, `{"sdk_block":null,"block":null}`, 200},
		{"no header", latestBlockPath, `{"block":{"header":null}}`, 200},
		{"REST stale", latestBlockPath, strings.Replace(blockJSON, "119", "94", 1), 200},
		{"REST ahead", latestBlockPath, strings.Replace(blockJSON, "119", "146", 1), 200},
		{"REST old block", latestBlockPath, strings.Replace(blockJSON, "09:10:05", "09:07:05", 1), 200},
		{"REST future block", latestBlockPath, strings.Replace(blockJSON, "09:10:05", "09:14:05", 1), 200},
		{"inconsistent headers", latestBlockPath, strings.Replace(blockJSON, `{"sdk_block"`, `{"block":{},"sdk_block"`, 1), 200},
		{"catching up", "/status", strings.Replace(statusJSON, "false", "true", 1), 200},
		{"missing sync flag", "/status", strings.Replace(statusJSON, "false", "null", 1), 200},
		{"unexpected response", proposalsPath, `{"error":"unavailable"}`, 200},
		{"loop", proposalsPath, `{"proposals":[],"pagination":{"next_key":"a"}}`, 200},
		{"oversized", currentPlanPath, `{"plan":null}` + strings.Repeat(" ", maxResponse), 200},
		{"server error", currentPlanPath, `{"plan":null}`, 503},
		{"redirect", currentPlanPath, "", 302},
	} {
		t.Run(tc.name, func(t *testing.T) {
			responses := map[string]string{"/status": statusJSON, latestBlockPath: blockJSON, proposalsPath: proposalsJSON, currentPlanPath: `{"plan":null}`}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == tc.path {
					w.Header().Set("Location", "/redirected")
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
					return
				}
				if r.URL.Path == "/redirected" {
					t.Error("followed redirect")
				}
				_, _ = w.Write([]byte(responses[r.URL.Path]))
			}))
			defer server.Close()
			got, err := Observe(t.Context(), server.Client(), server.URL, server.URL, "cosmoshub-4")
			if tc.name == "no plan" {
				require.NoError(t, err)
				require.Nil(t, got.Plan)
				require.Empty(t, got.Voting)
				require.Equal(t, uint64(120), got.Height)
				return
			}
			require.Error(t, err)
			require.Zero(t, got)
		})
	}
}
