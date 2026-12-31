package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/bryanlabs/cosmos-operator/internal/upgrades/manifest"
	"github.com/bryanlabs/cosmos-operator/internal/upgrades/watch"
)

type repository struct {
	client           *http.Client
	name, token, bot string
}
type fields map[string]any

func (g repository) api(ctx context.Context, method, path string, body, out any) error {
	var payload bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&payload).Encode(body); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://api.github.com/repos/"+g.name+path, &payload)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+g.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	hc := *g.client
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("%s %s failed with HTTP %d", method, path, res.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(out)
}

type pull struct {
	Number      int
	Body, State string
	MergedAt    *time.Time `json:"merged_at"`
	User        struct{ Login string }
	Head        struct {
		Ref, SHA string
		Repo     struct {
			FullName string `json:"full_name"`
		}
	}
}

func prefix(c config) string {
	target := sha256.Sum256([]byte(c.Manifest + "\n" + c.Node + "\n" + c.ChainID))
	return fmt.Sprintf("upgrade-watch/%x/", target[:10])
}

func branch(c config, m release) string {
	id := sha256.Sum256([]byte(fmt.Sprintf("%s\n%s\n%s\n%d\n%s\n%s", m.Plan, m.Tag, m.Commit, c.DelaySeconds, c.BuilderSHA, c.Chain)))
	return fmt.Sprintf("%s%d-%x", prefix(c), m.Height, id[:10])
}

func marker(head string) string { return "<!-- upgrade-watch " + head + " -->" }

const retired = "<!-- upgrade-watch: retired -->"

// restore distinguishes an automatic retirement from a reviewer closing a PR.
// An edited head or missing branch must go back to a maintainer for review.
func (g repository) restore(ctx context.Context, pr pull) error {
	if pr.State != "closed" || pr.MergedAt != nil {
		return nil
	}
	var issue struct {
		ClosedBy struct{ Login string } `json:"closed_by"`
	}
	if err := g.api(ctx, "GET", fmt.Sprintf("/issues/%d", pr.Number), nil, &issue); err != nil {
		return err
	}
	if issue.ClosedBy.Login == "" {
		return fmt.Errorf("cannot verify who closed upgrade PR #%d", pr.Number)
	}
	if issue.ClosedBy.Login != g.bot {
		return nil
	}
	body, ok := strings.CutSuffix(pr.Body, "\n"+retired)
	if !ok || !strings.HasPrefix(body, marker(pr.Head.SHA)+"\n") {
		return fmt.Errorf("plan reinstated but bot-closed PR #%d has changed or lacks a retirement marker; review manually", pr.Number)
	}
	var ref struct{ Object struct{ SHA string } }
	if err := g.api(ctx, "GET", "/git/ref/heads/"+pr.Head.Ref, nil, &ref); err != nil {
		return fmt.Errorf("check retired PR #%d branch before restoring: %w", pr.Number, err)
	}
	if ref.Object.SHA != pr.Head.SHA {
		return fmt.Errorf("retired PR #%d branch changed; review manually", pr.Number)
	}
	return g.api(ctx, "PATCH", fmt.Sprintf("/pulls/%d", pr.Number), fields{"state": "open", "body": body}, nil)
}

// retire closes only untouched proposals from this bot for this exact target.
// A canceled plan can never undo a change that a human already merged.
func (g repository) retire(ctx context.Context, c config, p *watch.Plan, m *release) error {
	var stale []pull
	for page := 1; ; page++ {
		var prs []pull
		if err := g.api(ctx, "GET", fmt.Sprintf("/pulls?state=open&base=main&per_page=100&page=%d", page), nil, &prs); err != nil {
			return err
		}
		for _, pr := range prs {
			if pr.User.Login != g.bot || pr.Head.Repo.FullName != g.name || !strings.HasPrefix(pr.Head.Ref, prefix(c)) || !strings.HasPrefix(pr.Body, marker(pr.Head.SHA)+"\n") {
				continue
			}
			if p != nil && m != nil && pr.Head.Ref == branch(c, *m) {
				continue
			}
			stale = append(stale, pr)
		}
		if len(prs) < 100 {
			break
		}
	}
	for _, pr := range stale {
		if err := g.api(ctx, "PATCH", fmt.Sprintf("/pulls/%d", pr.Number), fields{"state": "closed", "body": strings.TrimSuffix(pr.Body, "\n"+retired) + "\n" + retired}, nil); err != nil {
			return err
		}
	}
	return nil
}

// Create a new branch only after its entire tree is ready. No update-ref,
// direct main push, merge or force push is needed.
func (g repository) propose(ctx context.Context, c config, m release, image string, obs watch.Observation) error {
	ref := branch(c, m)
	owner, _, _ := strings.Cut(g.name, "/")
	var previous []pull
	if err := g.api(ctx, "GET", "/pulls?state=all&head="+owner+":"+ref+"&base=main", nil, &previous); err != nil {
		return err
	}
	if len(previous) > 0 {
		pr := previous[0]
		if pr.Head.Repo.FullName != g.name || pr.User.Login != g.bot || pr.Head.Ref != ref {
			return errors.New("unexpected owner of upgrade branch")
		}
		return g.restore(ctx, pr)
	}
	var base struct {
		SHA    string
		Commit struct{ Tree struct{ SHA string } }
	}
	if err := g.api(ctx, "GET", "/commits/main", nil, &base); err != nil {
		return err
	}
	if !sha.MatchString(base.SHA) || !sha.MatchString(base.Commit.Tree.SHA) {
		return errors.New("invalid GitOps base commit")
	}
	var file struct {
		Content, Encoding, Type, Path string
		Size                          int
	}
	if err := g.api(ctx, "GET", "/contents/"+c.Manifest+"?ref="+base.SHA, nil, &file); err != nil {
		return err
	}
	raw, err := base64.StdEncoding.DecodeString(file.Content)
	if err != nil || file.Encoding != "base64" || file.Type != "file" || file.Path != c.Manifest || len(raw) != file.Size {
		return errors.New("invalid GitOps file response")
	}
	next, err := manifest.Append(raw, c.Node, c.ChainID, m.Height, image, c.DelaySeconds)
	if err != nil || bytes.Equal(raw, next) {
		return err
	}
	title := fmt.Sprintf("Upgrade %s to %s %s at height %d", c.Node, c.Chain, m.Tag, m.Height)
	var tree, commit struct{ SHA string }
	entry := fields{"path": c.Manifest, "mode": "100644", "type": "blob", "content": string(next)}
	if err := g.api(ctx, "POST", "/git/trees", fields{"base_tree": base.Commit.Tree.SHA, "tree": []fields{entry}}, &tree); err != nil {
		return err
	}
	if !sha.MatchString(tree.SHA) {
		return errors.New("invalid tree SHA")
	}
	if err := g.api(ctx, "POST", "/git/commits", fields{"message": title, "tree": tree.SHA, "parents": []string{base.SHA}}, &commit); err != nil {
		return err
	}
	if !sha.MatchString(commit.SHA) {
		return errors.New("invalid commit SHA")
	}
	if err := g.api(ctx, "POST", "/git/refs", fields{"ref": "refs/heads/" + ref, "sha": commit.SHA}, nil); err != nil {
		return err
	}
	proposal := ""
	if m.ProposalID != 0 {
		proposal = fmt.Sprintf("Configured governance proposal %d. ", m.ProposalID)
	}
	timing := fmt.Sprintf("At the last check, %d blocks remained after block %d.", m.Height-obs.Height, obs.Height)
	if !obs.ETA.IsZero() {
		timing += fmt.Sprintf(" Estimated upgrade time is %s based on the previous 100 blocks.", obs.ETA.UTC().Format(time.RFC3339))
	}
	body := fmt.Sprintf("%s\n%sThe current %s upgrade plan is %s at height %d. The configured delay is %d seconds. %s\n\nReviewed release `%s` at source commit `%s`. Resolve its upstream repository from the [pinned Heighliner catalog](https://github.com/PFC-Validator/heighliner/tree/%s/chains); selected entry: `%s`.\n\nHeighliner completed its smoke test and scan gate for `%s`.\n\nBefore merging, verify the active plan, release compatibility, remaining blocks and image pull access. Flux applies the change after merge.", marker(commit.SHA), proposal, c.ChainID, m.Plan, m.Height, c.DelaySeconds, timing, m.Tag, m.Commit, c.BuilderSHA, c.Chain, image)
	return g.api(ctx, "POST", "/pulls", fields{"title": title, "head": ref, "base": "main", "body": body}, nil)
}
