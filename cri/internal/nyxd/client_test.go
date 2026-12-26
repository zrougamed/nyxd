package nyxd

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func serve(t *testing.T, code int, body string) *Client {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	s := &httptest.Server{Listener: l, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	})}}
	s.Start()
	t.Cleanup(s.Close)
	return New(sock)
}

func TestImagesFromDaemonWithoutDetails(t *testing.T) {
	if _, err := serve(t, 200, `{"images":["a:1"]}`).Images(t.Context()); err == nil || !strings.Contains(err.Error(), "upgrade") {
		t.Errorf("old daemon: %v", err)
	}
	if got, err := serve(t, 200, `{"images":[]}`).Images(t.Context()); err != nil || len(got) != 0 {
		t.Errorf("empty store: %v %v", got, err)
	}
}

func TestErrors(t *testing.T) {
	_, err := serve(t, 500, strings.Repeat("x", 5000)).Info(t.Context())
	var de *Error
	if !errors.As(err, &de) || de.Code != 500 || len(de.Message) != 1024 || !strings.Contains(err.Error(), "HTTP 500") {
		t.Errorf("status error: %v", err)
	}
	if _, err := serve(t, 200, "{").Info(t.Context()); err == nil || !strings.Contains(err.Error(), "/v1/info") {
		t.Errorf("bad json: %v", err)
	}
	if _, err := serve(t, 200, `{"categories":[]}`).ImageBytes(t.Context()); err == nil {
		t.Error("missing category accepted")
	}
	if _, err := New(filepath.Join(t.TempDir(), "none")).Info(t.Context()); err == nil {
		t.Error("no daemon")
	}
}
