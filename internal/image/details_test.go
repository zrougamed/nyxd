package image

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zrougamed/nyxd/pkg/oci"
)

func TestListDetails(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.ListDetails(t.Context()); err != nil || len(got) != 0 {
		t.Fatalf("empty store: %v %v", got, err)
	}
	blob := func(n int) oci.Descriptor {
		d, err := s.PutBlob([]byte(strings.Repeat("x", n)))
		if err != nil {
			t.Fatal(err)
		}
		return oci.Descriptor{Digest: d, Size: int64(n)}
	}
	config := blob(10)
	id, pinned := config.Digest, "sha256:"+strings.Repeat("b", 64)
	m := &oci.Manifest{SchemaVersion: 2, Config: config, Layers: []oci.Descriptor{blob(100), blob(1000)}}
	cfg := &oci.ImageConfig{RootFS: oci.RootFS{DiffIDs: []string{m.Layers[0].Digest, m.Layers[1].Digest}}, Config: oci.ContainerConfig{User: "1000:1000"}}
	for _, ref := range []string{"busybox", "localhost:5000/team/app:v1", "ghcr.io/x/y@" + pinned, "broken:1"} {
		if err := s.writeImageMeta(ref, m, cfg); err != nil {
			t.Fatal(err)
		}
	}
	s.writeSourceDigest("busybox", pinned, m)
	if err := os.WriteFile(filepath.Join(s.imageDir("broken:1"), "config.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListDetails(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []Details{
		{Ref: "busybox", ID: id, Repository: "docker.io/library/busybox", Tag: "latest", Digest: pinned, Size: 1110, User: "1000:1000"},
		{Ref: "ghcr.io/x/y@" + pinned, ID: id, Repository: "ghcr.io/x/y", Digest: pinned, Size: 1110, User: "1000:1000"},
		{Ref: "localhost:5000/team/app:v1", ID: id, Repository: "localhost:5000/team/app", Tag: "v1", Size: 1110, User: "1000:1000"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}
