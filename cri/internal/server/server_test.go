package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	cri "k8s.io/cri-api/pkg/apis/runtime/v1"

	"github.com/zrougamed/nyxd/cri/internal/nyxd"
	"github.com/zrougamed/nyxd/internal/image"
)

const (
	hexA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hexB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	hexD = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
)

// stub stands in for nyxd's control API.
type stub struct {
	mu     sync.Mutex
	info   nyxd.Info
	images []nyxd.Image
	pulls  []map[string]string
	fail   map[string]int // path -> status
	calls  map[string]int
	// raceRemove refuses the removal but, like a concurrent removal, drops
	// the image first.
	raceRemove bool
}

func (d *stub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls[r.URL.Path]++
	if code := d.fail[r.URL.Path]; code != 0 {
		http.Error(w, "stub failure", code)
		return
	}
	var in map[string]string
	if r.Method == http.MethodPost {
		_ = json.NewDecoder(r.Body).Decode(&in)
	}
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch r.URL.Path {
	case "/v1/info":
		reply(d.info)
	case "/v1/images":
		refs := []string{}
		for _, im := range d.images {
			refs = append(refs, im.Ref)
		}
		reply(map[string]any{"images": refs, "details": d.images})
	case "/v1/images/inspect":
		for _, im := range d.images {
			if im.Ref == r.URL.Query().Get("ref") {
				reply(map[string]string{"id": im.ID})
				return
			}
		}
		http.Error(w, "image not found", http.StatusNotFound)
	case "/v1/images/pull":
		d.pulls = append(d.pulls, in)
		d.images = append(d.images, nyxd.Image{Ref: in["ref"], ID: "sha256:" + hexB, Repository: "x/pulled", Tag: "1", Size: 1})
		reply(map[string]any{"ok": true})
	case "/v1/images/remove":
		for i, im := range d.images {
			if im.Ref == in["ref"] {
				d.images = append(d.images[:i:i], d.images[i+1:]...)
				if d.raceRemove {
					break
				}
				reply(map[string]any{"ok": true})
				return
			}
		}
		http.Error(w, "image not found locally", http.StatusBadRequest)
	case "/v1/system/df":
		reply(map[string]any{"categories": []map[string]any{{"type": "logs", "size": 1}, {"type": "images", "size": 4096}}})
	default:
		http.NotFound(w, r)
	}
}

type harness struct {
	stub    *stub
	srv     *Server
	log     *bytes.Buffer
	runtime cri.RuntimeServiceClient
	image   cri.ImageServiceClient
}

func start(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	h := &harness{log: &bytes.Buffer{}, stub: &stub{
		info: nyxd.Info{ServerVersion: "v1.4.0", Mode: "rootful", BaseDir: "/var/lib/nyxd", CgroupV2: true},
		fail: map[string]int{}, calls: map[string]int{},
		images: []nyxd.Image{
			{Ref: "busybox", ID: "sha256:" + hexA, Repository: "docker.io/library/busybox", Tag: "latest", Digest: "sha256:" + hexD, Size: 100, User: "1000:1000"},
			{Ref: "ghcr.io/x/copy:1", ID: "sha256:" + hexA, Repository: "ghcr.io/x/copy", Tag: "1", Size: 100, User: "1000:1000"},
			{Ref: "web:1", ID: "sha256:" + hexB, Repository: "docker.io/library/web", Tag: "1", Size: 7, User: "nginx"},
		},
	}}
	sock := filepath.Join(dir, "nyxd.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &httptest.Server{Listener: l, Config: &http.Server{Handler: h.stub}}
	hs.Start()
	t.Cleanup(hs.Close)

	h.srv = New(nyxd.New(sock), slog.New(slog.NewTextHandler(h.log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	g := h.srv.GRPC()
	gl, err := net.Listen("unix", filepath.Join(dir, "cri.sock"))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = g.Serve(gl) }()
	t.Cleanup(g.Stop)
	conn, err := grpc.NewClient("unix://"+gl.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	h.runtime, h.image = cri.NewRuntimeServiceClient(conn), cri.NewImageServiceClient(conn)
	return h
}

func spec(name string) *cri.ImageSpec { return &cri.ImageSpec{Image: name} }

func wantCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if status.Code(err) != want {
		t.Errorf("error %v, want code %s", err, want)
	}
}

func TestVersion(t *testing.T) {
	h := start(t)
	v, err := h.runtime.Version(t.Context(), &cri.VersionRequest{})
	if err != nil || v.RuntimeName != "nyxd" || v.RuntimeVersion != "v1.4.0" || v.RuntimeApiVersion != "v1" || v.Version != "0.1.0" {
		t.Fatalf("version: %v %v", v, err)
	}
	h.stub.fail["/v1/info"] = 500
	_, err = h.runtime.Version(t.Context(), &cri.VersionRequest{})
	wantCode(t, err, codes.Unknown)
	_, err = h.runtime.RunPodSandbox(t.Context(), &cri.RunPodSandboxRequest{})
	wantCode(t, err, codes.Unimplemented)
}

func TestStatus(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*stub)
		ready  bool
		reason string
	}{
		"ready":       {func(*stub) {}, true, ""},
		"rootless":    {func(d *stub) { d.info.Mode = "rootless" }, false, "NyxdRootless"},
		"cgroup v1":   {func(d *stub) { d.info.CgroupV2 = false }, false, "CgroupV2Missing"},
		"unreachable": {func(d *stub) { d.fail["/v1/info"] = 503 }, false, "NyxdUnreachable"},
	} {
		t.Run(name, func(t *testing.T) {
			h := start(t)
			c.change(h.stub)
			st, err := h.runtime.Status(t.Context(), &cri.StatusRequest{})
			if err != nil {
				t.Fatal(err)
			}
			conds := map[string]*cri.RuntimeCondition{}
			for _, c := range st.Status.Conditions {
				conds[c.Type] = c
			}
			if r := conds[cri.RuntimeReady]; r == nil || r.Status != c.ready || r.Reason != c.reason {
				t.Errorf("RuntimeReady: %v", r)
			}
			if n := conds[cri.NetworkReady]; n == nil || n.Status || n.Reason != "PodSandboxesUnsupported" {
				t.Errorf("NetworkReady: %v", n)
			}
		})
	}
}

func TestListImages(t *testing.T) {
	h := start(t)
	list := func(name string) []*cri.Image {
		t.Helper()
		r, err := h.image.ListImages(t.Context(), &cri.ListImagesRequest{Filter: &cri.ImageFilter{Image: spec(name)}})
		if err != nil {
			t.Fatal(err)
		}
		return r.Images
	}
	all := list("")
	if len(all) != 2 {
		t.Fatalf("want one entry per ID: %v", all)
	}
	a, b := all[0], all[1]
	if a.Id != "sha256:"+hexA || a.Size != 100 || a.GetUid().GetValue() != 1000 || a.Username != "" ||
		!reflect.DeepEqual(a.RepoTags, []string{"docker.io/library/busybox:latest", "ghcr.io/x/copy:1"}) ||
		!reflect.DeepEqual(a.RepoDigests, []string{"docker.io/library/busybox@sha256:" + hexD}) {
		t.Errorf("busybox: %v", a)
	}
	if b.Uid != nil || b.Username != "nginx" {
		t.Errorf("web user: %v", b)
	}
	if got := list("web:1"); len(got) != 1 || got[0].Id != b.Id {
		t.Errorf("filtered: %v", got)
	}
	if got := list("nope:1"); len(got) != 0 {
		t.Errorf("filter without match: %v", got)
	}
	h.stub.fail["/v1/images"] = 500
	_, err := h.image.ListImages(t.Context(), &cri.ListImagesRequest{})
	wantCode(t, err, codes.Unknown)
}

func TestImageStatus(t *testing.T) {
	h := start(t)
	for name, want := range map[string]string{
		"busybox":                       hexA,
		hexA:                            hexA,
		"sha256:" + hexB:                hexB,
		"busybox@sha256:" + hexD:        hexA,
		"busybox:latest@sha256:" + hexD: hexA,
		"docker.io/library/busybox@sha256:" + hexD: hexA,
		"ghcr.io/x/copy@sha256:" + hexD:            "",
		"sha256:" + hexD:                           "",
		"nope":                                     "",
	} {
		r, err := h.image.ImageStatus(t.Context(), &cri.ImageStatusRequest{Image: spec(name)})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := strings.TrimPrefix(r.GetImage().GetId(), "sha256:"); got != want {
			t.Errorf("%s: got %q want %q", name, got, want)
		}
	}
	_, err := h.image.ImageStatus(t.Context(), &cri.ImageStatusRequest{})
	wantCode(t, err, codes.InvalidArgument)
	h.stub.fail["/v1/images"] = 500
	_, err = h.image.ImageStatus(t.Context(), &cri.ImageStatusRequest{Image: spec(hexA)})
	wantCode(t, err, codes.Unknown)
	h.stub.fail["/v1/images/inspect"] = 503
	_, err = h.image.ImageStatus(t.Context(), &cri.ImageStatusRequest{Image: spec("busybox")})
	wantCode(t, err, codes.Unknown)
}

func TestPullImage(t *testing.T) {
	h := start(t)
	r, err := h.image.PullImage(t.Context(), &cri.PullImageRequest{Image: spec("x/pulled:1@sha256:" + hexD),
		Auth: &cri.AuthConfig{Username: "bob", Password: "hunter2"}})
	if err != nil || r.ImageRef != "sha256:"+hexB {
		t.Fatalf("pull: %v %v", r, err)
	}
	want := map[string]string{"ref": "x/pulled:1@sha256:" + hexD, "username": "bob", "password": "hunter2"}
	if !reflect.DeepEqual(h.stub.pulls, []map[string]string{want}) {
		t.Errorf("daemon got %v", h.stub.pulls)
	}
	if strings.Contains(h.log.String(), "hunter2") || !strings.Contains(h.log.String(), "PullImage") {
		t.Errorf("log: %s", h.log)
	}
	_, err = h.image.PullImage(t.Context(), &cri.PullImageRequest{})
	wantCode(t, err, codes.InvalidArgument)
	_, err = h.image.PullImage(t.Context(), &cri.PullImageRequest{Image: spec("a"), Auth: &cri.AuthConfig{IdentityToken: "t"}})
	wantCode(t, err, codes.Unimplemented)
	h.stub.fail["/v1/images/inspect"] = 404
	_, err = h.image.PullImage(t.Context(), &cri.PullImageRequest{Image: spec("a")})
	wantCode(t, err, codes.NotFound)
	h.stub.fail["/v1/images/pull"] = 502
	_, err = h.image.PullImage(t.Context(), &cri.PullImageRequest{Image: spec("a")})
	wantCode(t, err, codes.Unknown)
}

func TestCredentials(t *testing.T) {
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	for name, c := range map[string]struct {
		auth       *cri.AuthConfig
		ref        string
		user, pass string
		code       codes.Code
	}{
		"none":             {nil, "a", "", "", codes.OK},
		"empty":            {&cri.AuthConfig{}, "a", "", "", codes.OK},
		"auth":             {&cri.AuthConfig{Auth: b64("u:p:q")}, "a", "u", "p:q", codes.OK},
		"bad base64":       {&cri.AuthConfig{Auth: "%"}, "a", "", "", codes.InvalidArgument},
		"no colon":         {&cri.AuthConfig{Auth: b64("u")}, "a", "", "", codes.InvalidArgument},
		"registry token":   {&cri.AuthConfig{RegistryToken: "t"}, "a", "", "", codes.Unimplemented},
		"hub":              {&cri.AuthConfig{Username: "u", ServerAddress: "https://index.docker.io/v1/"}, "team/app", "u", "", codes.OK},
		"same registry":    {&cri.AuthConfig{Username: "u", ServerAddress: "GHCR.io:443"}, "ghcr.io/x/y:1", "u", "", codes.OK},
		"localhost":        {&cri.AuthConfig{Username: "u", ServerAddress: "localhost"}, "localhost/y", "u", "", codes.OK},
		"other registry":   {&cri.AuthConfig{Username: "u", Password: "p", ServerAddress: "ghcr.io"}, "evil.example/y", "", "", codes.OK},
		"other port":       {&cri.AuthConfig{Username: "u", ServerAddress: "reg:5000"}, "reg:5001/y", "", "", codes.OK},
		"unusable address": {&cri.AuthConfig{Username: "u", ServerAddress: "http://%zz"}, "a", "", "", codes.OK},
	} {
		user, pass, err := credentials(c.auth, c.ref)
		if user != c.user || pass != c.pass || status.Code(err) != c.code {
			t.Errorf("%s: %q %q %v", name, user, pass, err)
		}
	}
}

func TestRemoveImage(t *testing.T) {
	refs := func(h *harness) string {
		var out []string
		for _, im := range h.stub.images {
			out = append(out, im.Ref)
		}
		return strings.Join(out, " ")
	}
	for name, left := range map[string]string{
		"busybox":                  "ghcr.io/x/copy:1 web:1",
		"busybox:x@sha256:" + hexD: "ghcr.io/x/copy:1 web:1",
		hexA:                       "web:1",
		"nope":                     "busybox ghcr.io/x/copy:1 web:1",
		"nope@sha256:" + hexD:      "busybox ghcr.io/x/copy:1 web:1",
	} {
		h := start(t)
		if _, err := h.image.RemoveImage(t.Context(), &cri.RemoveImageRequest{Image: spec(name)}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got := refs(h); got != left {
			t.Errorf("remove %s left %q, want %q", name, got, left)
		}
	}
	h := start(t)
	h.stub.raceRemove = true
	if _, err := h.image.RemoveImage(t.Context(), &cri.RemoveImageRequest{Image: spec("web:1")}); err != nil {
		t.Errorf("removed concurrently: %v", err)
	}
	h.stub.fail["/v1/images/remove"] = 400
	_, err := h.image.RemoveImage(t.Context(), &cri.RemoveImageRequest{Image: spec("busybox")})
	wantCode(t, err, codes.InvalidArgument)
	h.stub.fail["/v1/images"] = 500
	_, err = h.image.RemoveImage(t.Context(), &cri.RemoveImageRequest{Image: spec("busybox")})
	wantCode(t, err, codes.Unknown)
	_, err = h.image.RemoveImage(t.Context(), &cri.RemoveImageRequest{})
	wantCode(t, err, codes.InvalidArgument)
}

func TestImageFsInfo(t *testing.T) {
	h := start(t)
	now := time.Unix(1000, 0)
	h.srv.now = func() time.Time { return now }
	get := func() (*cri.FilesystemUsage, error) {
		r, err := h.image.ImageFsInfo(t.Context(), &cri.ImageFsInfoRequest{})
		if err != nil {
			return nil, err
		}
		return r.ImageFilesystems[0], nil
	}
	fs, err := get()
	if err != nil || fs.UsedBytes.Value != 4096 || fs.FsId.Mountpoint != "/var/lib/nyxd/images" || fs.Timestamp != now.UnixNano() {
		t.Fatalf("usage: %v %v", fs, err)
	}
	if _, err := get(); err != nil || h.stub.calls["/v1/system/df"] != 1 {
		t.Errorf("not cached: %d calls, %v", h.stub.calls["/v1/system/df"], err)
	}
	for i, change := range []func() error{
		func() error {
			_, err := h.image.PullImage(t.Context(), &cri.PullImageRequest{Image: spec("x/pulled:1")})
			return err
		},
		func() error {
			_, err := h.image.RemoveImage(t.Context(), &cri.RemoveImageRequest{Image: spec("x/pulled:1")})
			return err
		},
	} {
		if err := change(); err != nil {
			t.Fatal(err)
		}
		if _, err := get(); err != nil || h.stub.calls["/v1/system/df"] != i+2 {
			t.Errorf("change %d: usage not measured again: %v", i, err)
		}
	}
	now = now.Add(fsUsageTTL)
	h.stub.fail["/v1/system/df"] = 500
	_, err = get()
	wantCode(t, err, codes.Unknown)
	h.stub.fail["/v1/info"] = 500
	_, err = get()
	wantCode(t, err, codes.Unknown)
}

func TestToStatus(t *testing.T) {
	for want, err := range map[codes.Code]error{
		codes.OK:               nil,
		codes.Canceled:         fmt.Errorf("x: %w", context.Canceled),
		codes.DeadlineExceeded: context.DeadlineExceeded,
		codes.Unavailable:      net.ErrClosed,
		codes.NotFound:         &nyxd.Error{Code: 404},
	} {
		wantCode(t, toStatus(err), want)
	}
}

// slowDF is a daemon whose disk measurement hangs until released.
type slowDF struct {
	Daemon
	started, release chan struct{}
}

func (d *slowDF) ImageBytes(context.Context) (uint64, error) {
	d.started <- struct{}{}
	<-d.release
	return 1, nil
}

// A measurement that hangs holds up neither removals nor callers that give
// up, and is not reused when the images changed meanwhile.
func TestImageFsInfoSlowMeasurement(t *testing.T) {
	h := start(t)
	slow := &slowDF{Daemon: h.srv.daemon, started: make(chan struct{}, 2), release: make(chan struct{})}
	s := New(slow, slog.New(slog.DiscardHandler))
	first := make(chan error, 1)
	go func() {
		_, err := s.ImageFsInfo(context.Background(), &cri.ImageFsInfoRequest{})
		first <- err
	}()
	<-slow.started
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := s.RemoveImage(ctx, &cri.RemoveImageRequest{Image: spec("web:1")}); err != nil {
		t.Errorf("remove during a measurement: %v", err)
	}
	gone, giveUp := context.WithCancel(ctx)
	giveUp()
	_, err := s.ImageFsInfo(gone, &cri.ImageFsInfoRequest{})
	wantCode(t, err, codes.Canceled)
	close(slow.release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if _, err := s.ImageFsInfo(ctx, &cri.ImageFsInfoRequest{}); err != nil || len(slow.started) != 1 {
		t.Errorf("outdated measurement reused: %v", err)
	}
}

// A login only goes to the registry nyxd contacts for the image.
func FuzzCredentialHost(f *testing.F) {
	for _, ref := range []string{"a", "ghcr.io/x", "GHCR.io:443/x", "ghcr.io./x", "www.docker.io/x", "localhost/x", "[::1]:5000/x", "u@e.com/x", "e.com:443:1/x"} {
		for _, srv := range []string{"docker.io", "https://index.docker.io/v1/", "ghcr.io", "localhost", "e.com", "[::1]:5000", "ftp://docker.io"} {
			f.Add(ref, srv)
		}
	}
	f.Fuzz(func(t *testing.T, ref, srv string) {
		if srv == "" {
			return
		}
		user, _, _ := credentials(&cri.AuthConfig{Username: "u", ServerAddress: srv}, ref)
		if user == "" {
			return
		}
		if !strings.Contains(srv, "://") {
			srv = "https://" + srv
		}
		u, err := url.Parse(srv)
		if err != nil {
			t.Fatalf("login with unusable address %q sent", srv)
		}
		contacted, _ := image.ParseRef(ref)
		if got, want := image.NormalizeRegistryHost(contacted.Registry), image.NormalizeRegistryHost(u.Host); got != want {
			t.Errorf("login for %q sent to %q for image %q", srv, got, ref)
		}
	})
}
