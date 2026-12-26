package policy

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestPlaces(t *testing.T) {
	compile := func(namespace, places string, b Backend) (*Compiled, []Problem) {
		t.Helper()
		s, err := Parse(strings.NewReader(`{"namespace":"` + namespace + `","policies":[],"places":[` + places + `]}`))
		if err != nil {
			t.Fatal(err)
		}
		return Compile(s, b, []byte(strings.Repeat("s", 32)))
	}
	redis := Backend{Profiles: []Profile{Standard}, Places: true}
	const good = `{"id":"exports","match":{"tenant":"*","kind":"pdf"},"partition":"tenant","limit":5,"time":"30s"}`
	for text, want := range map[string]string{
		good:              "",
		good + "," + good: "DUPLICATE",
		`{"id":"a","match":{},"limit":0,"time":"30s"}`:                 "BAD_LIMIT",
		`{"id":"a","match":{},"limit":5,"time":"999ms"}`:               "BAD_LIMIT",
		`{"id":"a","match":{},"partition":"x","limit":5,"time":"30s"}`: "BAD_PARTITION",
		`{"id":"A","match":{},"limit":5,"time":"30s"}`:                 "BAD_NAME",
	} {
		_, got := compile("shop", text, redis)
		if want == "" && len(got) > 0 || want != "" && (len(got) != 1 || got[0].Code != want) {
			t.Errorf("%s: got %v, want %q", text, got, want)
		}
	}
	if _, got := compile("shop", good, Backend{Profiles: []Profile{Strict}}); len(got) != 1 || got[0].Code != "PLACES_UNAVAILABLE" {
		t.Errorf("without Redis: got %v", got)
	}

	c, _ := compile("shop", good, redis)
	ask := func(tenant, kind string) (Place, error) {
		return c.NewPlace("exports", map[string]string{"tenant": tenant, "kind": kind, "other": "x"})
	}
	a, err := ask("a", "pdf")
	if err != nil || a.Limit != 5 || a.Time != 30*time.Second {
		t.Fatalf("got %+v %v", a, err)
	}
	same, _ := ask("a", "pdf")
	other, _ := ask("b", "pdf")
	if same.Key != a.Key || same.Name == a.Name || other.Key == a.Key {
		t.Errorf("keys and names: %+v %+v %+v", a, same, other)
	}
	if _, err := ask("a", "csv"); !errors.Is(err, ErrInvalid) {
		t.Errorf("another value: got %v", err)
	}
	if _, err := ask("", "pdf"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a missing value: got %v", err)
	}
	if got, err := c.OldPlace(a.ID); err != nil || got != a {
		t.Errorf("read back: got %+v %v", got, err)
	}
	vault, _ := compile("vault", good, redis)
	if _, err := vault.OldPlace(a.ID); !errors.Is(err, ErrInvalid) {
		t.Error("the ID is good in another namespace")
	}
	for _, id := range []string{"", "~", "exports~~~", strings.Replace(a.ID, a.Name, same.Name, 1)} {
		if _, err := c.OldPlace(id); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q is accepted", id)
		}
	}
	gone, _ := compile("shop", "", redis)
	if got, err := gone.OldPlace(a.ID); err != nil || got.Key != a.Key || got.Time != 0 {
		t.Errorf("after the policy is gone: got %+v %v", got, err)
	}
}
