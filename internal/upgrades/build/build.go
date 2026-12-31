// Package build coordinates pinned Heighliner builds through GitHub Actions.
package build

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const (
	repo     = "PFC-Validator/heighliner"
	api      = "https://api.github.com/repos/" + repo
	workflow = "/actions/workflows/upgrade-build.yml"
)

var (
	sha       = regexp.MustCompile(`^[a-f0-9]{40}$`)
	chainName = regexp.MustCompile(`^[a-z0-9]+([_-][a-z0-9]+)*$`)
	release   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	digest    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

type run struct {
	ID                        int64
	Status, Conclusion, Event string
	Title                     string `json:"display_title"`
	Branch                    string `json:"head_branch"`
	SHA                       string `json:"head_sha"`
	Repo                      struct {
		Name string `json:"full_name"`
	} `json:"head_repository"`
}

// Ensure returns an immutable image on success, or an empty string while
// dispatched or pending. A failed build needs explicit operator intervention.
func Ensure(ctx context.Context, client *http.Client, token, builderSHA, chain, tag, commit string) (string, error) {
	if client == nil || token == "" || !sha.MatchString(builderSHA) || !sha.MatchString(commit) ||
		!chainName.MatchString(chain) || !release.MatchString(tag) {
		return "", errors.New("invalid Heighliner credentials or build inputs")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	c := *client
	c.Jar = nil
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	b := builder{ctx, &c, token}
	request := fmt.Sprintf("%x", sha256.Sum256([]byte(chain+"\n"+tag+"\n"+commit)))
	r, err := b.findRun(builderSHA, request)
	if err != nil {
		return "", err
	}
	if r == nil {
		var head struct{ SHA string }
		if err := b.get("/commits/main", &head); err != nil {
			return "", err
		}
		if head.SHA != builderSHA {
			return "", errors.New("current Heighliner main differs from the approved builder SHA")
		}
		payload, err := json.Marshal(map[string]any{
			"ref":    "main",
			"inputs": map[string]string{"chain": chain, "tag": tag, "commit": commit, "request": request},
		})
		if err != nil {
			return "", err
		}
		_, err = b.call(workflow+"/dispatches", payload, false)
		return "", err
	}
	if r.Status != "completed" {
		return "", nil
	}
	if r.Conclusion != "success" {
		return "", fmt.Errorf("upstream Heighliner run %d did not succeed (%s)", r.ID, r.Conclusion)
	}
	sum, err := b.readDigest(r.ID, request)
	if err != nil {
		return "", err
	}
	return "ghcr.io/pfc-validator/heighliner/" + chain + ":" + commit + "@" + sum, nil
}

type builder struct {
	ctx    context.Context
	client *http.Client
	token  string
}

func (b builder) findRun(builderSHA, request string) (*run, error) {
	// GitHub caps filtered workflow searches at 1,000 runs. Do not dispatch
	// a duplicate when we cannot inspect all matching pages.
	for page := 1; page <= 10; page++ {
		var result struct {
			Count *int  `json:"total_count"`
			Runs  []run `json:"workflow_runs"`
		}
		path := fmt.Sprintf("%s/runs?branch=main&event=workflow_dispatch&head_sha=%s&per_page=100&page=%d", workflow, builderSHA, page)
		if err := b.get(path, &result); err != nil {
			return nil, err
		}
		if result.Count == nil || *result.Count < 0 || result.Runs == nil {
			return nil, errors.New("invalid Heighliner workflow listing")
		}
		for _, r := range result.Runs {
			if r.Title != "upgrade-"+request {
				continue
			}
			if r.ID <= 0 || r.SHA != builderSHA || r.Branch != "main" || r.Event != "workflow_dispatch" || !strings.EqualFold(r.Repo.Name, repo) {
				return nil, errors.New("unexpected Heighliner workflow provenance")
			}
			return &r, nil
		}
		if (page-1)*100+len(result.Runs) >= *result.Count {
			return nil, nil
		}
		if len(result.Runs) < 100 {
			break
		}
	}
	return nil, errors.New("incomplete Heighliner workflow search")
}

func (b builder) readDigest(id int64, request string) (string, error) {
	var result struct {
		Count     int `json:"total_count"`
		Artifacts []struct {
			ID      int64
			Name    string
			Expired bool
		}
	}
	if err := b.get(fmt.Sprintf("/actions/runs/%d/artifacts?name=upgrade-image", id), &result); err != nil {
		return "", err
	}
	if result.Count != 1 || len(result.Artifacts) != 1 || result.Artifacts[0].ID <= 0 || result.Artifacts[0].Name != "upgrade-image" || result.Artifacts[0].Expired {
		return "", errors.New("expected one live upgrade-image artifact for the successful run")
	}
	data, err := b.call(fmt.Sprintf("/actions/artifacts/%d/zip", result.Artifacts[0].ID), nil, true)
	if err != nil {
		return "", err
	}
	return verify(data, request)
}

func verify(data []byte, request string) (string, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(z.File) != 2 {
		return "", errors.New("invalid upgrade-image archive")
	}
	files := map[string]string{}
	for _, f := range z.File {
		if (f.Name != "request.txt" && f.Name != "digest.txt") || !f.Mode().IsRegular() || f.UncompressedSize64 > 128 {
			return "", errors.New("unexpected upgrade-image entry")
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		v, err := io.ReadAll(io.LimitReader(rc, 129))
		closeErr := rc.Close()
		if err != nil || closeErr != nil || len(v) > 128 {
			return "", errors.New("invalid upgrade-image entry")
		}
		files[f.Name] = strings.TrimSuffix(string(v), "\n")
	}
	if files["request.txt"] != request || !digest.MatchString(files["digest.txt"]) {
		return "", errors.New("artifact does not match the upgrade request or has an invalid digest")
	}
	return files["digest.txt"], nil
}

func (b builder) get(path string, dest any) error {
	body, err := b.call(path, nil, false)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, dest)
}

func (b builder) call(path string, payload []byte, archive bool) ([]byte, error) {
	method := http.MethodGet
	if payload != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(b.ctx, method, api+path, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+b.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for redirects := 0; ; redirects++ {
		resp, err := b.client.Do(req)
		if err != nil {
			// Signed download URLs must not appear in logs.
			return nil, fmt.Errorf("request to Heighliner %s failed", path)
		}
		if archive && resp.StatusCode == http.StatusFound && redirects < 3 {
			_ = resp.Body.Close()
			location, err := resp.Location()
			if err != nil || location.Scheme != "https" || location.Hostname() == "" || location.User != nil {
				return nil, errors.New("invalid artifact redirect")
			}
			// New request with no inherited headers or cookies.
			req, err = http.NewRequestWithContext(b.ctx, http.MethodGet, location.String(), nil)
			if err != nil {
				return nil, errors.New("invalid artifact URL")
			}
			continue
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK && (method != http.MethodPost || resp.StatusCode != http.StatusNoContent) {
			return nil, fmt.Errorf("request to Heighliner %s returned HTTP %d", path, resp.StatusCode)
		}
		limit := 4 << 20
		if archive {
			limit = 64 << 10
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit+1)))
		if err != nil || len(data) > limit {
			return nil, errors.New("invalid or oversized Heighliner response")
		}
		return data, nil
	}
}
