package image

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/zrougamed/nyxd/internal/layer"
	"github.com/zrougamed/nyxd/pkg/oci"
)

// The image ID is the digest of the config, and the config names its layers
// by the digest of their uncompressed content (diff_ids). The manifest names
// them by their compressed digest. Only comparing the two makes an ID stand
// for the content: without it, any manifest can pair another image's config
// with its own layers.

// verifyLayers checks that m's layers are the ones cfg names.
func (s *Store) verifyLayers(ctx context.Context, m *oci.Manifest, cfg *oci.ImageConfig) error {
	want := cfg.RootFS.DiffIDs
	if len(want) != len(m.Layers) {
		return fmt.Errorf("image config names %d layers, the manifest has %d", len(want), len(m.Layers))
	}
	errs := make([]error, len(want))
	sem := make(chan struct{}, maxLayerConcurrent)
	var wg sync.WaitGroup
	for i, l := range m.Layers {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			got, err := s.diffID(ctx, l.Digest)
			if err != nil {
				errs[i] = fmt.Errorf("layer %s: %w", l.Digest, err)
			} else if got != want[i] {
				errs[i] = fmt.Errorf("layer %s does not match the image config: content has digest %s, want %s", l.Digest, got, want[i])
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// diffID returns the digest of a layer's uncompressed content. It is computed
// once per blob: blobs are named by their content, so it cannot change.
func (s *Store) diffID(ctx context.Context, digest string) (string, error) {
	if !validDigest(digest) {
		return "", fmt.Errorf("invalid digest %q", digest)
	}
	defer s.lockBlob(digest)()
	record := s.diffIDPath(digest)
	if b, err := os.ReadFile(record); err == nil {
		if id := strings.TrimSpace(string(b)); validDigest(id) {
			return id, nil
		}
	}
	f, err := os.Open(s.BlobPath(digest))
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw := sha256.New()
	src := io.TeeReader(ctxReader{ctx, f}, raw)
	r, err := layer.Decompress(src)
	if err != nil {
		return "", err
	}
	defer r.Close()
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	// A file damaged on disk must not leave a record for its digest.
	if _, err := io.Copy(io.Discard, src); err != nil {
		return "", err
	}
	if got := "sha256:" + hex.EncodeToString(raw.Sum(nil)); got != digest {
		return "", fmt.Errorf("damaged in the store: content has digest %s", got)
	}
	id := "sha256:" + hex.EncodeToString(h.Sum(nil))
	// Only a cache: a store that cannot be written still verifies.
	if err := os.MkdirAll(filepath.Dir(record), 0o700); err == nil {
		_ = atomicWrite(record, []byte(id+"\n"))
	}
	return id, nil
}

func (s *Store) diffIDPath(digest string) string {
	return filepath.Join(s.root, "diffids", "sha256", strings.TrimPrefix(digest, "sha256:"))
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (r ctxReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
