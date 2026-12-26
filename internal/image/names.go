package image

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/zrougamed/nyxd/pkg/oci"
)

// References and digests come from users, archives and registries, and they
// name files in the store and paths in registry URLs. Everything that enters
// the store is checked here first.

// maxConfigSize bounds an image config, which is read into memory.
const maxConfigSize = 8 << 20

// validDigest reports whether d is "sha256:" and 64 lowercase hex digits.
func validDigest(d string) bool {
	hex, ok := strings.CutPrefix(d, "sha256:")
	if !ok || len(hex) != 64 {
		return false
	}
	for _, c := range hex {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// checkDescriptors checks the config and layer descriptors of a manifest
// received from a registry.
func checkDescriptors(m *oci.Manifest) error {
	for _, d := range append([]oci.Descriptor{m.Config}, m.Layers...) {
		if !validDigest(d.Digest) {
			return fmt.Errorf("invalid digest %q (want sha256:<64 hex digits>)", d.Digest)
		}
		if d.Size < 0 {
			return fmt.Errorf("invalid size %d of %s", d.Size, d.Digest)
		}
	}
	return nil
}

// validateRef refuses references that cannot name an image. It is more
// lenient than the OCI grammar (local names may have capitals or non-ASCII
// letters), but no part can be "." or ".." or hold URL or path syntax.
func validateRef(ref string) error {
	reg, repo, tag := parseRef(ref)
	bad := func(what, v string) error {
		return fmt.Errorf("invalid image reference %q: %s %q", ref, what, v)
	}
	host, _, _ := strings.Cut(reg, ":")
	if reg == "" || strings.HasPrefix(host, ".") || strings.Contains(host, "..") || strings.ContainsFunc(reg, func(r rune) bool {
		return !isNameRune(r) && !strings.ContainsRune(":[]", r)
	}) {
		return bad("registry", reg)
	}
	for _, c := range strings.Split(repo, "/") {
		if !validNamePart(c) {
			return bad("repository", repo)
		}
	}
	if name, _, pinned := strings.Cut(ref, "@"); pinned {
		if !validDigest(tag) {
			return bad("digest", tag)
		}
		// Unused, but part of the reference that is stored and shown.
		if _, _, unused := parseRef(name); !validNamePart(unused) {
			return bad("tag", unused)
		}
	} else if !validNamePart(tag) {
		return bad("tag", tag)
	}
	return nil
}

func isNameRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._-", r)
}

func validNamePart(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsFunc(s, func(r rune) bool { return !isNameRune(r) })
}

// repoName is ref's registry/repository, normalized.
func repoName(ref string) string {
	reg, repo, _ := parseRef(ref)
	return reg + "/" + repo
}

// imageDir is the metadata directory for ref:
//
//	images/@<registry>/<repository, "/" as "+">/<tag>
//
// Images stored by nyxd 1.3 and older are in images/<repository>/<tag>,
// without the registry; such a directory is used while it holds ref.
func (s *Store) imageDir(ref string) string {
	reg, repo, tag := parseRef(ref)
	images := filepath.Join(s.root, "images")
	dir := filepath.Join(images, "@"+escapeName(reg), escapeName(repo), escapeName(tag))
	if _, err := os.Lstat(dir); err == nil {
		return dir
	}
	if old := filepath.Join(images, sanitisePath(repo), sanitisePath(tag)); holdsRef(old, ref) {
		return old
	}
	return dir
}

// escapeName turns a part of a reference into one file name. The
// replacements are not valid in references, so names cannot collide.
func escapeName(s string) string {
	if s == "" || s == "." || s == ".." {
		return "=" + s
	}
	return strings.NewReplacer("/", "+", ":", "=").Replace(s)
}

// holdsRef reports whether dir, in the layout without registries, holds the
// image ref names. Without a recorded reference it is Docker Hub's.
func holdsRef(dir, ref string) bool {
	if validateRef(ref) != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil {
		return false
	}
	reg, repo, tag := parseRef(ref)
	b, _ := os.ReadFile(filepath.Join(dir, refFile))
	stored := strings.TrimSpace(string(b))
	if stored == "" {
		return reg == defaultRegistry
	}
	r, p, t := parseRef(stored)
	return r == reg && p == repo && t == tag
}
