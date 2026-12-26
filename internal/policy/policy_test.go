package policy

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	secret  = []byte("0123456789abcdef0123456789abcdef")
	cluster = Backend{Profiles: []Profile{Standard, Strict, Leased}, OnePartition: true}
	single  = Backend{Profiles: []Profile{Standard}}
)

const common = `"profile":"standard","accounting":"atomic","on_failure":{"mode":"closed"}`

func gcra(n int) string {
	return fmt.Sprintf(`"algorithm":{"type":"gcra","limit":%d,"window":"1m","burst":%d}`, n, n)
}

func compile(t *testing.T, text string, b Backend) (*Compiled, []Problem) {
	t.Helper()
	s, err := Parse(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	return Compile(s, b, secret)
}

func set(policies ...string) string {
	return `{"namespace":"shop","descriptors":{"ip":{"type":"address"}},"policies":[` + strings.Join(policies, ",") + `]}`
}

func mustCompile(t *testing.T, policies ...string) *Compiled {
	t.Helper()
	c, problems := compile(t, set(policies...), single)
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	return c
}

func match(t *testing.T, c *Compiled, credential string, d map[string]string) []Applied {
	t.Helper()
	a, err := c.Match(d, credential)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestMostSpecificRuleWins(t *testing.T) {
	c := mustCompile(t, `{"id":"p","match":{"user":"*"},`+gcra(1)+`,`+common+`,"rules":[
		{"name":"pair","match":{"endpoint":"*"},`+gcra(2)+`},
		{"name":"login","match":{"endpoint":"login"},`+gcra(3)+`},
		{"name":"boss","match":{"user":"boss"},`+gcra(4)+`},
		{"name":"boss-login","match":{"user":"boss","endpoint":"login"},`+gcra(5)+`},
		{"name":"robot","credential":"robot","exempt":true}]}`)
	for _, w := range []struct {
		credential, user, endpoint, want string
		count                            int64
	}{
		{"", "ann", "", "", 1},
		{"", "ann", "list", "pair", 2},
		{"", "ann", "login", "login", 3},
		{"", "boss", "", "boss", 4},
		{"", "boss", "login", "boss-login", 5},
		{"robot", "boss", "login", "robot", 0},
		{"other", "ann", "", "", 1},
	} {
		d := map[string]string{"user": w.user}
		if w.endpoint != "" {
			d["endpoint"] = w.endpoint
		}
		a := match(t, c, w.credential, d)
		if len(a) != 1 || a[0].Rule != w.want || a[0].Limit.Count != w.count || a[0].Exempt != (w.want == "robot") {
			t.Errorf("%+v: got %+v", w, a)
		}
	}
	if a := match(t, c, "robot", map[string]string{"endpoint": "login"}); len(a) != 0 {
		t.Errorf("a missing descriptor: %+v", a)
	}
}

func TestSeveralPolicies(t *testing.T) {
	c := mustCompile(t,
		`{"id":"everyone","match":{},`+gcra(9)+`,`+common+`}`,
		`{"id":"tenant","match":{"tenant":"*"},"partition":"tenant",`+gcra(8)+`,`+common+`}`,
		`{"id":"tenant-day","match":{"tenant":"*"},"partition":"tenant","algorithm":{"type":"fixed_window","limit":7,"calendar":"day","zone":"Asia/Kolkata"},`+common+`}`,
		`{"id":"key","match":{"api_key":"*"},"required":false,`+gcra(6)+`,`+common+`}`)
	a := match(t, c, "", map[string]string{"tenant": "t1", "extra": "x"})
	var ids []string
	for _, x := range a {
		ids = append(ids, x.Policy.ID)
	}
	if !slices.Equal(ids, []string{"everyone", "tenant", "tenant-day"}) {
		t.Errorf("got %v", ids)
	}
	tag := func(k string) string { return k[strings.Index(k, "{"):strings.Index(k, "}")] }
	if tag(a[1].Key) != tag(a[2].Key) || tag(a[0].Key) == tag(a[1].Key) || a[1].Key == a[2].Key {
		t.Errorf("keys %+v", a)
	}
	b := match(t, c, "", map[string]string{"tenant": "t2"})
	if b[0].Key != a[0].Key || b[1].Key == a[1].Key {
		t.Error("a limit for everyone has one key, a limit for tenants one for each")
	}
	for _, x := range a {
		if strings.Contains(x.Key, "t1") || strings.Contains(x.Key, "tenant") {
			t.Errorf("the key %q shows a descriptor", x.Key)
		}
	}
}

func TestAddresses(t *testing.T) {
	c := mustCompile(t, `{"id":"ip","match":{"ip":"*"},`+gcra(1)+`,`+common+`}`)
	key := func(ip string) string { return match(t, c, "", map[string]string{"ip": ip})[0].Key }
	for _, same := range [][2]string{
		{"192.0.2.1", "::ffff:192.0.2.1"}, {"2001:db8::1", "2001:0db8:0:0:0:0:0:1"},
		{"2001:db8::1", "2001:db8::ffff:0:0:2"}, {"2001:DB8::1", "2001:db8::1"},
	} {
		if key(same[0]) != key(same[1]) {
			t.Errorf("%s and %s count apart", same[0], same[1])
		}
	}
	for _, other := range [][2]string{{"192.0.2.1", "192.0.2.2"}, {"2001:db8::1", "2001:db8:0:1::1"}} {
		if key(other[0]) == key(other[1]) {
			t.Errorf("%s and %s count together", other[0], other[1])
		}
	}
	for _, bad := range []string{"192.0.2.01", "192.0.2", "fe80::1%eth0", "192.0.2.1:80", " 192.0.2.1", "localhost"} {
		if _, err := c.Match(map[string]string{"ip": bad}, ""); !errors.Is(err, ErrInvalid) || strings.Contains(fmt.Sprint(err), bad) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestBadRequests(t *testing.T) {
	c := mustCompile(t, `{"id":"p","match":{"user":"*"},"required":true,`+gcra(1)+`,`+common+`}`)
	many := map[string]string{"user": "u"}
	for i := range MaxDescriptors {
		many[fmt.Sprint(i)] = "x"
	}
	for name, d := range map[string]map[string]string{
		"required": {"tenant": "t"}, "empty value": {"user": ""}, "empty name": {"user": "u", "": "x"},
		"long value": {"user": strings.Repeat("x", MaxValue+1)}, "long name": {"user": "u", strings.Repeat("x", MaxName+1): "x"},
		"not text": {"user": "\xff"}, "too many": many,
	} {
		if a, err := c.Match(d, ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, %v", name, a, err)
		}
	}
	delete(many, "0")
	match(t, c, "", many)
	match(t, c, "", map[string]string{"user": strings.Repeat("x", MaxValue), strings.Repeat("x", MaxName): "x"})

	var policies []string
	for i := range MaxMatching + 1 {
		policies = append(policies, fmt.Sprintf(`{"id":"p%d","match":{"n%d":"*"},%s,%s}`, i, i%MaxMatching, gcra(1), common))
	}
	c = mustCompile(t, policies...)
	all := map[string]string{}
	for i := range MaxMatching {
		all[fmt.Sprint("n", i)] = "x"
	}
	if _, err := c.Match(all, ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("%d policies: %v", len(policies), err)
	}
	delete(all, "n1")
	if a := match(t, c, "", all); len(a) != MaxMatching {
		t.Errorf("%d policies match", len(a))
	}
}

// Every combination that docs/CONSISTENCY.md rules out, with its reason.
func TestImpossiblePolicies(t *testing.T) {
	p := func(id, match, rest string) string { return `{"id":"` + id + `","match":` + match + `,` + rest + `}` }
	const user, both = `{"user":"*"}`, `{"user":"*","tenant":"*"}`
	strict := `"profile":"strict","accounting":"atomic","on_failure":{"mode":"closed"}`
	compensated := `"profile":"standard","accounting":"compensated","on_failure":{"mode":"closed"}`
	for name, c := range map[string]struct {
		backend  Backend
		policies []string
		want     string // empty if it is possible
	}{
		"good":                       {cluster, []string{p("a", user, gcra(1)+","+common)}, ""},
		"strict without its backend": {single, []string{p("a", user, gcra(1)+","+strict)}, "PROFILE_UNAVAILABLE"},
		"strict and open":            {cluster, []string{p("a", user, gcra(1)+`,"profile":"strict","accounting":"atomic","on_failure":{"mode":"open"}`)}, "STRICT_NEEDS_CLOSED"},
		"strict and local":           {cluster, []string{p("a", user, gcra(1)+`,"profile":"strict","accounting":"atomic","on_failure":{"mode":"local","share":0.5}`)}, "STRICT_NEEDS_CLOSED"},
		"long strict log":            {cluster, []string{p("a", user, `"algorithm":{"type":"sliding_window_log","limit":1001,"window":"1m"},`+strict)}, "BAD_LIMIT"},
		"leased":                     {cluster, []string{p("a", user, gcra(1)+`,"profile":"leased","accounting":"compensated","on_failure":{"mode":"open"}`)}, ""},
		"leased and atomic":          {cluster, []string{p("a", user, gcra(1)+`,"profile":"leased","accounting":"atomic","on_failure":{"mode":"open"}`)}, "LEASED_NEEDS_COMPENSATED"},
		"leased sliding window":      {cluster, []string{p("a", user, `"algorithm":{"type":"sliding_window_counter","limit":10,"window":"1m"},"profile":"leased","accounting":"compensated","on_failure":{"mode":"open"}`)}, "LEASED_NEEDS_ANOTHER_ALGORITHM"},
		"atomic across slots":        {cluster, []string{p("a", `{}`, gcra(1)+","+common), p("b", user, `"partition":"user",`+gcra(1)+","+common)}, "ATOMIC_ACROSS_PARTITIONS"},
		"one of two is atomic":       {cluster, []string{p("a", `{}`, gcra(1)+","+compensated), p("b", user, `"partition":"user",`+gcra(1)+","+common)}, "ATOMIC_ACROSS_PARTITIONS"},
		"compensated across slots":   {cluster, []string{p("a", `{}`, gcra(1)+","+compensated), p("b", user, `"partition":"user",`+gcra(1)+","+compensated)}, ""},
		"atomic on a single redis":   {single, []string{p("a", `{}`, gcra(1)+","+common), p("b", user, `"partition":"user",`+gcra(1)+","+common)}, ""},
		"atomic in one slot":         {cluster, []string{p("a", user, `"partition":"user",`+gcra(1)+","+common), p("b", both, `"partition":"user",`+gcra(1)+","+common)}, ""},
		"slots that never meet":      {cluster, []string{p("a", `{"user":"x"}`, gcra(1)+","+common), p("b", `{"user":"y"}`, `"partition":"user",`+gcra(1)+","+common)}, ""},
		"atomic across backends":     {cluster, []string{p("a", user, gcra(1)+","+common), p("b", user, gcra(1)+","+strict)}, "ATOMIC_ACROSS_BACKENDS"},
		"free exemption":             {single, []string{p("a", user, gcra(1)+","+common+`,"rules":[{"name":"x","match":{"user":"u"},"exempt":true}]`)}, "EXEMPTION_NEEDS_CREDENTIAL"},
		"tie":                        {single, []string{p("a", both, gcra(1)+","+common+`,"rules":[{"name":"x","match":{"user":"u"},`+gcra(2)+`},{"name":"y","match":{"tenant":"t"},`+gcra(3)+`}]`)}, "TIE"},
		"no tie":                     {single, []string{p("a", both, gcra(1)+","+common+`,"rules":[{"name":"x","match":{"user":"u"},`+gcra(2)+`},{"name":"y","match":{"user":"v"},`+gcra(3)+`}]`)}, ""},
		"rule without effect":        {single, []string{p("a", user, gcra(1)+","+common+`,"rules":[{"name":"x",`+gcra(2)+`}]`)}, "TIE"},
		"rule against its policy":    {single, []string{p("a", `{"user":"u"}`, gcra(1)+","+common+`,"rules":[{"name":"x","match":{"user":"v"},`+gcra(2)+`}]`)}, "BAD_MATCH"},
		"same id":                    {single, []string{p("a", user, gcra(1)+","+common), p("a", user, gcra(1)+","+common)}, "DUPLICATE"},
		"foreign partition":          {single, []string{p("a", user, `"partition":"tenant",`+gcra(1)+","+common)}, "BAD_PARTITION"},
		"impossible numbers":         {single, []string{p("a", user, `"algorithm":{"type":"gcra","limit":0,"window":"1m","burst":1},`+common)}, "BAD_LIMIT"},
		"zone of the machine":        {single, []string{p("a", user, `"algorithm":{"type":"fixed_window","limit":1,"calendar":"day","zone":"Local"},`+common)}, "BAD_LIMIT"},
		"bad address":                {single, []string{p("a", `{"ip":"1.2.3"}`, gcra(1)+","+common)}, "BAD_MATCH"},
		"share without local":        {single, []string{p("a", user, gcra(1)+`,"profile":"standard","accounting":"atomic","on_failure":{"mode":"open","share":0.5}`)}, "BAD_VALUE"},
		"unknown profile":            {single, []string{p("a", user, gcra(1)+`,"profile":"best","accounting":"atomic","on_failure":{"mode":"open"}`)}, "BAD_VALUE"},
	} {
		_, problems := compile(t, set(c.policies...), c.backend)
		codes := map[string]bool{}
		for _, x := range problems {
			codes[x.Code] = true
		}
		if c.want == "" && len(problems) > 0 || c.want != "" && !maps.Equal(codes, map[string]bool{c.want: true}) {
			t.Errorf("%s: got %v, want %q", name, problems, c.want)
		}
	}
	s, _ := Parse(strings.NewReader(set()))
	if _, problems := Compile(s, single, secret[:31]); len(problems) != 1 {
		t.Errorf("a short secret: %v", problems)
	}
}

func TestParseIsStrict(t *testing.T) {
	for _, bad := range []string{
		`{"namespace":"n","policies":[{"id":"a","limmit":1}]}`, `{"namespace":"n","policies":[]} {}`, ``, `[]`,
		`{"namespace":"n","policies":[{"algorithm":{"window":60}}]}`, `{"namespace":"n","policies":[{"algorithm":{"window":"1ns"}}]}`,
		strings.Repeat(" ", MaxDocument+1),
	} {
		if s, err := Parse(strings.NewReader(bad)); err == nil {
			t.Errorf("%.60q was read as %+v", bad, s)
		}
	}
}

// No two sets of descriptors share a key, except where addresses are the same.
func FuzzKeysDiffer(f *testing.F) {
	f.Add("a:b", "c", "a", "b:c")
	f.Add("a", "", "", "a")
	f.Add("\x01a", "b", "a", "\x01b")
	f.Fuzz(func(t *testing.T, a1, a2, b1, b2 string) {
		if (a1 == b1 && a2 == b2) != (string(encode([]string{a1, a2})) == string(encode([]string{b1, b2}))) {
			t.Errorf("%q %q and %q %q", a1, a2, b1, b2)
		}
		if string(encode([]string{a1 + a2})) == string(encode([]string{a1, a2})) {
			t.Errorf("one part equals two: %q %q", a1, a2)
		}
		c := fuzzed
		x, errX := c.Match(map[string]string{"x": a1, "y": a2}, "")
		y, errY := c.Match(map[string]string{"x": b1, "y": b2}, "")
		if errX == nil && errY == nil && (x[0].Key == y[0].Key) != (a1 == b1 && a2 == b2) {
			t.Errorf("keys of %q %q and %q %q: %s, %s", a1, a2, b1, b2, x[0].Key, y[0].Key)
		}
	})
}

var fuzzed = func() *Compiled {
	s, err := Parse(strings.NewReader(set(`{"id":"p","match":{"x":"*","y":"*"},` + gcra(1) + `,` + common + `}`)))
	if err != nil {
		panic(err)
	}
	c, problems := Compile(s, single, secret)
	if len(problems) > 0 {
		panic(problems)
	}
	return c
}()

// A share is right within one point over 100,000 callers.
func TestCohort(t *testing.T) {
	c := &Compiled{set: Set{Namespace: "shop"}, hash: []byte("0123456789abcdef0123456789abcdef")}
	const callers = 100_000
	in, both := 0, 0
	for i := range callers {
		first, _ := c.Cohort("user", strconv.Itoa(i), 7)
		second, _ := c.Cohort("user", strconv.Itoa(i), 8)
		if first < 1000 {
			in++
			if second < 1000 {
				both++
			}
		}
	}
	if share := float64(in) / callers; share < .09 || share > .11 {
		t.Errorf("a share of 10%% holds %.1f%%", 100*share)
	}
	if both > in/5 {
		t.Errorf("%d of %d callers are in the next canary as well", both, in)
	}
	if _, ok := c.Cohort("user", "", 7); ok {
		t.Error("a request without the descriptor has a place")
	}
}
