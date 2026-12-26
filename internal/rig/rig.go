// Package rig builds Seki and runs nodes of it as programs of their own, for
// the benchmarks.
package rig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	"github.com/Siddhesh-source/seki/internal/service"
	seki "github.com/Siddhesh-source/seki/sdk/go"
	pb "github.com/Siddhesh-source/seki/sdk/go/sekiv1"
)

// Rig can start nodes.
type Rig struct {
	Redis   []string
	Cluster bool
	Control string                // DSN of the store of policies, instead of files
	Through func(node int) string // where a node finds Redis, if not at Redis

	folder, token string
	policies      []string
}

// New builds the program. The policies are one document for each namespace.
// Close removes what New has written.
func New(ctx context.Context, policies map[string]string) (*Rig, error) {
	folder, err := os.MkdirTemp("", "rig")
	if err != nil {
		return nil, err
	}
	token, hash := service.NewToken()
	r := &Rig{folder: folder, token: token}
	names, err := json.Marshal(slices.Sorted(maps.Keys(policies)))
	if err != nil {
		return nil, err
	}
	files := map[string]string{
		"key":          "only for measuring, not a secret!",
		"clients.json": fmt.Sprintf(`{"clients":[{"name":"rig","namespaces":%s,"tokens":[{"sha256":%q}]}]}`, names, hash),
	}
	for name, text := range policies {
		files[name+".json"] = text
		r.policies = append(r.policies, name+".json")
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(text), 0o600); err != nil {
			return nil, errors.Join(err, r.Close())
		}
	}
	build := exec.CommandContext(ctx, "go", "build", "-o", filepath.Join(folder, "seki"), "./cmd/seki")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		return nil, errors.Join(err, r.Close())
	}
	return r, nil
}

// Close removes the files.
func (r *Rig) Close() error { return os.RemoveAll(r.folder) }

// Nodes are running.
type Nodes struct {
	Admin   []string // host:port of their metrics
	Clients []pb.DecisionServiceClient
	token   string
	addr    string // of the first node
	start   func(node int) error
	running []*exec.Cmd
}

// Kill ends a node without a word.
func (n *Nodes) Kill(node int) error {
	err := n.running[node].Process.Kill()
	_ = n.running[node].Wait() // says that it was killed
	return err
}

// Start runs a node again that was killed.
func (n *Nodes) Start(node int) error { return n.start(node) }

// Freeze stops a node in the middle of whatever it does, until Thaw.
func (n *Nodes) Freeze(node int) error { return n.running[node].Process.Signal(syscall.SIGSTOP) }

// Thaw lets it go on. It does not know that time has passed.
func (n *Nodes) Thaw(node int) error { return n.running[node].Process.Signal(syscall.SIGCONT) }

// connections to each node.
const connections = 4

// Client returns the client for request i: nodes and connections take turns.
func (n *Nodes) Client(i int) pb.DecisionServiceClient {
	nodes := len(n.Admin)
	return n.Clients[i%nodes*connections+i/nodes%connections]
}

// SDK returns a client of sdk/go for the first node. Its fallback refuses.
func (n *Nodes) SDK() (*seki.Client, error) {
	return seki.New(seki.Options{Address: n.addr, Token: n.token, Plaintext: true, Fallback: seki.Closed(), Timeout: time.Second})
}

// Sign adds the credential.
func (n *Nodes) Sign(ctx context.Context) context.Context {
	return metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+n.token)
}

// With starts n nodes, and stops them after f.
func (r *Rig) With(ctx context.Context, n, cores int, f func(*Nodes) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	all := &Nodes{token: r.token, running: make([]*exec.Cmd, n)}
	defer func() {
		for _, c := range all.running {
			if c != nil {
				_ = c.Process.Signal(syscall.SIGTERM) // it may be gone already
				_ = c.Wait()
			}
		}
	}()
	all.start = func(i int) error {
		c := exec.CommandContext(ctx, filepath.Join(r.folder, "seki"), "-config", filepath.Join(r.folder, fmt.Sprintf("node%d.json", i)))
		c.Stderr = os.Stderr
		c.Env = append(os.Environ(), fmt.Sprintf("GOMAXPROCS=%d", cores))
		if err := c.Start(); err != nil {
			return err
		}
		all.running[i] = c
		return listening(ctx, fmt.Sprintf("127.0.0.1:%d", 18081+i))
	}
	for i := range n {
		redis := r.Redis
		if r.Through != nil {
			redis = []string{r.Through(i)}
		}
		addr, admin := fmt.Sprintf("127.0.0.1:%d", 18081+i), fmt.Sprintf("127.0.0.1:%d", 18091+i)
		settings := map[string]any{
			"listen":    map[string]string{"rest": "127.0.0.1:0", "grpc": addr, "admin": admin},
			"plaintext": true, "redis": map[string]any{"addresses": redis, "cluster": r.Cluster, "pool": 64},
			"key_secret_file": "key", "clients": "clients.json", "drain": "0s"}
		if r.Control == "" {
			settings["policies"] = r.policies
		} else {
			if err := os.WriteFile(filepath.Join(r.folder, "control.dsn"), []byte(r.Control), 0o600); err != nil {
				return err
			}
			name := fmt.Sprint("node", i)
			settings["control"] = map[string]string{"dsn_file": "control.dsn", "snapshots": name, "name": name}
		}
		config, err := json.Marshal(settings)
		if err != nil {
			return err
		}
		path := filepath.Join(r.folder, fmt.Sprintf("node%d.json", i))
		if err := os.WriteFile(path, config, 0o600); err != nil {
			return err
		}
		if err := all.start(i); err != nil {
			return err
		}
		if i == 0 {
			all.addr = addr
		}
		all.Admin = append(all.Admin, admin)
		for range connections {
			conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
			if err != nil {
				return err
			}
			defer conn.Close()
			all.Clients = append(all.Clients, pb.NewDecisionServiceClient(conn))
		}
	}
	return f(all)
}

func listening(ctx context.Context, addr string) error {
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		c, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", addr)
		if err == nil {
			return c.Close()
		}
	}
	return errors.New(addr + ": nobody listens")
}
