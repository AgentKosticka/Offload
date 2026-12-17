package extensions

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestDiscoverRequirements(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, declaration := range []string{"gcc: {actions: [build], requireMatch: true}", "toolchains: {gcc: {actions: [build], requireMatch: true}}"} {
		pkg, err := Parse(map[string][]byte{"integration": []byte("hook"), "offload-extension.yaml": []byte(`apiVersion: offload.dev/v1
kind: Extension
metadata: {id: test/tools, version: 1.0.0}
compatibility: {core: "*"}
environment: {image: test}
actions:
  build: {steps: [{argv: [build]}]}
  clean: {steps: [{argv: [clean]}]}
integration:
  script: native/script
  ` + declaration + "\n")}, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range []string{"build", "clean", "build"} {
			_, _, r, err := pkg.Discover(root, a, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if a == "clean" && len(r.Toolchains) != 0 || a == "build" && (!slices.Equal(r.Providers(), []string{"gcc"}) || !r.Toolchains["gcc"].MustMatch()) {
				t.Fatal(a, r)
			}
		}
	}
}
func TestNativeRequirements(t *testing.T) {
	p := Package{}
	r, err := p.requirements("build", map[string]string{"gcc": "1.0", "example/dep": "4.2-rc"})
	if err != nil || r.Native["example/dep"] != "4.2-rc" || len(r.Toolchains) != 0 {
		t.Fatal(r, err)
	}
	for _, bad := range []map[string]string{{"": "1"}, {"x": "v\n1"}, {"x": strings.Repeat("a", 129)}} {
		if _, err := p.requirements("build", bad); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestImageArchives(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	pin := strings.Repeat("b", 64)
	for _, tc := range []struct {
		image, digest string
		valid         bool
	}{{"alternate", pin, true}, {"missing", pin, false}, {"alternate", "short", false}} {
		pkg, err := Parse(map[string][]byte{"integration": []byte("hook"), "offload-extension.yaml": []byte(`apiVersion: offload.dev/v1
kind: Extension
metadata: {id: test/tools, version: 1.0.0}
compatibility: {core: "*"}
environment: {image: default, arch: arm64}
environments: {other: {image: alternate, arch: amd64}}
actions:
  build: {steps: [{argv: [build]}]}
integration:
  script: native/script
  toolchains:
    gcc:
      actions: [build]
      requireMatch: true
      archive: ` + strings.Repeat("a", 64) + `
      imageArchives: {` + tc.image + ": " + tc.digest + "}\n")}, true)
		if (err == nil) != tc.valid {
			t.Fatal(tc, err)
		}
		if err != nil {
			continue
		}
		for _, arch := range []string{"amd64", "arm64", "amd64"} {
			_, _, r, e := pkg.Discover(root, "build", nil, []byte(`{"arch":"`+arch+`"}`))
			if e != nil || (r.Toolchains["gcc"].Archive == pin) != (arch == "amd64") {
				t.Fatal(e, arch, r)
			}
		}
	}
}
