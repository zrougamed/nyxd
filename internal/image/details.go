package image

import "strings"

// Details describe a stored image.
type Details struct {
	Ref string `json:"ref"` // as it was pulled or tagged
	ID  string `json:"id"`  // config digest
	// Repository and Tag are the normalized name (docker.io/library/busybox);
	// Tag is empty for an image pulled by digest.
	Repository string `json:"repository"`
	Tag        string `json:"tag,omitempty"`
	// Digest is what the registry served at the last pull; empty for images
	// that were built or loaded.
	Digest string `json:"digest,omitempty"`
	// Size is the compressed size of the layers and the config.
	Size int64  `json:"size"`
	User string `json:"user,omitempty"` // the config's USER
}

// ListDetails describes every image in the store, sorted by reference.
// Images whose metadata cannot be read are left out.
func (s *Store) ListDetails() ([]Details, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	imgs, err := s.storedImages()
	if err != nil {
		return nil, err
	}
	out := make([]Details, 0, len(imgs))
	for _, im := range imgs {
		m, cfg, err := s.loadImageMetaUnlocked(im.ref)
		if err != nil {
			continue
		}
		reg, repo, tag := parseRef(im.ref)
		if reg == defaultRegistry {
			reg = "docker.io"
		}
		d := Details{Ref: im.ref, ID: m.Config.Digest, Repository: reg + "/" + repo, Tag: tag,
			Digest: s.SourceDigest(im.ref), Size: m.Config.Size, User: cfg.Config.User}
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
