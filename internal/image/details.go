package image

import (
	"context"
	"strings"
)

// Details describe a stored image.
type Details struct {
	Ref string `json:"ref"` // as it was pulled or tagged
	ID  string `json:"id"`  // config digest
	// Repository and Tag are the normalized name (docker.io/library/busybox);
	// Tag is empty for an image pulled by digest.
	Repository string `json:"repository"`
	Tag        string `json:"tag,omitempty"`
	// Digest is what the registry served for this image; empty for images
	// that were built, loaded or tagged.
	Digest string `json:"digest,omitempty"`
	// Size is the compressed size of the layers and the config.
	Size int64  `json:"size"`
	User string `json:"user,omitempty"` // the config's USER
}

// ListDetails describes every image in the store, sorted by reference.
// Images whose metadata cannot be read, or whose layers are not the ones
// their ID stands for, are left out.
func (s *Store) ListDetails(ctx context.Context) ([]Details, error) {
	imgs, err := s.storedImages()
	if err != nil {
		return nil, err
	}
	out := make([]Details, 0, len(imgs))
	for _, im := range imgs {
		m, cfg, err := s.LoadImageMeta(im.ref)
		if err == nil {
			err = s.verifyLayers(ctx, m, cfg)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			continue
		}
		reg, repo, tag := parseRef(im.ref)
		if reg == defaultRegistry {
			reg = "docker.io"
		}
		d := Details{Ref: im.ref, ID: m.Config.Digest, Repository: reg + "/" + repo, Tag: tag,
			Digest: s.contentDigest(im.ref, m), Size: m.Config.Size, User: cfg.Config.User}
		if strings.Contains(im.ref, "@") {
			d.Tag, d.Digest = "", tag
		}
		for _, l := range m.Layers {
			d.Size += l.Size
		}
		out = append(out, d)
	}
	return out, nil
}
