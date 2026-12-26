package node_test

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/Siddhesh-source/seki/internal/testenv"
	pb "github.com/Siddhesh-source/seki/sdk/go/sekiv1"
)

type held struct {
	Acquired  bool   `json:"acquired"`
	ID        string `json:"lease_id"`
	Number    int64  `json:"fencing_number"`
	Ends      int64  `json:"ends_after_ms"`
	Remaining int64  `json:"remaining"`
	Retry     int64  `json:"retry_after_ms"`
}

// REST and gRPC see the same places, and nobody gets into those of others.
func TestPlaces(t *testing.T) {
	b := testenv.Redis(t)
	s := prepare(t, b.Addr)
	for _, name := range []string{"shop", "vault"} {
		s.write(name+".json", []byte(`{"namespace":"`+name+`","policies":[],"places":[{"id":"exports","match":{"tenant":"*"},"limit":2,"time":"1s"}]}`))
	}
	shop, token := client("shop", "shop")
	vault, stranger := client("vault", "vault")
	s.json("clients.json", object{"clients": []object{shop, vault}})
	s.config["redis"].(object)["timeout"] = "100ms"
	n := s.running()
	web := overREST(t, n, nil)
	web.check = follows(t, "openapi.yaml")
	conn, err := grpc.NewClient(n.GRPC, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	rpc := pb.NewLeaseServiceClient(conn)

	ask := object{"policy_id": "exports", "descriptors": object{"tenant": "a"}}
	rest := func(method, path, token string, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, web.base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := web.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		got, _ := io.ReadAll(resp.Body)
		web.check(req, []byte(body), resp.StatusCode, resp.Header, bytes.Clone(got))
		return resp.StatusCode, string(got)
	}

	var first held
	if bad, err := web.post(t.Context(), "/v1/leases", token, ask, &first); err != nil || bad.Error != "" || !first.Acquired || first.Remaining != 1 || first.Ends != 1000 {
		t.Fatalf("got %+v %+v %v", first, bad, err)
	}
	second, err := rpc.AcquireLease(bearing(t.Context(), token), &pb.AcquireLeaseRequest{PolicyId: "exports", Descriptors: map[string]string{"tenant": "a"}})
	if err != nil || !second.Acquired || second.FencingNumber <= first.Number {
		t.Fatalf("got %+v %v", second, err)
	}
	var third held
	if bad, err := web.post(t.Context(), "/v1/leases", token, ask, &third); err != nil || bad.Error != "" || third.Acquired || third.Retry < 1 || third.Retry > 1000 {
		t.Errorf("a third place: %+v %+v %v", third, bad, err)
	}

	if code, _ := rest("DELETE", "/v1/leases/"+first.ID, stranger, ""); code != http.StatusBadRequest {
		t.Errorf("another namespace frees the place: %d", code)
	}
	if code, text := rest("POST", "/v1/leases/"+second.LeaseId+":renew", token, ""); code != http.StatusOK {
		t.Errorf("not renewed: %s", text)
	}
	for range 2 {
		if code, _ := rest("DELETE", "/v1/leases/"+first.ID, token, ""); code != http.StatusNoContent {
			t.Errorf("not freed: %d", code)
		}
	}
	if _, err := rpc.ReleaseLease(bearing(t.Context(), token), &pb.ReleaseLeaseRequest{LeaseId: second.LeaseId}); err != nil {
		t.Error(err)
	}
	if code, text := rest("POST", "/v1/leases/"+first.ID+":renew", token, ""); code != http.StatusNotFound || !strings.Contains(text, "LEASE_OVER") {
		t.Errorf("renewed after it was freed: %d %s", code, text)
	}
	if _, err := rpc.RenewLease(bearing(t.Context(), token), &pb.RenewLeaseRequest{LeaseId: second.LeaseId}); err == nil {
		t.Error("renewed after it was freed")
	} else if got, _ := failure(err); got.Error != "LEASE_OVER" {
		t.Errorf("got %v", err)
	}
	// Many holders are late. That must not look like a Redis that is away.
	for i, start := 0, time.Now(); i < 30 || time.Since(start) < 150*time.Millisecond; i++ {
		if code, text := rest("POST", "/v1/leases/"+first.ID+":renew", token, ""); code != http.StatusNotFound {
			t.Fatalf("renewal %d: %d %s", i, code, text)
		}
	}

	b.Freeze(t)
	start := time.Now()
	if bad, err := web.post(t.Context(), "/v1/leases", token, ask, &third); err != nil || bad.Error != "UNAVAILABLE" || time.Since(start) > time.Second {
		t.Errorf("without Redis: %+v %v", bad, err)
	}
	b.Thaw(t)
}
