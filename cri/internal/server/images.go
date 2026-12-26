package server

import (
	"context"
	"encoding/base64"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	cri "k8s.io/cri-api/pkg/apis/runtime/v1"

	"github.com/zrougamed/nyxd/cri/internal/nyxd"
)

// fsUsageTTL is how long ImageFsInfo reuses a measurement: nyxd walks its
// layer store to make one, and the kubelet asks every few seconds.
const fsUsageTTL = time.Minute

var imageID = regexp.MustCompile(`^(?:sha256:)?([0-9a-f]{64})$`)

// ListImages lists images, one entry per image ID.
func (s *Server) ListImages(ctx context.Context, req *cri.ListImagesRequest) (*cri.ListImagesResponse, error) {
	if name := req.GetFilter().GetImage().GetImage(); name != "" {
		im, _, err := s.find(ctx, name)
		if err != nil || im == nil {
			return &cri.ListImagesResponse{}, err
		}
		return &cri.ListImagesResponse{Images: []*cri.Image{im}}, nil
	}
	stored, err := s.daemon.Images(ctx)
	if err != nil {
		return nil, toStatus(err)
	}
	return &cri.ListImagesResponse{Images: group(stored)}, nil
}

// ImageStatus describes one image; a missing image is an empty response.
func (s *Server) ImageStatus(ctx context.Context, req *cri.ImageStatusRequest) (*cri.ImageStatusResponse, error) {
	name := req.GetImage().GetImage()
	if name == "" {
		return nil, status.Error(codes.InvalidArgument, "no image given")
	}
	im, _, err := s.find(ctx, name)
	return &cri.ImageStatusResponse{Image: im}, err
}

// PullImage pulls an image and returns its ID.
func (s *Server) PullImage(ctx context.Context, req *cri.PullImageRequest) (*cri.PullImageResponse, error) {
	ref := req.GetImage().GetImage()
	if ref == "" {
		return nil, status.Error(codes.InvalidArgument, "no image given")
	}
	user, pass, err := credentials(req.GetAuth(), ref)
	if err != nil {
		return nil, err
	}
	defer s.forgetFsUsage() // a failed pull can leave layers too
	if err := s.daemon.Pull(ctx, ref, user, pass); err != nil {
		return nil, toStatus(err)
	}
	id, err := s.daemon.ImageID(ctx, ref)
	if err != nil {
		return nil, toStatus(err)
	}
	return &cri.PullImageResponse{ImageRef: id}, nil
}

// RemoveImage removes a reference or, given an ID, every reference to that
// image. Removing a missing image succeeds, as the CRI requires.
func (s *Server) RemoveImage(ctx context.Context, req *cri.RemoveImageRequest) (*cri.RemoveImageResponse, error) {
	name := req.GetImage().GetImage()
	if name == "" {
		return nil, status.Error(codes.InvalidArgument, "no image given")
	}
	_, refs, err := s.find(ctx, name)
	if err != nil {
		return nil, err
	}
	defer s.forgetFsUsage()
	for _, ref := range refs {
		if err := s.daemon.RemoveImage(ctx, ref); err != nil {
			if _, gone := s.daemon.ImageID(ctx, ref); status.Code(toStatus(gone)) == codes.NotFound {
				continue // removed by someone else meanwhile
			}
			return nil, toStatus(err)
		}
	}
	return &cri.RemoveImageResponse{}, nil
}

// ImageFsInfo reports the disk space images take.
func (s *Server) ImageFsInfo(ctx context.Context, _ *cri.ImageFsInfoRequest) (*cri.ImageFsInfoResponse, error) {
	select { // one measurement at a time; it can take long
	case s.fsBusy <- struct{}{}:
		defer func() { <-s.fsBusy }()
	case <-ctx.Done():
		return nil, toStatus(ctx.Err())
	}
	s.fsMu.Lock()
	usage, change := s.fsUsage, s.fsChange
	s.fsMu.Unlock()
	if usage == nil || s.now().Sub(time.Unix(0, usage.Timestamp)) >= fsUsageTTL {
		info, err := s.daemon.Info(ctx)
		if err != nil {
			return nil, toStatus(err)
		}
		used, err := s.daemon.ImageBytes(ctx)
		if err != nil {
			return nil, toStatus(err)
		}
		usage = &cri.FilesystemUsage{
			Timestamp: s.now().UnixNano(),
			FsId:      &cri.FilesystemIdentifier{Mountpoint: filepath.Join(info.BaseDir, "images")},
			UsedBytes: &cri.UInt64Value{Value: used},
		}
		s.fsMu.Lock()
		if s.fsChange == change {
			s.fsUsage = usage
		}
		s.fsMu.Unlock()
	}
	return &cri.ImageFsInfoResponse{ImageFilesystems: []*cri.FilesystemUsage{usage}}, nil
}

// forgetFsUsage makes the next ImageFsInfo measure again. The kubelet reads
// it after removing images to decide whether to evict pods.
func (s *Server) forgetFsUsage() {
	s.fsMu.Lock()
	defer s.fsMu.Unlock()
	s.fsUsage = nil
	s.fsChange++
}

// find looks an image up by ID, reference or repository digest. It returns
// the image, or nil when there is none, and the stored references that name
// stands for: all of the image's for an ID.
func (s *Server) find(ctx context.Context, name string) (*cri.Image, []string, error) {
	var id string
	var refs []string
	m := imageID.FindStringSubmatch(name)
	if m != nil {
		id = "sha256:" + m[1]
	} else {
		var err error
		id, err = s.daemon.ImageID(ctx, name)
		if err = toStatus(err); err != nil && status.Code(err) != codes.NotFound {
			return nil, nil, err
		}
		if err == nil {
			refs = []string{name}
		} else if !strings.Contains(name, "@") {
			return nil, nil, nil
		}
	}
	stored, err := s.daemon.Images(ctx)
	if err != nil {
		return nil, nil, toStatus(err)
	}
	if id == "" {
		// Pulled by tag, asked for by the digest that tag had.
		for _, im := range stored {
			if im.Digest != "" && im.Repository+"@"+im.Digest == normalizeDigestRef(name) {
				id, refs = im.ID, append(refs, im.Ref)
			}
		}
	}
	stored = slices.DeleteFunc(stored, func(im nyxd.Image) bool { return im.ID != id })
	if len(stored) == 0 {
		return nil, nil, nil
	}
	if m != nil {
		for _, im := range stored {
			refs = append(refs, im.Ref)
		}
	}
	return group(stored)[0], refs, nil
}

// normalizeDigestRef writes name[:tag]@digest the way nyxd reports
// repositories, without the tag.
func normalizeDigestRef(ref string) string {
	name, digest, _ := strings.Cut(ref, "@")
	if i := strings.LastIndex(name, ":"); i > strings.LastIndex(name, "/") {
		name = name[:i]
	}
	host := imageHost(name)
	if first, rest, ok := strings.Cut(name, "/"); ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		name = rest
	}
	if host == "docker.io" && !strings.Contains(name, "/") {
		name = "library/" + name
	}
	return host + "/" + name + "@" + digest
}

// group merges references to the same image, keeping their order.
func group(stored []nyxd.Image) []*cri.Image {
	byID := map[string]*cri.Image{}
	var out []*cri.Image
	for _, im := range stored {
		c := byID[im.ID]
		if c == nil {
			c = &cri.Image{Id: im.ID, Size: uint64(max(im.Size, 0)), Spec: &cri.ImageSpec{Image: im.ID}}
			c.Uid, c.Username = user(im.User)
			byID[im.ID] = c
			out = append(out, c)
		}
		if im.Tag != "" {
			c.RepoTags = appendNew(c.RepoTags, im.Repository+":"+im.Tag)
		}
		if im.Digest != "" {
			c.RepoDigests = appendNew(c.RepoDigests, im.Repository+"@"+im.Digest)
		}
	}
	return out
}

func appendNew(list []string, v string) []string {
	if slices.Contains(list, v) {
		return list
	}
	return append(list, v)
}

// user splits an image's USER into the CRI's UID or name. The kubelet uses it
// for runAsNonRoot.
func user(u string) (*cri.Int64Value, string) {
	name, _, _ := strings.Cut(u, ":")
	if name == "" {
		return &cri.Int64Value{Value: 0}, ""
	}
	if uid, err := strconv.ParseInt(name, 10, 64); err == nil {
		return &cri.Int64Value{Value: uid}, ""
	}
	return nil, name
}

// credentials extracts the login for ref. Credentials for another registry
// are not sent. Kinds nyxd cannot use are refused: pulling anonymously
// instead would hide the reason for the failure.
func credentials(a *cri.AuthConfig, ref string) (user, pass string, err error) {
	if a == nil {
		return "", "", nil
	}
	if srv := a.GetServerAddress(); srv != "" && registryHost(srv) != imageHost(ref) {
		return "", "", nil
	}
	switch {
	case a.GetUsername() != "":
		return a.GetUsername(), a.GetPassword(), nil
	case a.GetAuth() != "":
		b, err := base64.StdEncoding.DecodeString(a.GetAuth())
		if err != nil {
			return "", "", status.Error(codes.InvalidArgument, "registry auth is not valid base64")
		}
		user, pass, ok := strings.Cut(strings.TrimRight(string(b), "\x00"), ":")
		if !ok || user == "" {
			return "", "", status.Error(codes.InvalidArgument, "registry auth is not user:password")
		}
		return user, pass, nil
	case a.GetIdentityToken() != "" || a.GetRegistryToken() != "":
		return "", "", status.Error(codes.Unimplemented, "identity and registry tokens are not supported; use a username and password")
	}
	return "", "", nil
}

// registryHost is the host[:port] of a server address, with or without a
// scheme and path.
func registryHost(addr string) string {
	if !strings.Contains(addr, "://") {
		addr = "https://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	return hubAlias(strings.TrimSuffix(u.Host, ":443"))
}

// imageHost is the registry an image reference names; Docker Hub by default.
func imageHost(ref string) string {
	first, _, found := strings.Cut(ref, "/")
	if !found || (!strings.ContainsAny(first, ".:") && first != "localhost") {
		return "docker.io"
	}
	return hubAlias(strings.TrimSuffix(first, ":443"))
}

func hubAlias(host string) string {
	host = strings.ToLower(host)
	switch host {
	case "index.docker.io", "registry-1.docker.io", "registry.docker.io":
		return "docker.io"
	}
	return host
}
