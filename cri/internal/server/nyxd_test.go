//go:build linux

package server

import (
	"log/slog"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	cri "k8s.io/cri-api/pkg/apis/runtime/v1"

	"github.com/zrougamed/nyxd/cri/internal/nyxd"
	"github.com/zrougamed/nyxd/internal/testutil/daemon"
	"github.com/zrougamed/nyxd/internal/testutil/nsrun"
	"github.com/zrougamed/nyxd/internal/testutil/registry"
	"github.com/zrougamed/nyxd/pkg/oci"
)

// TestImagesOnNyxd runs the image service against a real nyxd pulling from a
// local registry.
func TestImagesOnNyxd(t *testing.T) {
	if !nsrun.Run(t) {
		return
	}
	upstream := daemon.Start(t)
	upstream.Image(t, "team/app:1", func(c *oci.ImageConfig) { c.Config.User = "1000" })
	reg := registry.New(upstream.Store)
	defer reg.Close()

	d := daemon.Start(t)
	s := New(nyxd.New(d.Socket), slog.New(slog.DiscardHandler))
	ctx := t.Context()
	ref := reg.Host + "/team/app:1"

	st, err := s.ImageStatus(ctx, &cri.ImageStatusRequest{Image: spec(ref)})
	if err != nil || st.Image != nil {
		t.Fatalf("before the pull: %v %v", st, err)
	}
	pulled, err := s.PullImage(ctx, &cri.PullImageRequest{Image: spec(ref)})
	if err != nil || !strings.HasPrefix(pulled.ImageRef, "sha256:") {
		t.Fatalf("pull: %v %v", pulled, err)
	}
	for _, name := range []string{ref, pulled.ImageRef} {
		st, err := s.ImageStatus(ctx, &cri.ImageStatusRequest{Image: spec(name)})
		if err != nil || st.Image == nil {
			t.Fatalf("status %s: %v %v", name, st, err)
		}
		if im := st.Image; im.Id != pulled.ImageRef || im.Size == 0 || im.GetUid().GetValue() != 1000 || len(im.RepoTags) != 1 || im.RepoTags[0] != ref {
			t.Errorf("status %s: %v", name, im)
		}
	}
	st, err = s.ImageStatus(ctx, &cri.ImageStatusRequest{Image: spec(ref)})
	if err != nil || len(st.Image.GetRepoDigests()) != 1 {
		t.Fatalf("digest: %v %v", st, err)
	}
	// Pinned with a tag: pull, find and remove by the same name.
	_, digest, _ := strings.Cut(st.Image.RepoDigests[0], "@")
	pinned := ref + "@" + digest
	if r, err := s.PullImage(ctx, &cri.PullImageRequest{Image: spec(pinned)}); err != nil || r.ImageRef != pulled.ImageRef {
		t.Fatalf("pull %s: %v %v", pinned, r, err)
	}
	if _, err := s.RemoveImage(ctx, &cri.RemoveImageRequest{Image: spec(pinned)}); err != nil {
		t.Errorf("remove %s: %v", pinned, err)
	}
	if fs, err := s.ImageFsInfo(ctx, &cri.ImageFsInfoRequest{}); err != nil || fs.ImageFilesystems[0].UsedBytes.Value == 0 {
		t.Errorf("image fs: %v %v", fs, err)
	}
	_, err = s.PullImage(ctx, &cri.PullImageRequest{Image: spec(reg.Host + "/team/none:1")})
	wantCode(t, err, codes.Unknown)

	for range 2 { // the second removal finds nothing and succeeds
		if _, err := s.RemoveImage(ctx, &cri.RemoveImageRequest{Image: spec(pulled.ImageRef)}); err != nil {
			t.Fatalf("remove: %v", err)
		}
	}
	if l, err := s.ListImages(ctx, &cri.ListImagesRequest{}); err != nil || len(l.Images) != 0 {
		t.Errorf("after removal: %v %v", l, err)
	}
}
