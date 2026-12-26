package registry_test

import (
	"strings"
	"testing"

	"github.com/zrougamed/nyxd/internal/image"
	"github.com/zrougamed/nyxd/internal/testutil/registry"
	"github.com/zrougamed/nyxd/pkg/oci"
)

// A pull by name:tag@digest gets the digest's image, not the tag's.
func TestPullTagAndDigest(t *testing.T) {
	newStore := func() *image.Store {
		s, err := image.NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	upstream := newStore()
	save := func(ref, user string) {
		cfg := &oci.ImageConfig{OS: "linux", Config: oci.ContainerConfig{User: user}}
		digest, data, err := image.ConfigDigest(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := upstream.PutBlob(data); err != nil {
			t.Fatal(err)
		}
		if err := upstream.SaveImage(ref, &oci.Manifest{SchemaVersion: 2, Config: oci.Descriptor{Digest: digest, Size: int64(len(data))}}, cfg); err != nil {
			t.Fatal(err)
		}
	}
	save("team/app:1", "one")
	save("team/app:2", "two")
	reg := registry.New(upstream)
	defer reg.Close()

	s := newStore()
	if _, err := s.Pull(t.Context(), reg.Host+"/team/app:1"); err != nil {
		t.Fatal(err)
	}
	digest := s.SourceDigest(reg.Host + "/team/app:1")
	cfg, err := s.Pull(t.Context(), reg.Host+"/team/app:2@"+digest)
	if err != nil || cfg.Config.User != "one" {
		t.Fatalf("pinned pull: %+v %v", cfg, err)
	}
	if _, err := s.Pull(t.Context(), reg.Host+"/team/app:1@sha256:"+strings.Repeat("0", 64)); err == nil {
		t.Error("unknown digest pulled the tag")
	}
}
