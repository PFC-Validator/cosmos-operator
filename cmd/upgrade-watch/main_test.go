package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bryanlabs/cosmos-operator/internal/upgrades/watch"
	"github.com/stretchr/testify/require"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fixture(t *testing.T, handler func(string, fields) any) (runner, *watch.Observation) {
	t.Helper()
	c, err := readConfig(strings.NewReader(`{"chainID":"cosmoshub-4","node":"hub","manifest":"hub/chain.yaml","rest":"https://rest.example","rpc":"https://rpc.example","builderSHA":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","delaySeconds":30,"releases":[{"plan":"v30","height":500,"proposalID":111,"tag":"v30.0.1","commit":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}]}`))
	require.NoError(t, err)
	obs := &watch.Observation{Height: 400, BlockTime: time.Now(), Plan: &watch.Plan{Name: "v30", Height: 500}}
	client := &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, "api.github.com", req.URL.Host)
		require.Equal(t, "Bearer test", req.Header.Get("Authorization"))
		var body fields
		if req.Body != nil && req.Body != http.NoBody {
			require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
		}
		route := req.Method + " " + strings.TrimPrefix(req.URL.Path, "/repos/PFC-Validator/example")
		if req.URL.Query().Get("head") != "" {
			route += "?head"
		}
		encoded, err := json.Marshal(handler(route, body))
		require.NoError(t, err)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(encoded)))}, nil
	})}
	return runner{cfg: c, observe: func(context.Context) (watch.Observation, error) { return *obs, nil },
		ensure: func(context.Context, release) (string, error) {
			return "ghcr.io/pfc-validator/heighliner/gaia@sha256:" + strings.Repeat("a", 64), nil
		},
		repo: &repository{client: client, name: "PFC-Validator/example", token: "test", bot: "example[bot]"}}, obs
}

func TestConfirmedPlan(t *testing.T) {
	raw := "apiVersion: cosmos.strange.love/v1\nkind: CosmosFullNode\nmetadata:\n  name: hub\nspec:\n  chain:\n    chainID: cosmoshub-4\n    versions:\n      - height: 0\n        image: old:v1 # keep\n"
	id := strings.Repeat("c", 40)
	var prs []pull
	writes := 0
	r, _ := fixture(t, func(route string, b fields) any {
		if strings.HasPrefix(route, "POST") {
			writes++
		}
		switch route {
		case "GET /pulls", "GET /pulls?head":
			return prs
		case "GET /commits/main":
			return fields{"sha": id, "commit": fields{"tree": fields{"sha": id}}}
		case "GET /contents/hub/chain.yaml":
			return fields{"path": "hub/chain.yaml", "encoding": "base64", "type": "file", "content": base64.StdEncoding.EncodeToString([]byte(raw)), "size": len(raw)}
		case "POST /git/trees":
			data, err := json.Marshal(b)
			require.NoError(t, err)
			require.Contains(t, string(data), "height: 500")
			require.Contains(t, string(data), "# keep")
			require.Contains(t, string(data), "upgradeDelaySeconds: 30")
			require.Contains(t, string(data), "@sha256:")
		case "POST /git/commits":
			require.Equal(t, []any{id}, b["parents"])
		case "POST /git/refs":
			require.True(t, strings.HasPrefix(b["ref"].(string), "refs/heads/upgrade-watch/"))
		case "POST /pulls":
			require.Equal(t, "main", b["base"])
			var p pull
			p.Head.Ref = b["head"].(string)
			p.Head.SHA = id
			p.Head.Repo.FullName = "PFC-Validator/example"
			p.User.Login = "example[bot]"
			p.Body = b["body"].(string)
			prs = append(prs, p)
		default:
			t.Fatalf("unexpected %s", route)
		}
		return fields{"sha": id}
	})
	require.NoError(t, r.poll(t.Context()))
	require.NoError(t, r.poll(t.Context()))
	require.Len(t, prs, 1)
	require.Equal(t, 4, writes)
}

func TestCancellation(t *testing.T) {
	var prs []pull
	closed := 0
	r, obs := fixture(t, func(route string, b fields) any {
		if route == "GET /pulls" {
			return prs
		}
		require.Equal(t, "PATCH /pulls/10", route)
		require.Equal(t, "closed", b["state"])
		closed++
		return nil
	})
	obs.Plan = nil
	var p pull
	p.Number = 10
	p.Head.Ref = branch(r.cfg, r.cfg.Releases[0])
	p.Head.SHA = strings.Repeat("b", 40)
	p.Head.Repo.FullName = r.repo.name
	p.User.Login = r.repo.bot
	p.Body = marker(p.Head.SHA) + "\nreview"
	prs = append(prs, p)
	p.Number = 11
	p.Head.SHA = "human-change"
	prs = append(prs, p)
	p.Number = 12
	p.Body = marker(p.Head.SHA) + "\n"
	p.User.Login = "other"
	prs = append(prs, p)
	require.NoError(t, r.poll(t.Context()))
	require.Equal(t, 1, closed)
}

func TestPrebuildAndGuards(t *testing.T) {
	r, obs := fixture(t, func(route string, b fields) any { require.Equal(t, "GET /pulls", route); return []pull{} })
	builds := 0
	r.ensure = func(context.Context, release) (string, error) { builds++; obs.Plan = nil; return "image", nil }
	require.ErrorContains(t, r.poll(t.Context()), "plan changed")
	obs.Voting = []watch.Plan{{Name: "v30", Height: 500, ProposalID: "111"}, {Name: "v30", Height: 500, ProposalID: "112"}}
	require.NoError(t, r.poll(t.Context()))
	require.Equal(t, 2, builds)
	obs.Voting = nil
	obs.Plan = &watch.Plan{Name: "v30", Height: 501}
	require.ErrorContains(t, r.poll(t.Context()), "mapping")
	obs.BlockTime = time.Now().Add(-time.Hour)
	require.ErrorContains(t, r.poll(t.Context()), "freshness")
	require.Equal(t, 2, builds)
}

func TestReinstatedPlan(t *testing.T) {
	for _, tc := range []struct {
		name, actor     string
		changed, merged bool
		want            string
	}{
		{"bot retirement", "example[bot]", false, false, "open"},
		{"reviewer closure", "reviewer", false, false, "closed"},
		{"edited branch", "example[bot]", true, false, "closed"},
		{"merged", "example[bot]", false, true, "closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var p pull
			r, obs := fixture(t, func(route string, b fields) any {
				switch route {
				case "GET /pulls":
					if p.State == "open" {
						return []pull{p}
					}
					return []pull{}
				case "GET /pulls?head":
					return []pull{p}
				case "PATCH /pulls/10":
					p.State = b["state"].(string)
					p.Body = b["body"].(string)
					return p
				case "GET /issues/10":
					return fields{"closed_by": fields{"login": tc.actor}}
				case "GET /git/ref/heads/" + p.Head.Ref:
					head := p.Head.SHA
					if tc.changed {
						head = strings.Repeat("e", 40)
					}
					return fields{"object": fields{"sha": head}}
				default:
					t.Fatalf("unexpected %s", route)
					return nil
				}
			})
			p.Number = 10
			p.State = "open"
			p.Head.Ref = branch(r.cfg, r.cfg.Releases[0])
			p.Head.Repo.FullName = r.repo.name
			p.Head.SHA = strings.Repeat("a", 40)
			p.User.Login = r.repo.bot
			initial := marker(p.Head.SHA) + "\nreview"
			p.Body = initial
			plan := obs.Plan
			obs.Plan = nil
			require.NoError(t, r.poll(t.Context()))
			require.Equal(t, "closed", p.State)
			if tc.merged {
				p.MergedAt = &obs.BlockTime
			}
			obs.Plan = plan
			err := r.poll(t.Context())
			if tc.changed {
				require.ErrorContains(t, err, "branch changed")
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.want, p.State)
			if p.State == "open" {
				require.Equal(t, initial, p.Body)
				require.NoError(t, r.poll(t.Context()))
			}
		})
	}
}

func TestCatalogChains(t *testing.T) {
	for _, chain := range []string{"gaia", "orai", "oraichain", "provenance", "terra", "terra-classic", "osmosis"} {
		t.Run(chain, func(t *testing.T) {
			c, err := readConfig(strings.NewReader(`{"chain":"` + chain + `","chainID":"network-1","node":"node","manifest":"node.yaml","rest":"https://rest.example","rpc":"https://rpc.example","builderSHA":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","releases":[{"plan":"upgrade","height":500,"tag":"1.2.3","commit":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}]}`))
			require.NoError(t, err)
			require.Equal(t, chain, c.Chain)
			other := c
			other.Chain = chain + "-other"
			require.NotEqual(t, branch(c, c.Releases[0]), branch(other, c.Releases[0]))
		})
	}
}
