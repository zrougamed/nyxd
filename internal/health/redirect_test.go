package health

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// An HTTP healthcheck must not follow a redirect: the probe runs in the
// daemon's network namespace, so a workload that answers the check with a
// redirect could otherwise aim it at a host-local or link-local address.
func TestHTTPProbeDoesNotFollowRedirect(t *testing.T) {
	var reached bool
	internal := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		reached = true
	}))
	defer internal.Close()

	container := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internal.URL+"/admin", http.StatusFound)
	}))
	defer container.Close()

	err := Probe(context.Background(), Config{Type: TypeHTTP, URL: container.URL}, "c", "", "")
	if err == nil {
		t.Error("probe followed the redirect and reported healthy")
	}
	if reached {
		t.Error("probe reached the redirect target")
	}
}
