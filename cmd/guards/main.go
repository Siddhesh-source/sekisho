// Command guards checks the tests. It takes away one safety rule at a time and
// expects the named test to fail. A test that still passes proves nothing.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// guard is one rule: what it is, how to take it away, and who must notice.
type guard struct {
	rule     string
	file     string
	old, new string
	test     string // in the package of the file, unless in is set
	in       string // another package
}

func main() {
	only := flag.String("only", "", "check only rules that contain this text")
	part := flag.Int("part", 0, "check only this part, from 0")
	parts := flag.Int("of", 1, "number of parts")
	look := flag.Bool("look", false, "only check that every rule is still where its guard expects it")
	flag.Parse()
	var chosen []guard
	for i, g := range guards {
		if strings.Contains(g.rule, *only) && i%*parts == *part {
			chosen = append(chosen, g)
		}
	}
	problems := make([]string, len(chosen))
	slots := make(chan struct{}, max(1, runtime.NumCPU()/4))
	var wg sync.WaitGroup
	for i, g := range chosen {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			do := check
			if *look {
				do = find
			}
			if err := do(g); err != nil {
				problems[i] = err.Error()
			}
		})
	}
	wg.Wait()
	failed := len(chosen) == 0
	for i, g := range chosen {
		if problems[i] == "" && *look {
			continue
		}
		if problems[i] == "" {
			fmt.Println("noticed   ", g.rule)
			continue
		}
		failed = true
		fmt.Printf("NOT PROVEN %s\n           %s\n", g.rule, problems[i])
	}
	if failed {
		os.Exit(1)
	}
}

// find reports a guard whose rule was moved or written in another way.
func find(g guard) error {
	source, err := os.ReadFile(filepath.FromSlash(g.file))
	if err != nil {
		return err
	}
	if n := strings.Count(string(source), g.old); n != 1 {
		return fmt.Errorf("the rule was found %d times in %s, not once", n, g.file)
	}
	return nil
}

func check(g guard) error {
	if err := find(g); err != nil {
		return err
	}
	source, err := os.ReadFile(filepath.FromSlash(g.file))
	if err != nil {
		return err
	}
	if err := intact(g); err != nil {
		return err
	}

	dir, err := os.MkdirTemp("", "guard")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	changed := filepath.Join(dir, "changed")
	if err := os.WriteFile(changed, []byte(strings.Replace(string(source), g.old, g.new, 1)), 0o600); err != nil {
		return err
	}
	original, err := filepath.Abs(filepath.FromSlash(g.file))
	if err != nil {
		return err
	}
	// The compiler reads the changed file in place of the original, which
	// stays untouched.
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {original: changed}})
	if err != nil {
		return err
	}
	list := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(list, overlay, 0o600); err != nil {
		return err
	}
	out, err := run(g, list)
	if err == nil {
		return errors.New(g.test + " still passes without the rule")
	}
	// A build that fails is no proof.
	if !strings.Contains(out, "--- FAIL: "+g.test) && !strings.Contains(out, "panic: test timed out") {
		return fmt.Errorf("%s did not fail by itself:\n%s", g.test, out)
	}
	return nil
}

// baselines holds one run of each test with all rules in place.
var baselines sync.Map

func intact(g guard) error {
	once, _ := baselines.LoadOrStore(g.where()+" "+g.test, sync.OnceValue(func() error {
		if out, err := run(g, ""); err != nil || !strings.Contains(out, "--- PASS: "+g.test) {
			return fmt.Errorf("%s does not pass with the rule in place:\n%s", g.test, out)
		}
		return nil
	}))
	return once.(func() error)()
}

func (g guard) where() string {
	if g.in != "" {
		return g.in
	}
	return "./" + strings.TrimSuffix(filepath.ToSlash(filepath.Dir(g.file)), "/lua")
}

func run(g guard, overlay string) (string, error) {
	args := []string{"test", "-count=1", "-v", "-timeout=90s", "-run", "^" + strings.ReplaceAll(g.test, "/", "$/^") + "$"}
	if overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	out, err := exec.Command("go", append(args, g.where())...).CombinedOutput()
	return string(out), err
}
