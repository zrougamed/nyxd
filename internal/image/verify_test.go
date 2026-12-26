package image

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/zrougamed/nyxd/pkg/oci"
)

// forge returns a manifest that pairs the config of the image under ref with
// another layer, and that layer.
func forge(t *testing.T, s *Store, ref string) (*oci.Manifest, *oci.ImageConfig, []byte) {
	t.Helper()
	m, cfg, err := s.LoadImageMeta(ref)
	if err != nil {
		t.Fatal(err)
	}
	evil := []byte("a layer with other content")
	forged := *m
	forged.Layers = []oci.Descriptor{{MediaType: oci.MediaTypeImageLayer, Digest: sha(evil), Size: int64(len(evil))}}
	return &forged, cfg, evil
}

const mismatch = "does not match the image config"

func TestPullRefusesForgedImageID(t *testing.T) {
	src := newStore(t)
	seedImage(t, src, "src/app:1")
	m, _, evil := forge(t, src, "src/app:1")
	if _, err := src.PutBlob(evil); err != nil {
		t.Fatal(err)
	}
	extra := *m
	good, _, _ := src.LoadImageMeta("src/app:1")
	extra.Layers = append(append([]oci.Descriptor{}, good.Layers...), m.Layers...)
	none := *m
	none.Layers = nil

	for name, c := range map[string]struct {
		m    *oci.Manifest
		want string
	}{
		"other layer": {m, mismatch},
		"added layer": {&extra, "names 1 layers, the manifest has 2"},
		"no layers":   {&none, "names 1 layers, the manifest has 0"},
	} {
		t.Run(name, func(t *testing.T) {
			// The registry serves what a store holds, so store it unchecked.
			if err := src.writeImageMeta("src/evil:1", c.m, &oci.ImageConfig{}); err != nil {
				t.Fatal(err)
			}
			r := newScripted(t)
			r.publish(t, src, "src/evil:1", "1")
			s := newStore(t)
			ref := r.host() + "/app:1"
			// Twice: the second pull finds the blobs in the store.
			for range 2 {
				if _, err := s.Pull(context.Background(), ref); err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("err %v, want %q", err, c.want)
				}
			}
			if _, _, err := s.LoadImageMeta(ref); err == nil {
				t.Error("the forged image was stored")
			}
		})
	}
}

func TestLoadRefusesForgedImageID(t *testing.T) {
	src := newStore(t)
	seedImage(t, src, "src/app:1")
	m, _, evil := forge(t, src, "src/app:1")
	cfg, err := os.ReadFile(src.BlobPath(m.Config.Digest))
	if err != nil {
		t.Fatal(err)
	}
	man := jsonOf(t, m)
	idx := jsonOf(t, oci.Index{SchemaVersion: 2, Manifests: []oci.Descriptor{{MediaType: oci.MediaTypeImageManifest,
		Digest: sha(man), Size: int64(len(man)), Annotations: map[string]string{annotationContainerdRef: "src/app:1"}}}})
	docker := jsonOf(t, []dockerArchiveEntry{{Config: "cfg.json", RepoTags: []string{"src/app:1"}, Layers: []string{"l.tar"}}})
	for name, ar := range map[string]*bytes.Buffer{
		"oci":    mkTar(tarFile{name: "index.json", data: idx}, blobFile(man), blobFile(cfg), blobFile(evil)),
		"docker": mkTar(tarFile{name: "manifest.json", data: docker}, tarFile{name: "cfg.json", data: cfg}, tarFile{name: "l.tar", data: evil}),
	} {
		s := newStore(t)
		if refs, err := s.Load(ar); err == nil || !strings.Contains(err.Error(), mismatch) {
			t.Errorf("%s: loaded %v, err %v", name, refs, err)
		}
		if _, _, err := s.LoadImageMeta("src/app:1"); err == nil {
			t.Errorf("%s: the forged image was stored", name)
		}
	}
}

// Stores filled by older versions can hold such images.
func TestStoredForgedImageIsNotUsed(t *testing.T) {
	s := newStore(t)
	seedImage(t, s, "app:1")
	m, cfg, evil := forge(t, s, "app:1")
	if _, err := s.PutBlob(evil); err != nil {
		t.Fatal(err)
	}
	if err := s.writeImageMeta("evil:1", m, cfg); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.ResolvePulledImage("evil:1"); err == nil || !strings.Contains(err.Error(), mismatch) {
		t.Errorf("resolve: %v", err)
	}
	if _, _, _, err := s.ResolvePulledImage("app:1"); err != nil {
		t.Errorf("the real image: %v", err)
	}
	if got, err := s.ListDetails(t.Context()); err != nil || len(got) != 1 || got[0].Ref != "app:1" {
		t.Errorf("details %+v, err %v", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.ListDetails(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

func TestDiffIDRecord(t *testing.T) {
	s := newStore(t)
	seedImage(t, s, "app:1")
	m, cfg, _ := s.LoadImageMeta("app:1")
	layer := m.Layers[0].Digest
	record := s.diffIDPath(layer)
	for _, content := range []string{"", "junk", "sha256:short"} {
		if content != "" {
			if err := os.WriteFile(record, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.verifyLayers(t.Context(), m, cfg); err != nil {
			t.Errorf("record %q: %v", content, err)
		}
	}
	if b, err := os.ReadFile(record); err != nil || strings.TrimSpace(string(b)) != cfg.RootFS.DiffIDs[0] {
		t.Errorf("record %q %v", b, err)
	}
	if _, err := s.diffID(t.Context(), "../../x"); err == nil {
		t.Error("invalid digest accepted")
	}
	if err := s.RemoveImage("app:1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PruneUnreferencedBlobs(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Errorf("record left after the blob was pruned: %v", err)
	}
}

func TestLocalImagesCannotTakeADigestName(t *testing.T) {
	s := newStore(t)
	seedImage(t, s, "app:1")
	pin := "sha256:" + strings.Repeat("b", 64)
	for _, dst := range []string{"team/app@" + pin, "team/app:1@" + pin} {
		if err := s.Tag("app:1", dst); !errors.Is(err, ErrDigestRef) {
			t.Errorf("tag %s: %v", dst, err)
		}
	}

	m, _, _ := s.LoadImageMeta("app:1")
	man := jsonOf(t, m)
	blobs := []tarFile{blobFile(man)}
	for _, d := range []string{m.Config.Digest, m.Layers[0].Digest} {
		b, err := os.ReadFile(s.BlobPath(d))
		if err != nil {
			t.Fatal(err)
		}
		blobs = append(blobs, blobFile(b))
	}
	unnamed := "nyx-load:" + shortID(m.Config.Digest)
	for _, c := range []struct{ name, want string }{
		{"team/app@" + pin, unnamed},
		{"team/app@" + sha(man), "team/app@" + sha(man)}, // it is that manifest
	} {
		idx := jsonOf(t, oci.Index{SchemaVersion: 2, Manifests: []oci.Descriptor{{MediaType: oci.MediaTypeImageManifest,
			Digest: sha(man), Size: int64(len(man)), Annotations: map[string]string{annotationContainerdRef: c.name}}}})
		refs, err := newStore(t).Load(mkTar(append([]tarFile{{name: "index.json", data: idx}}, blobs...)...))
		if err != nil || len(refs) != 1 || refs[0] != c.want {
			t.Errorf("oci %s: %v %v", c.name, refs, err)
		}
	}
	docker, _ := json.Marshal([]dockerArchiveEntry{{Config: blobs[1].name, RepoTags: []string{"team/app@" + pin}, Layers: []string{blobs[2].name}}})
	refs, err := newStore(t).Load(mkTar(append([]tarFile{{name: "manifest.json", data: docker}}, blobs...)...))
	if err != nil || len(refs) != 1 || refs[0] != unnamed {
		t.Errorf("docker: %v %v", refs, err)
	}
}

// The registry digest belongs to the pulled image, not to the name.
func TestDetailsDigestFollowsTheImage(t *testing.T) {
	src := newStore(t)
	seedImage(t, src, "src/app:1")
	r := newScripted(t)
	r.publish(t, src, "src/app:1", "1")
	s := newStore(t)
	ref := r.host() + "/app:1"
	if _, err := s.Pull(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	digest := func() string {
		t.Helper()
		all, err := s.ListDetails(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range all {
			if d.Ref == ref {
				return d.Digest
			}
		}
		t.Fatalf("%s not listed", ref)
		return ""
	}
	if got := digest(); got == "" || got != s.SourceDigest(ref) {
		t.Errorf("pulled: %q", got)
	}
	storeTestImage(t, s, "other:1")
	if err := s.Tag("other:1", ref); err != nil {
		t.Fatal(err)
	}
	if got := digest(); got != "" {
		t.Errorf("another image has the pulled digest %s", got)
	}
}

func TestPullReplacesDamagedLayer(t *testing.T) {
	src := newStore(t)
	seedImage(t, src, "src/app:1")
	m, _, _ := src.LoadImageMeta("src/app:1")
	r := newScripted(t)
	r.publish(t, src, "src/app:1", "1")
	s := newStore(t)
	ref := r.host() + "/app:1"
	if _, err := s.Pull(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	layer := s.BlobPath(m.Layers[0].Digest)
	if err := os.Truncate(layer, 5); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.diffIDPath(m.Layers[0].Digest)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pull(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.ResolvePulledImage(ref); err != nil {
		t.Error(err)
	}
}
