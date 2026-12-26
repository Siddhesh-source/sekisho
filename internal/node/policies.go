package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Siddhesh-source/seki/internal/control"
	"github.com/Siddhesh-source/seki/internal/decision"
	"github.com/Siddhesh-source/seki/internal/policy"
	"github.com/Siddhesh-source/seki/internal/resilience"
	"github.com/Siddhesh-source/seki/internal/service"
	"github.com/Siddhesh-source/seki/internal/storage"
)

// Install creates or upgrades the schemas that a configuration needs. Its
// logins have to own them; those of running nodes need less.
func Install(ctx context.Context, c *Config) error {
	if c.Postgres == nil && c.Control == nil {
		return errors.New("the configuration has neither postgres nor control")
	}
	if c.Postgres != nil {
		dsn, err := secret(c.Postgres.DSNFile)
		if err == nil {
			err = storage.InstallPostgres(ctx, dsn)
		}
		if err != nil {
			return err
		}
	}
	if c.Control == nil {
		return nil
	}
	dsn, err := secret(c.Control.DSNFile)
	if err != nil {
		return err
	}
	return control.Install(ctx, dsn)
}

// compile checks a document against the backends of this node. The keys of a
// shadow are apart from all others; 0 is no shadow.
func (n *Node) compile(document string, shadow int64) (namespace string, _ *decision.Engine, _ error) {
	set, err := policy.Parse(strings.NewReader(document))
	if err != nil {
		return "", nil, err
	}
	compiled, problems := policy.Compile(set, n.offers(), n.key)
	if len(problems) > 0 {
		return "", nil, fmt.Errorf("%v", problems)
	}
	if shadow != 0 {
		compiled = compiled.Shadow(shadow)
	}
	own := make([]storage.Backend, len(n.backends))
	for i, b := range n.backends {
		own[i] = resilience.Remember(n.gates[i].For(set.Namespace, b))
	}
	own = append(own, n.budgets.For(own[0]))
	return set.Namespace, decision.New(compiled, own...), nil
}

// files builds a release for each file of policies.
func (n *Node) files(paths []string) (map[string]*decision.Release, error) {
	releases := map[string]*decision.Release{}
	for _, path := range paths {
		text, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		namespace, e, err := n.compile(string(text), 0)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if releases[namespace] != nil {
			return nil, fmt.Errorf("%s: the namespace %s has two files", path, namespace)
		}
		releases[namespace] = &decision.Release{Engine: e}
	}
	return releases, nil
}

// follow puts the policies of the store into force, now and from now on.
func (n *Node) follow(ctx, work context.Context, c *Config, svc *service.Service) error {
	dsn, err := secret(c.Control.DSNFile)
	if err != nil {
		return err
	}
	if n.store, err = control.Open(work, dsn); err != nil {
		return err
	}
	if err := os.MkdirAll(c.Control.Snapshots, 0o700); err != nil {
		return err
	}
	running := map[string]*decision.Engine{} // by namespace, the active one
	var f *control.Follower
	f = &control.Follower{Store: n.store, Folder: c.Control.Snapshots, Name: c.Control.Name, Every: 2 * time.Second, Log: n.log,
		Prepare: func(s *control.Snapshot) (func(), error) {
			r, err := n.release(s, running[s.Namespace])
			if err != nil {
				return nil, err
			}
			r.Confirmed = func() time.Time { return f.Confirmed(s.Namespace) }
			return func() {
				running[s.Namespace] = r.Engine
				svc.SetRelease(s.Namespace, r)
			}, nil
		}}
	if err := f.Start(ctx); err != nil {
		return err
	}
	n.tel.PolicyAge(f.Oldest)
	go f.Run(work)
	return nil
}

func (n *Node) release(s *control.Snapshot, old *decision.Engine) (*decision.Release, error) {
	build := func(version int64, document string, shadow bool) (*decision.Engine, error) {
		own := int64(0)
		if shadow {
			own = version
		}
		namespace, e, err := n.compile(document, own)
		if err == nil && namespace != s.Namespace {
			err = fmt.Errorf("it is for the namespace %q", namespace)
		}
		if err != nil {
			return nil, fmt.Errorf("version %d: %w", version, err)
		}
		return e, nil
	}
	active, err := build(s.Active, s.ActiveDocument, false)
	if err != nil {
		return nil, err
	}
	if old != nil {
		active.Inherit(old)
	}
	r := &decision.Release{Version: s.Active, Engine: active}
	if s.Trial == 0 {
		return r, nil
	}
	trial, err := build(s.Trial, s.TrialDocument, s.Shadow)
	if err != nil {
		return nil, err
	}
	if !s.Shadow { // it counts for the same callers
		trial.Inherit(active)
	}
	r.Trial = &decision.Trial{Version: s.Trial, Engine: trial, Shadow: s.Shadow, By: s.By, Share: s.Share, Saw: n.tel.Shadow(s.Namespace)}
	return r, nil
}
