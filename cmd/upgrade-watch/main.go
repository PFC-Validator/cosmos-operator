// Command upgrade-watch runs one poll. A scheduler provides serialization and retries.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/bryanlabs/cosmos-operator/internal/upgrades/build"
	"github.com/bryanlabs/cosmos-operator/internal/upgrades/watch"
)

type config struct {
	Chain, ChainID, Node, Manifest, REST, RPC, BuilderSHA string
	DelaySeconds                                          uint64
	Releases                                              []release
}

type release struct {
	Plan, Tag, Commit  string
	Height, ProposalID uint64
}

var (
	sha          = regexp.MustCompile("^[0-9a-f]{40}$")
	tagPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	chainPattern = regexp.MustCompile(`^[a-z0-9]+([_-][a-z0-9]+)*$`)
	safeName     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,95}$`)
)

func readConfig(r io.Reader) (config, error) {
	var c config
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return c, err
	}
	if d.Decode(new(any)) != io.EOF {
		return c, errors.New("expected one configuration")
	}
	if c.Chain == "" && c.ChainID == "cosmoshub-4" {
		c.Chain = "gaia" // Preserve existing Cosmos Hub configurations.
	}
	if !chainPattern.MatchString(c.Chain) || !safeName.MatchString(c.ChainID) || !safeName.MatchString(c.Node) || !sha.MatchString(c.BuilderSHA) || c.DelaySeconds > 86400 {
		return c, errors.New("expected catalog chain, chain ID, node name, pinned builder SHA and delay <= 1 day")
	}
	for _, s := range []string{c.REST, c.RPC} {
		u, err := url.Parse(s)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return c, errors.New("expected trusted HTTPS node origins")
		}
	}
	if path.Clean(c.Manifest) != c.Manifest || !strings.HasSuffix(c.Manifest, ".yaml") {
		return c, errors.New("invalid manifest path")
	}
	for _, part := range strings.Split(c.Manifest, "/") {
		if !safeName.MatchString(part) {
			return c, errors.New("invalid manifest path component")
		}
	}
	seen := map[uint64]bool{}
	for _, r := range c.Releases {
		if !safeName.MatchString(r.Plan) || !sha.MatchString(r.Commit) || !tagPattern.MatchString(r.Tag) || r.Height == 0 || seen[r.Height] {
			return c, errors.New("invalid release mapping or duplicate height")
		}
		seen[r.Height] = true
	}
	return c, nil
}

type runner struct {
	cfg     config
	observe func(context.Context) (watch.Observation, error)
	ensure  func(context.Context, release) (string, error)
	repo    *repository // nil for read-only polls
}

func (r runner) poll(ctx context.Context) error {
	obs, err := r.observe(ctx)
	if err != nil {
		return err
	}
	log.Printf("%s at %d (%s)", r.cfg.ChainID, obs.Height, obs.BlockTime.UTC())
	if err := fresh(obs); err != nil {
		return err
	}
	for _, p := range obs.Voting {
		log.Printf("voting proposal %s plan %q height %d", p.ProposalID, p.Name, p.Height)
	}
	var approved *release
	if p := obs.Plan; p != nil {
		log.Printf("scheduled plan %q height %d", p.Name, p.Height)
		if p.Height <= obs.Height {
			return errors.New("scheduled height already reached, inspect chain manually")
		}
		approved = r.mapping(*p)
	}
	if r.repo != nil {
		if err := r.repo.retire(ctx, r.cfg, obs.Plan, approved); err != nil {
			return err
		}
	}
	var errs []error
	if obs.Plan != nil && approved == nil {
		errs = append(errs, errors.New("scheduled plan needs a reviewed release mapping"))
	}
	if approved != nil && r.repo != nil {
		if err := r.schedule(ctx, *approved); err != nil {
			errs = append(errs, err)
		}
	}
	for _, p := range obs.Voting {
		m := r.mapping(p)
		if m == nil || m.ProposalID == 0 || fmt.Sprint(m.ProposalID) != p.ProposalID || p.Height <= obs.Height || m == approved {
			continue
		}
		if r.repo != nil {
			if _, err := r.ensure(ctx, *m); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (r runner) mapping(p watch.Plan) *release {
	for i := range r.cfg.Releases {
		m := &r.cfg.Releases[i]
		if m.Plan == p.Name && m.Height == p.Height {
			return m
		}
	}
	return nil
}

func fresh(obs watch.Observation) error {
	if age := time.Since(obs.BlockTime); age > 5*time.Minute || age < -time.Minute {
		return errors.New("node clock or block time outside freshness window")
	}
	return nil
}

func (r runner) schedule(ctx context.Context, m release) error {
	image, err := r.ensure(ctx, m)
	if err != nil {
		return err
	}
	if image == "" {
		log.Print("waiting for Heighliner build")
		return nil
	}
	// Never submit a PR based only on the observation made before contacting the builder.
	obs, err := r.observe(ctx)
	if err != nil {
		return err
	}
	if err := fresh(obs); err != nil {
		return err
	}
	if obs.Plan == nil || obs.Plan.Height != m.Height || obs.Plan.Name != m.Plan || m.Height <= obs.Height {
		return errors.New("plan changed or height reached during poll")
	}
	return r.repo.propose(ctx, r.cfg, m, image, obs)
}

func run() error {
	file := flag.String("config", "upgrade-watch.json", "reviewed chain configuration")
	apply := flag.Bool("apply", false, "allow Heighliner dispatch and GitOps pull requests")
	flag.Parse()
	data, err := os.Open(*file)
	if err != nil {
		return err
	}
	defer data.Close()
	c, err := readConfig(data)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 30 * time.Second}
	r := runner{cfg: c, observe: func(ctx context.Context) (watch.Observation, error) {
		return watch.Observe(ctx, client, c.REST, c.RPC, c.ChainID)
	}}
	if *apply {
		token := os.Getenv("HEIGHLINER_TOKEN")
		repo := os.Getenv("GITHUB_REPOSITORY")
		gitToken := os.Getenv("GITOPS_TOKEN")
		login := os.Getenv("GITOPS_BOT")
		if token == "" || gitToken == "" || token == gitToken || !regexp.MustCompile(`^PFC-Validator/[A-Za-z0-9_-]+$`).MatchString(repo) || !regexp.MustCompile(`^[A-Za-z0-9-]+\[bot\]$`).MatchString(login) {
			return errors.New("apply requires separate HEIGHLINER_TOKEN and GITOPS_TOKEN, GITOPS_BOT and GITHUB_REPOSITORY")
		}
		r.repo = &repository{client: client, name: repo, token: gitToken, bot: login}
		r.ensure = func(ctx context.Context, m release) (string, error) {
			return build.Ensure(ctx, client, token, c.BuilderSHA, c.Chain, m.Tag, m.Commit)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	return r.poll(ctx)
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
