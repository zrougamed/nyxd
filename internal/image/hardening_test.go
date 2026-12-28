package image

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zrougamed/nyxd/pkg/oci"
)

// hostileRegistry serves one manifest for every tag and hands blob requests
// to blob.
func hostileRegistry(t *testing.T, m oci.Manifest, blob http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/":
		case strings.Contains(r.URL.Path, "/manifests/"):
			w.Header().Set("Content-Type", oci.MediaTypeImageManifest)
			_ = json.NewEncoder(w).Encode(m)
		default:
			blob(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

// A registry chooses the digests in a manifest, and blobs are stored under
// them: a digest with a path must not write outside the store, not even the
// partial file an interrupted download leaves behind.
func TestPullRejectsDigestWithPath(t *testing.T) {
	base := t.TempDir()
	s, err := NewStore(filepath.Join(base, "store"))
	if err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(base, "victim")
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := []byte(`{"os":"linux"}`)
	host := hostileRegistry(t, oci.Manifest{SchemaVersion: 2, MediaType: oci.MediaTypeImageManifest,
		Config: oci.Descriptor{Digest: sha(cfg), Size: int64(len(cfg))},
		Layers: []oci.Descriptor{{Digest: "sha256:../../../victim/planted", Size: 1 << 20}},
	}, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, sha(cfg)) {
			_, _ = w.Write(cfg)
			return
		}
		w.Header().Set("Content-Length", "1048576")
		if r.Header.Get("Range") != "" {
			w.WriteHeader(http.StatusPartialContent)
		}
		_, _ = w.Write([]byte("attacker controlled\n")) // then the connection drops
	})
	if _, err := s.Pull(context.Background(), host+"/team/app:1"); err == nil {
		t.Error("pull succeeded")
	}
	ents, _ := os.ReadDir(victim)
	for _, e := range ents {
		b, _ := os.ReadFile(filepath.Join(victim, e.Name()))
		t.Errorf("written outside the store: %s: %q", e.Name(), b)
	}
}

// A registry must not be able to fill the disk by sending more than the
// size its manifest declares.
func TestPullStopsAtDeclaredSize(t *testing.T) {
	s := newStore(t)
	cfg := []byte(`{"os":"linux"}`)
	const extra = 8 << 20
	host := hostileRegistry(t, oci.Manifest{SchemaVersion: 2, MediaType: oci.MediaTypeImageManifest,
		Config: oci.Descriptor{Digest: sha(cfg), Size: int64(len(cfg))},
	}, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(cfg)
		_, _ = w.Write(make([]byte, extra))
	})
	var most int64
	_, err := s.PullWithProgress(context.Background(), host+"/team/app:1", nil, func(ev PullEvent) {
		most = max(most, ev.Current)
	})
	if err == nil {
		t.Error("an oversized blob was accepted")
	}
	if most > 1<<20 {
		t.Errorf("read %d bytes for a %d byte blob", most, len(cfg))
	}
}

// The "signature verified" mark belongs to the image that was pulled:
// replacing what the reference points to (tag, load, build) must drop it.
func TestPolicyMarkDoesNotSurviveReplacedImage(t *testing.T) {
	reg := newFakeRegistry(t)
	ref, digest := mirrorFixture(t, reg)
	dir := t.TempDir()
	key, _ := newKey(t, dir, "team.pub")
	sign(t, reg, "team/app", digest, digest, key)
	s := newStore(t)
	s.SetPolicy(writePolicy(t, dir, "registries:\n  "+reg.host()+"/team/*:\n    require: signed\n    keys: [team.pub]\n"))
	if _, err := s.Pull(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CheckRunPolicy(ref); err != nil {
		t.Fatalf("verified image: %v", err)
	}
	storeTestImage(t, s, "evil:1")
	if err := s.Tag("evil:1", ref); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CheckRunPolicy(ref); !errors.Is(err, ErrPolicy) {
		t.Errorf("an unsigned image runs under a verified reference: %v", err)
	}
}

// Images of two registries with the same repository and tag are different
// images.
func TestRegistriesDoNotShareImages(t *testing.T) {
	s := newStore(t)
	storeTestImage(t, s, "alpine:3.20")
	want, _, err := s.LoadImageMeta("alpine:3.20")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.LoadImageMeta("evil.example/library/alpine:3.20"); err == nil {
		t.Error("Docker Hub's image answers for another registry")
	}
	seedImage(t, s, "evil.example/library/alpine:3.20")
	got, _, err := s.LoadImageMeta("alpine:3.20")
	if err != nil {
		t.Fatal(err)
	}
	if got.Config.Digest != want.Config.Digest || len(got.Layers) != len(want.Layers) {
		t.Error("another registry's image replaced Docker Hub's")
	}
}

// References name directories: ".." must not lead out of the image store.
func TestReferenceCannotLeaveStore(t *testing.T) {
	for _, ref := range []string{"evil.example/..:x", "evil.example/..:..", "app:..", "a/../b:1", "evil.example/app?x=1:1"} {
		root := filepath.Join(t.TempDir(), "a", "store")
		s, err := NewStore(root)
		if err != nil {
			t.Fatal(err)
		}
		storeTestImage(t, s, "ok:1")
		if err := s.Tag("ok:1", ref); err == nil {
			t.Errorf("%s: accepted", ref)
		}
		_ = filepath.WalkDir(filepath.Dir(filepath.Dir(root)), func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && d.Name() == "manifest.json" && filepath.Dir(p) != s.imageDir("ok:1") {
				t.Errorf("%s: wrote %s", ref, p)
			}
			return nil
		})
	}
}

// Registry host names are case-insensitive and have default ports: other
// spellings of a host must fall under the same policy entry.
func TestPolicyMatchesHostSpellings(t *testing.T) {
	dir := t.TempDir()
	newKey(t, dir, "k.pub")
	pol := writePolicy(t, dir, "registries:\n  ghcr.io/org/*:\n    require: signed\n    keys: [k.pub]\n  docker.io/library/*:\n    require: signed\n    keys: [k.pub]\n")
	for _, ref := range []string{"ghcr.io/org/app:1", "GHCR.io/org/app:1", "ghcr.io:443/org/app:1", "ghcr.io./org/app:1", "ghcr.io/ORG/app:1", "alpine", "index.docker.io/library/alpine", "registry-1.docker.io:443/library/alpine"} {
		if pol.rule(ref) == nil {
			t.Errorf("%s: no policy entry applies", ref)
		}
	}
}

// Index entries are followed by digest: anything else would be fetched
// without its content being checked.
func TestPullRejectsUncheckableDigests(t *testing.T) {
	r := newScripted(t)
	src := newStore(t)
	seedImage(t, src, "src/app:1")
	r.publish(t, src, "src/app:1", "other")
	for i, d := range []string{"other", "sha512:" + strings.Repeat("a", 128), "sha256:" + strings.Repeat("A", 64), "sha256:../../x"} {
		r.manifests["1"] = served{ct: oci.MediaTypeImageIndex, body: jsonOf(t, oci.Index{SchemaVersion: 2, Manifests: []oci.Descriptor{
			{Digest: d, Platform: &oci.Platform{OS: "linux", Architecture: "amd64"}}}})}
		s := newStore(t)
		s.SetPlatform("linux/amd64")
		if _, err := s.Pull(context.Background(), r.host()+"/app:1"); err == nil || !strings.Contains(err.Error(), "invalid digest") {
			t.Errorf("index entry %d: %v", i, err)
		}
		if _, err := s.Pull(context.Background(), r.host()+"/app@"+d); err == nil || !strings.Contains(err.Error(), "invalid image reference") {
			t.Errorf("pinned %d: %v", i, err)
		}
	}
	cfg := []byte("{}")
	for name, d := range map[string]oci.Descriptor{
		"negative size": {Digest: sha(cfg), Size: -1},
		"huge config":   {Digest: sha(cfg), Size: maxConfigSize + 1},
	} {
		r.manifests["1"] = served{ct: oci.MediaTypeImageManifest, body: jsonOf(t, oci.Manifest{SchemaVersion: 2, Config: d})}
		if _, err := newStore(t).Pull(context.Background(), r.host()+"/app:1"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestBlobPathStaysInStore(t *testing.T) {
	s := newStore(t)
	blobs := filepath.Join(s.root, "blobs", "sha256")
	for _, d := range []string{"", "sha256:", "sha256:.", "sha256:..", "sha256:../../x", "/etc/passwd", "sha256:a/b", "x\x00y"} {
		if got := s.BlobPath(d); filepath.Dir(got) != blobs {
			t.Errorf("BlobPath(%q) = %s", d, got)
		}
		if s.HasBlob(d) {
			t.Errorf("HasBlob(%q)", d)
		}
	}
}

// signedImage pulls a signed image into a store whose policy requires the
// signature.
func signedImage(t *testing.T) (*Store, string) {
	t.Helper()
	reg := newFakeRegistry(t)
	ref, digest := mirrorFixture(t, reg)
	dir := t.TempDir()
	key, _ := newKey(t, dir, "team.pub")
	sign(t, reg, "team/app", digest, digest, key)
	s := newStore(t)
	s.SetPolicy(writePolicy(t, dir, "registries:\n  "+reg.host()+"/team/*:\n    require: signed\n    keys: [team.pub]\n"))
	if _, err := s.Pull(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	return s, ref
}

// An update rollback tags the image away and back; that must keep working,
// while other ways of replacing the image do not count as verified.
func TestPolicyMarkFollowsTheImage(t *testing.T) {
	s, ref := signedImage(t)
	const keep = "nyx-rollback/web:previous"
	if err := s.Tag(ref, keep); err != nil {
		t.Fatal(err)
	}
	storeTestImage(t, s, "evil:1")
	if err := s.Tag("evil:1", ref); err != nil {
		t.Fatal(err)
	}
	if err := s.Tag(keep, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CheckRunPolicy(ref); err != nil {
		t.Errorf("after a rollback: %v", err)
	}

	// Loaded from an archive that names the signed reference.
	other := newStore(t)
	storeTestImage(t, other, ref)
	var archive bytes.Buffer
	if err := other.Save(&archive, []string{ref}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(&archive); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CheckRunPolicy(ref); !errors.Is(err, ErrPolicy) {
		t.Errorf("a loaded image counts as verified: %v", err)
	}
}

// Marks written by nyxd 1.3 (a bare digest) say nothing about the stored
// manifest, and a mark for another manifest is worthless.
func TestPolicyRefusesStaleMarks(t *testing.T) {
	s, ref := signedImage(t)
	mark := filepath.Join(s.imageDir(ref), verifiedFile)
	for _, body := range []string{s.SourceDigest(ref) + "\n", "", `{"manifest":"00","name":"` + repoName(ref) + `"}`} {
		if err := os.WriteFile(mark, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CheckRunPolicy(ref); !errors.Is(err, ErrPolicy) {
			t.Errorf("mark %q accepted: %v", body, err)
		}
	}
}

// Stores written before the registry was part of the layout keep working:
// their images are found under their own reference only.
func TestOldLayout(t *testing.T) {
	s := newStore(t)
	old := func(ref, dir string, recordRef bool) {
		t.Helper()
		storeTestImage(t, s, ref)
		to := filepath.Join(s.root, "images", dir)
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(s.imageDir(ref), to); err != nil {
			t.Fatal(err)
		}
		if !recordRef {
			if err := os.Remove(filepath.Join(to, refFile)); err != nil {
				t.Fatal(err)
			}
		}
	}
	old("ghcr.io/library/alpine:3.20", "library_alpine/3.20", true)
	old("busybox:1", "library_busybox/1", false)

	for ref, found := range map[string]bool{
		"ghcr.io/library/alpine:3.20":  true,
		"GHCR.io/library/alpine:3.20":  true,
		"alpine:3.20":                  false,
		"quay.io/library/alpine:3.20":  false,
		"docker.io/library/busybox:1":  true,
		"quay.io/library/busybox:1":    false,
		"ghcr.io/library_alpine:3.20":  false,
		"ghcr.io/library/alpine:3.200": false,
	} {
		if _, _, err := s.LoadImageMeta(ref); (err == nil) != found {
			t.Errorf("%s: found %v, want %v", ref, err == nil, found)
		}
	}
	// Both images live side by side, and each is removed on its own.
	storeTestImage(t, s, "alpine:3.20")
	if refs, _ := s.ListImageRefs(); len(refs) != 3 {
		t.Errorf("refs: %v", refs)
	}
	// Storing the old image again replaces it instead of listing it twice.
	storeTestImage(t, s, "ghcr.io/library/alpine:3.20")
	if refs, _ := s.ListImageRefs(); len(refs) != 3 {
		t.Errorf("refs after an update: %v", refs)
	}
	if err := s.RemoveImage("ghcr.io/library/alpine:3.20"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.LoadImageMeta("alpine:3.20"); err != nil {
		t.Errorf("the other registry's image went too: %v", err)
	}
}

// Repositories that differ only in "/" and "_" are different images.
func TestSimilarRepositoriesAreSeparate(t *testing.T) {
	s := newStore(t)
	for _, ref := range []string{"a/b_c:1", "a_b/c:1", "a/b/c:1", "localhost:5000/a:1", "localhost/5000/a:1"} {
		storeTestImage(t, s, ref)
	}
	if refs, _ := s.ListImageRefs(); len(refs) != 5 {
		t.Errorf("refs: %v", refs)
	}
}

func TestValidateRef(t *testing.T) {
	pinned := "@sha256:" + strings.Repeat("ab", 32)
	for _, ref := range []string{"alpine", "alpine:3.20", "a/b/c:v1.2-x_y", "localhost:5000/a", "[::1]:5000/a:1", "ghcr.io/o/a" + pinned,
		"alpine:3.20" + pinned, "localhost:5000/a:1" + pinned,
		"nyx-rollback/Web_1:previous", "nyx-rollback/caf\u00e9:previous"} {
		if err := validateRef(ref); err != nil {
			t.Errorf("%s: %v", ref, err)
		}
	}
	for _, ref := range []string{"", ":", "a:", "a//b", "/a", "a/", "a/..", "../a", "ghcr.io/", "ghcr.io/a/../b", "a b", "a%2fb", "a#b", "a?b",
		"a\\b", "a\nb", "a:b c", "a@sha256:abc", "a@", "u@evil.example/a", "..:1/a", "gh{cr.io/a", "a:" + pinned, "a:.." + pinned, "a:b c" + pinned, "a:1:2" + pinned, "a:1" + pinned + pinned} {
		if err := validateRef(ref); err == nil {
			t.Errorf("%q accepted", ref)
		}
		if _, err := newStore(t).RemoteDigest(context.Background(), ref, nil); err == nil {
			t.Errorf("RemoteDigest(%q)", ref)
		}
	}
}

func TestRegistryHostSpellings(t *testing.T) {
	for in, want := range map[string]string{
		"GHCR.io": "ghcr.io", "ghcr.io:443": "ghcr.io", "ghcr.io.": "ghcr.io", "ghcr.io.:443": "ghcr.io", "ghcr.io:8443": "ghcr.io:8443",
		"localhost:443": "localhost:443", "[::1]": "[::1]", "[::1]:5000": "[::1]:5000", "index.docker.io": "docker.io",
		"https://index.docker.io/v1/": "docker.io", "Registry-1.Docker.io:443": "docker.io", "": "docker.io",
	} {
		if got := NormalizeRegistryHost(in); got != want {
			t.Errorf("NormalizeRegistryHost(%q) = %q, want %q", in, got, want)
		}
	}
	// Credentials saved for one spelling serve the others.
	if (AuthMap{"ghcr.io": {Username: "u"}}).For("GHCR.io:443/o/a:1") == nil {
		t.Error("credentials not found")
	}
}

// name:tag@digest is the image name@digest, whatever the tag says.
func TestTagAndDigestReference(t *testing.T) {
	s := newStore(t)
	digest := "sha256:" + strings.Repeat("ab", 32)
	storeTestImage(t, s, "local:1")
	m, cfg, err := s.LoadImageMeta("local:1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.writeImageMeta("app:1@"+digest, m, cfg); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"app@" + digest, "app:other@" + digest, "docker.io/library/app:1@" + digest} {
		if _, _, err := s.LoadImageMeta(ref); err != nil {
			t.Errorf("%s: %v", ref, err)
		}
	}
	if _, _, err := s.LoadImageMeta("app:1"); err == nil {
		t.Error("the tag alone names the pinned image")
	}
	if a, b := repoName("GHCR.io/o/app:1@"+digest), repoName("ghcr.io/o/app"); a != b {
		t.Errorf("policy name %q, want %q", a, b)
	}
}

// A registry's bearer challenge names the token endpoint (realm). The client
// follows it, but must not hand the user's registry credentials to a
// plaintext-http endpoint: a realm scheme of http is refused unless the
// endpoint (or the registry) is loopback, where insecure registries live.
func TestBearerRealmRefusesHTTPCredentialLeak(t *testing.T) {
	s := newSession(newPullHTTPClient(), "private.example.com", "me/secret",
		&RegistryAuth{Username: "alice", Password: "s3cr3t"}, "pull")
	_, err := s.answer(context.Background(),
		`Bearer realm="http://evil.example.com/token",service="private.example.com"`)
	if err == nil || !strings.Contains(err.Error(), "non-https token endpoint") {
		t.Fatalf("expected refusal of plaintext-http realm, got err=%v", err)
	}
}

// A local insecure registry (loopback) legitimately serves its token endpoint
// over http; that must keep working, and credentials still reach it.
func TestBearerRealmLoopbackHTTPStillWorks(t *testing.T) {
	var gotAuth string
	tok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"token":"T"}`))
	}))
	defer tok.Close()

	s := newSession(newPullHTTPClient(), "127.0.0.1:5000", "me/app",
		&RegistryAuth{Username: "alice", Password: "s3cr3t"}, "pull")
	authz, err := s.answer(context.Background(),
		`Bearer realm="`+tok.URL+`/token",service="registry"`)
	if err != nil {
		t.Fatalf("loopback http realm should work: %v", err)
	}
	if authz != "Bearer T" {
		t.Fatalf("authz = %q, want Bearer T", authz)
	}
	if !strings.HasPrefix(gotAuth, "Basic ") {
		t.Fatalf("expected credentials sent to loopback token endpoint, got %q", gotAuth)
	}
}
