//go:build linux

package build_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zrougamed/nyxd/internal/build"
	"github.com/zrougamed/nyxd/internal/image"
	"github.com/zrougamed/nyxd/internal/testutil/daemon"
	"github.com/zrougamed/nyxd/internal/testutil/nsrun"
)

// A base image already in the store falls under the image policy too: a
// build would otherwise run what "nyx run" refuses.
func TestBuildBaseImagePolicy(t *testing.T) {
	if !nsrun.Run(t) {
		return
	}
	d := daemon.Start(t)
	d.Image(t, "test/app:1", nil)
	e := &env{t: t, d: d, dir: t.TempDir()}
	setPolicy := func(body string) {
		t.Helper()
		p := filepath.Join(t.TempDir(), "policy.yaml")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		pol, err := image.LoadPolicy(p)
		if err != nil {
			t.Fatal(err)
		}
		d.Store.SetPolicy(pol)
	}
	setPolicy("default: reject\n")
	for name, df := range map[string]string{
		"FROM":        "FROM test/app:1\nRUN true\n",
		"COPY --from": "FROM scratch\nCOPY --from=test/app:1 /etc/passwd /p\n",
	} {
		if _, err := e.build(df, build.Options{Tags: []string{"test/pol:1"}}); err == nil || !strings.Contains(err.Error(), "image policy") {
			t.Errorf("%s: %v", name, err)
		}
	}
	setPolicy("default: warn\n")
	if _, err := e.build("FROM test/app:1\nRUN true\n", build.Options{Tags: []string{"test/pol:1"}}); err != nil {
		t.Fatalf("warn: %v", err)
	}
	if !strings.Contains(e.out.String(), "[warning] image policy") {
		t.Errorf("no warning:\n%s", e.out.String())
	}
}
